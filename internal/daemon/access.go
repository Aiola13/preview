package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"preview/internal/access"
	"preview/internal/publish"
	"preview/internal/store"
)

// Accès WireGuard. Le daemon, sans root, ne modifie rien lui-même : il passe
// chaque demande au service preview-access, avec le mot de passe tapé dans
// l'interface, que le service vérifie contre son propre hash.
//
// Le daemon garde la liste des accès en cache, rafraîchie toutes les 5 s,
// pour deux décisions :
//   - le proxy ne laisse un invité joindre ni l'interface ni les previews des
//     autres (Gate). Le rôle se lit dans l'IP de la connexion (plan
//     d'adresses), jamais dans un en-tête ; sans liste récente, un invité
//     n'a accès à rien ;
//   - une session de l'interface tombe dès que l'accès qui tenait son IP est
//     désactivé, révoqué ou remplacé.
const (
	accessRefresh = 5 * time.Second
	accessFresh   = 20 * time.Second
)

type accessCache struct {
	socket string

	mu    sync.RWMutex
	peers map[string]access.Peer // IP -> accès
	list  *access.Response
	at    time.Time // dernière lecture réussie
	err   error
}

func newAccessCache(socket string) *accessCache {
	return &accessCache{socket: socket, peers: map[string]access.Peer{}}
}

func (c *accessCache) refresh(ctx context.Context) (*access.Response, error) {
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	r, err := access.Call(rctx, c.socket, access.Request{Action: "list"})
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.err = err
		return nil, err
	}
	c.peers = map[string]access.Peer{}
	for _, p := range r.Peers {
		c.peers[p.IP] = p
	}
	c.list, c.at, c.err = r, time.Now(), nil
	return r, nil
}

// byIP rend l'accès qui tient l'IP ; fresh est faux si la liste est trop
// ancienne pour décider.
func (c *accessCache) byIP(ip string) (p access.Peer, ok, fresh bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	p, ok = c.peers[ip]
	return p, ok, time.Since(c.at) < accessFresh
}

// gate est le filtre du proxy pour les invités.
func (d *Daemon) gate(ip net.IP, label string) string {
	if access.RoleOfIP(ip) != access.RoleGuest {
		return ""
	}
	if label == uiLabel {
		return "L'interface est réservée aux administrateurs. Un accès invité n'ouvre que les previews qui lui ont été données."
	}
	if d.acc == nil {
		return "Cette adresse ne t'est pas ouverte."
	}
	p, ok, fresh := d.acc.byIP(ip.String())
	if !fresh || !ok || !p.Active() || p.Role != access.RoleGuest || !d.ownedBy(p.ID, label) {
		return "Cette adresse ne t'est pas ouverte."
	}
	return ""
}

// ownedBy dit si la preview a été lancée par cet accès. Un invité ne lance
// encore rien : aucune preview ne lui appartient.
func (d *Daemon) ownedBy(accessID, label string) bool { return false }

func (d *Daemon) accessLoop(ctx context.Context, u *ui) {
	warned := false
	for {
		if _, err := d.acc.refresh(ctx); err != nil {
			if !warned {
				log.Printf("accès : %v (les invités n'ont accès à rien tant que le service ne répond pas)", err)
				warned = true
			}
		} else {
			warned = false
			u.reconcileSessions()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(accessRefresh):
		}
	}
}

// sessionAccess dit si la session reste valable pour l'accès qui tient son
// IP. Sans liste récente (service absent), on s'en tient au cookie et à l'IP.
func (u *ui) sessionAccess(s *store.Session) (ok bool, why string) {
	if u.d.acc == nil || access.RoleOfIP(net.ParseIP(s.IP)) == "" {
		return true, ""
	}
	p, found, fresh := u.d.acc.byIP(s.IP)
	if !fresh {
		return true, ""
	}
	switch {
	case !found:
		return false, "accès WireGuard révoqué"
	case !p.Active():
		return false, "accès WireGuard " + p.Status
	case p.Role != access.RoleAdmin:
		return false, "accès invité"
	case s.Access != "" && s.Access != p.ID:
		return false, "l'adresse appartient à un autre accès"
	}
	if s.Access == "" {
		s.Access = p.ID
		_ = u.d.store.SetSessionAccess(s.ID, p.ID)
	}
	return true, ""
}

// reconcileSessions ferme les sessions dont l'accès a été retiré.
func (u *ui) reconcileSessions() {
	list, err := u.d.store.Sessions()
	if err != nil {
		return
	}
	for _, s := range list {
		if ok, why := u.sessionAccess(s); !ok {
			u.closeSession(s.ID, why)
		}
	}
}

// ---- API ----

type accessView struct {
	access.Peer
	Current bool `json:"current"` // l'appareil de cette page
}

