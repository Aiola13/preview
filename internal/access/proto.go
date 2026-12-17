// Package access gère les accès WireGuard : un petit service root
// (preview-access) qui seul modifie wg0 et son pare-feu, et le client que le
// daemon, sans root, utilise pour lui parler par socket Unix.
//
// Le service vérifie lui-même le mot de passe de chaque changement, contre
// son propre hash (/etc/preview/access-password, lisible par root seul) : un
// agent qui tourne avec l'utilisateur dev ne peut pas créer d'accès, même en
// réécrivant la configuration du daemon.
package access

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"time"
)

const (
	SocketPath = "/run/preview-access/sock"

	RoleAdmin = "admin"
	RoleGuest = "invite"

	StatusActive   = "actif"
	StatusDisabled = "désactivé"
	StatusExpired  = "expiré"

	FirewallOn      = "actif"
	FirewallPending = "en attente"
	FirewallOff     = "inactif"

	// Codes d'erreur rendus au client.
	ErrPassword = "password" // mot de passe absent ou faux
	ErrLocked   = "locked"   // trop d'essais
	ErrInvalid  = "invalid"  // argument refusé
	ErrNotFound = "notfound"
	ErrConflict = "conflict" // nom pris, dernier admin, pare-feu inactif…
	ErrInternal = "internal"
)

// Plan d'adresses de wg0 (10.77.0.0/24) : .1 le VPS, .2 à .127 les
// administrateurs, .128 à .254 les invités. Le rôle se lit donc dans l'IP de
// la connexion, que WireGuard empêche d'usurper.
var (
	netPrefix  = net.IPv4(10, 77, 0, 0).To4()
	AdminFirst = 2
	AdminLast  = 127
	GuestFirst = 128
	GuestLast  = 254
)

// RoleOfIP rend le rôle d'une adresse WireGuard d'après le plan, ou "" pour
// une adresse hors des plages (le VPS lui-même, une autre interface).
func RoleOfIP(ip net.IP) string {
	v4 := ip.To4()
	if v4 == nil || !v4[:3].Equal(netPrefix[:3]) {
		return ""
	}
	n := int(v4[3])
	switch {
	case n >= AdminFirst && n <= AdminLast:
		return RoleAdmin
	case n >= GuestFirst && n <= GuestLast:
		return RoleGuest
	}
	return ""
}

func ipOf(n int) string {
	return fmt.Sprintf("%d.%d.%d.%d", netPrefix[0], netPrefix[1], netPrefix[2], n)
}

var (
	nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	idRe   = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

// ValidName : 1 à 32 caractères, a-z, 0-9 et tiret, sans tiret au début.
func ValidName(s string) bool { return nameRe.MatchString(s) }

const MaxExpiresDays = 365

// Request est une demande au service. Une ligne JSON par connexion.
type Request struct {
	Action      string `json:"action"`
	Password    string `json:"password,omitempty"`
	ID          string `json:"id,omitempty"`
	Name        string `json:"name,omitempty"`
	Role        string `json:"role,omitempty"`
	ExpiresDays int    `json:"expires_days,omitempty"` // 0 : sans expiration
}

// Peer est la vue publique d'un accès : ni clé privée (jamais gardée), ni
// clé partagée.
type Peer struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Role          string     `json:"role"`
	IP            string     `json:"ip"`
	Status        string     `json:"status"`
	Created       time.Time  `json:"created"`
	Expires       *time.Time `json:"expires,omitempty"`
	LastHandshake *time.Time `json:"last_handshake,omitempty"`
	Key           string     `json:"key"` // début de la clé publique, pour reconnaître l'appareil
}

// Active dit si l'accès peut joindre le VPS.
func (p *Peer) Active() bool { return p.Status == StatusActive }

type Firewall struct {
	State      string     `json:"state"`
	RollbackAt *time.Time `json:"rollback_at,omitempty"`
}

type Response struct {
	Error    string    `json:"error,omitempty"`
	Code     string    `json:"code,omitempty"`
	Peers    []Peer    `json:"peers,omitempty"`
	Peer     *Peer     `json:"peer,omitempty"`
	Conf     string    `json:"conf,omitempty"` // fichier client, rendu une seule fois à la création
	Firewall *Firewall `json:"firewall,omitempty"`
}

// Error est une erreur rendue par le service.
type Error struct{ Code, Msg string }

func (e *Error) Error() string { return e.Msg }

// ErrUnavailable : le service ne répond pas (pas installé, arrêté).
var ErrUnavailable = errors.New("service d'accès injoignable : lance `sudo deploy/install.sh access` sur le VPS")

// Call envoie une demande au service et attend sa réponse.
func Call(ctx context.Context, socket string, req Request) (*Response, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer c.Close()
	dl := time.Now().Add(20 * time.Second)
	if t, ok := ctx.Deadline(); ok && t.Before(dl) {
		dl = t
	}
	_ = c.SetDeadline(dl)
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return nil, ErrUnavailable
	}
	var resp Response
	if err := json.NewDecoder(bufio.NewReader(c)).Decode(&resp); err != nil {
		return nil, fmt.Errorf("réponse illisible du service d'accès : %w", err)
	}
	if resp.Error != "" {
		return &resp, &Error{Code: resp.Code, Msg: resp.Error}
	}
	return &resp, nil
}