func (u *ui) accessList(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"available": false}
	if ip := publish.ClientIP(r); ip != nil {
		out["client_ip"] = ip.String()
	}
	if u.d.acc == nil {
		out["error"] = access.ErrUnavailable.Error()
		jsonOut(w, http.StatusOK, out)
		return
	}
	resp, err := u.d.acc.refresh(r.Context())
	if err != nil {
		out["error"] = err.Error()
		jsonOut(w, http.StatusOK, out)
		return
	}
	out["available"] = true
	out["firewall"] = resp.Firewall
	out["peers"] = u.views(r, resp.Peers)
	jsonOut(w, http.StatusOK, out)
}

func (u *ui) views(r *http.Request, peers []access.Peer) []accessView {
	me := ""
	if ip := publish.ClientIP(r); ip != nil {
		me = ip.String()
	}
	out := []accessView{}
	for _, p := range peers {
		out = append(out, accessView{Peer: p, Current: p.IP == me})
	}
	return out
}

type accessBody struct {
	Password    string `json:"password"`
	Name        string `json:"name"`
	Role        string `json:"role"`
	ExpiresDays int    `json:"expires_days"`
}

func readAccessBody(w http.ResponseWriter, r *http.Request) (*accessBody, bool) {
	var b accessBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		jsonErr(w, http.StatusBadRequest, "requête invalide")
		return nil, false
	}
	if b.Password == "" {
		jsonErr(w, http.StatusForbidden, "mot de passe requis pour toute modification des accès")
		return nil, false
	}
	return &b, true
}

func (u *ui) accessCall(w http.ResponseWriter, r *http.Request, req access.Request) *access.Response {
	if u.d.acc == nil {
		jsonErr(w, http.StatusServiceUnavailable, access.ErrUnavailable.Error())
		return nil
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	resp, err := access.Call(ctx, u.d.acc.socket, req)
	if err != nil {
		code := http.StatusBadGateway
		var e *access.Error
		if errors.As(err, &e) {
			// 403 et non 401 : un mauvais mot de passe d'accès ne déconnecte pas l'interface.
			code = map[string]int{access.ErrPassword: http.StatusForbidden, access.ErrLocked: http.StatusTooManyRequests,
				access.ErrInvalid: http.StatusBadRequest, access.ErrNotFound: http.StatusNotFound,
				access.ErrConflict: http.StatusConflict}[e.Code]
			if code == 0 {
				code = http.StatusBadGateway
			}
		} else if errors.Is(err, access.ErrUnavailable) {
			code = http.StatusServiceUnavailable
		}
		jsonErr(w, code, err.Error())
		return nil
	}
	// Le changement vaut tout de suite : proxy et sessions suivent la nouvelle liste.
	if _, err := u.d.acc.refresh(context.WithoutCancel(r.Context())); err == nil {
		u.reconcileSessions()
	}
	return resp
}

func (u *ui) accessCreate(w http.ResponseWriter, r *http.Request) {
	b, ok := readAccessBody(w, r)
	if !ok {
		return
	}
	resp := u.accessCall(w, r, access.Request{Action: "create", Password: b.Password, Name: b.Name, Role: b.Role,
		ExpiresDays: b.ExpiresDays})
	if resp == nil {
		return
	}
	// Le fichier client (clé privée comprise) ne passe qu'ici, une fois : ni
	// journal, ni disque, ni cache (Cache-Control: no-store).
	jsonOut(w, http.StatusOK, map[string]any{"peer": resp.Peer, "conf": resp.Conf,
		"peers": u.views(r, resp.Peers), "firewall": resp.Firewall})
}

func (u *ui) accessAction(w http.ResponseWriter, r *http.Request) {
	id, action := r.PathValue("id"), r.PathValue("action")
	req := access.Request{ID: id}
	switch action {
	case "rename", "disable", "enable", "revoke":
		req.Action = action
	default:
		jsonErr(w, http.StatusNotFound, "action inconnue")
		return
	}
	b, ok := readAccessBody(w, r)
	if !ok {
		return
	}
	req.Password, req.Name = b.Password, b.Name
	if action == "disable" || action == "revoke" {
		// Ne jamais couper l'appareil depuis lequel on agit.
		if ip := publish.ClientIP(r); ip != nil && u.d.acc != nil {
			if p, found, _ := u.d.acc.byIP(ip.String()); found && p.ID == id {
				jsonErr(w, http.StatusConflict, "c'est l'appareil que tu utilises : fais-le depuis un autre appareil")
				return
			}
		}
	}
	resp := u.accessCall(w, r, req)
	if resp == nil {
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"peer": resp.Peer, "peers": u.views(r, resp.Peers), "firewall": resp.Firewall})
}

func (u *ui) accessFirewall(w http.ResponseWriter, r *http.Request) {
	action := map[string]string{"arm": "arm-firewall", "confirm": "confirm-firewall"}[r.PathValue("action")]
	if action == "" {
		jsonErr(w, http.StatusNotFound, "action inconnue")
		return
	}
	b, ok := readAccessBody(w, r)
	if !ok {
		return
	}
	resp := u.accessCall(w, r, access.Request{Action: action, Password: b.Password})
	if resp == nil {
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"peers": u.views(r, resp.Peers), "firewall": resp.Firewall})
}
