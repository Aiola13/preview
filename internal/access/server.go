package access

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Runner lance les commandes système (wg, nft, systemctl) : remplacé dans les tests.
type Runner interface {
	Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.Bytes(), fmt.Errorf("%s %s : %v : %s", name, strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}

// ExecRunner lance les vraies commandes.
var ExecRunner Runner = execRunner{}

// peerState est un accès tel que le service le garde (root, 0600). La clé
// privée de l'appareil n'y est jamais.
type peerState struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Role         string     `json:"role"`
	IP           string     `json:"ip"`
	PublicKey    string     `json:"public_key"`
	PresharedKey string     `json:"preshared_key"`
	Created      time.Time  `json:"created"`
	Expires      *time.Time `json:"expires,omitempty"`
	Disabled     bool       `json:"disabled,omitempty"`
}

type state struct {
	Peers      []*peerState `json:"peers"`
	RollbackAt *time.Time   `json:"rollback_at,omitempty"`
}

// Server est le service root. Il est seul à modifier wg0, wg0.conf et la
// table nftables preview_access.
type Server struct {
	StatePath     string // /var/lib/preview-access/state.json
	PasswordPath  string // /etc/preview/access-password
	ConfirmedPath string // /var/lib/preview-access/firewall-confirmed
	WGConf        string // /etc/wireguard/wg0.conf
	Iface         string // wg0
	ServerIP      string // 10.77.0.1
	Endpoint      string // nom:port du VPS pour les fichiers clients
	GuestPort     int    // 80
	// RollbackCmd : commande lancée par le minuteur du retour arrière
	// (par défaut : ce binaire, « rollback »). RollbackUnit : nom de l'unité.
	RollbackCmd  []string
	RollbackUnit string
	DevUID       int // seul autre utilisateur admis sur le socket
	Run          Runner
	Now          func() time.Time
	// RollbackDelay : délai du retour arrière automatique du pare-feu.
	RollbackDelay time.Duration

	mu          sync.Mutex
	st          *state
	header      string
	applied     string // empreinte de la dernière configuration appliquée
	fails       []time.Time
	lockedUntil time.Time
}

const (
	maxFails    = 5
	failWindow  = 15 * time.Minute
	lockFor     = 15 * time.Minute
	maxRequest  = 64 << 10
	connTimeout = 30 * time.Second
)

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) unit() string {
	if s.RollbackUnit != "" {
		return s.RollbackUnit
	}
	return rollbackUnit
}

func (s *Server) delay() time.Duration {
	if s.RollbackDelay > 0 {
		return s.RollbackDelay
	}
	return rollbackDelay * time.Second
}

// Load lit l'état, ou l'importe de wg0.conf au premier lancement : les
// appareils déjà présents deviennent administrateurs.
func (s *Server) Load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(s.WGConf)
	if err != nil {
		return err
	}
	conf, err := parseWGConf(string(raw))
	if err != nil {
		return fmt.Errorf("%s : %w", s.WGConf, err)
	}
	if conf.serverPrivateKey() == "" {
		return fmt.Errorf("%s : pas de PrivateKey dans [Interface]", s.WGConf)
	}
	s.header = conf.header
	data, err := os.ReadFile(s.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		st := &state{}
		for _, p := range conf.peers {
			if !ValidName(p.name) || !validKey(p.pub) {
				return fmt.Errorf("pair %q : nom ou clé invalide", p.name)
			}
			st.Peers = append(st.Peers, &peerState{ID: newID(), Name: p.name, Role: RoleAdmin, IP: p.ip,
				PublicKey: p.pub, PresharedKey: p.psk, Created: s.now()})
			log.Printf("accès importé de %s : %s (%s), administrateur", s.WGConf, p.name, p.ip)
		}
		s.st = st
		return s.save()
	}
	if err != nil {
		return err
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		return fmt.Errorf("%s : %w", s.StatePath, err)
	}
	s.st = &st
	return nil
}

func (s *Server) save() error {
	data, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(s.StatePath, data, 0o600)
}

// writeFile écrit de façon atomique, avec les droits donnés.
func writeFile(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) status(p *peerState) string {
	switch {
	case p.Disabled:
		return StatusDisabled
	case p.Expires != nil && !s.now().Before(*p.Expires):
		return StatusExpired
	}
	return StatusActive
}

// ---- pare-feu ----

func (s *Server) rollbackPending(ctx context.Context) bool {
	_, err := s.Run.Run(ctx, nil, "systemctl", "is-active", "--quiet", s.unit()+".timer")
	return err == nil
}

func (s *Server) confirmed() bool {
	_, err := os.Stat(s.ConfirmedPath)
	return err == nil
}

// firewallState : actif (confirmé), en attente (retour arrière armé) ou inactif.
func (s *Server) firewallState(ctx context.Context) string {
	if s.confirmed() {
		return FirewallOn
	}
	if s.rollbackPending(ctx) {
		return FirewallPending
	}
	return FirewallOff
}

// apply met wg0, wg0.conf et le pare-feu en accord avec l'état. Un invité
// n'est ajouté à wg0 que si le pare-feu est actif ou à l'essai : sans lui, il
// joindrait SSH et tous les ports du VPS.
func (s *Server) apply(ctx context.Context, force bool) error {
	fw := s.firewallState(ctx)
	var peers []*peerState
	var admins, guests []string
	for _, p := range s.st.Peers {
		if s.status(p) != StatusActive {
			continue
		}
		if p.Role == RoleGuest {
			if fw == FirewallOff {
				continue
			}
			guests = append(guests, p.IP)
		} else {
			admins = append(admins, p.IP)
		}
		peers = append(peers, p)
	}
	sort.Slice(peers, func(i, j int) bool { return ipNum(peers[i].IP) < ipNum(peers[j].IP) })
	sort.Slice(admins, func(i, j int) bool { return ipNum(admins[i]) < ipNum(admins[j]) })
	sort.Slice(guests, func(i, j int) bool { return ipNum(guests[i]) < ipNum(guests[j]) })
	conf := renderWGConf(s.header, peers)
	nft := ""
	if fw != FirewallOff {
		nft = renderNft(s.Iface, s.ServerIP, s.GuestPort, admins, guests)
	}
	key := conf + "\x00" + nft
	if !force && key == s.applied {
		return nil
	}
	// Le pare-feu d'abord quand il se resserre, wg0 ensuite : un pair retiré
	// n'a aucun instant où il passerait.
	if nft != "" {
		if _, err := s.Run.Run(ctx, []byte(nft), "nft", "-f", "-"); err != nil {
			return err
		}
	} else {
		_, _ = s.Run.Run(ctx, nil, "nft", "delete", "table", "inet", nftTable)
	}
	if old, _ := os.ReadFile(s.WGConf); string(old) != conf {
		if err := writeFile(s.WGConf, []byte(conf), 0o600); err != nil {
			return err
		}
	}
	if s.ifaceUp(ctx) {
		// syncconf ajoute et retire des pairs sans couper les autres.
		stripped, err := s.Run.Run(ctx, nil, "wg-quick", "strip", s.WGConf)
		if err != nil {
			return err
		}
		if _, err := s.Run.Run(ctx, stripped, "wg", "syncconf", s.Iface, "/dev/stdin"); err != nil {
			return err
		}
	}
	s.applied = key
	return nil
}

func (s *Server) ifaceUp(ctx context.Context) bool {
	_, err := s.Run.Run(ctx, nil, "wg", "show", s.Iface, "public-key")
	return err == nil
}

func ipNum(ip string) int {
	v4 := net.ParseIP(ip).To4()
	if v4 == nil {
		return 0
	}
	return int(v4[3])
}

// arm active le pare-feu à l'essai : le retour arrière est armé avant que la
// table soit posée, dans sa propre unité systemd, qui tourne même si ce
// service s'arrête. Sans confirmation, la table et les invités sont retirés.
func (s *Server) arm(ctx context.Context) error {
	_, _ = s.Run.Run(ctx, nil, "systemctl", "stop", s.unit()+".timer")
	_, _ = s.Run.Run(ctx, nil, "systemctl", "reset-failed", s.unit()+".timer", s.unit()+".service")
	secs := int(s.delay() / time.Second)
	args := append([]string{"--quiet", "--unit=" + s.unit(),
		"--description=preview : retour arrière du pare-feu de " + s.Iface,
		"--on-active=" + strconv.Itoa(secs) + "s", "--timer-property=AccuracySec=1s"}, s.RollbackCmd...)
	if len(s.RollbackCmd) == 0 {
		return errors.New("commande de retour arrière absente")
	}
	if _, err := s.Run.Run(ctx, nil, "systemd-run", args...); err != nil {
		return fmt.Errorf("retour arrière impossible à armer, pare-feu inchangé : %w", err)
	}
	at := s.now().Add(s.delay())
	s.st.RollbackAt = &at
	_ = os.Remove(s.ConfirmedPath)
	if err := s.save(); err != nil {
		return err
	}
	return s.apply(ctx, true)
}

func (s *Server) confirm(ctx context.Context) error {
	if s.confirmed() {
		return nil
	}
	if !s.rollbackPending(ctx) {
		return &Error{ErrConflict, "aucun pare-feu à l'essai : active-le d'abord"}
	}
	if err := writeFile(s.ConfirmedPath, []byte(s.now().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		return err
	}
	_, _ = s.Run.Run(ctx, nil, "systemctl", "stop", s.unit()+".timer")
	s.st.RollbackAt = nil
	if err := s.save(); err != nil {
		return err
	}
	return s.apply(ctx, true)
}

// Rollback retire le pare-feu et les invités de wg0, sans passer par le
// service (il peut être arrêté ou bloqué). Lancé par le minuteur du retour
// arrière, ou à la main par root.
func Rollback(ctx context.Context, run Runner, iface, statePath, confirmedPath string) error {
	_ = os.Remove(confirmedPath)
	_, _ = run.Run(ctx, nil, "nft", "delete", "table", "inet", nftTable)
	data, err := os.ReadFile(statePath)
	if err != nil {
		return nil
	}
	var st state
	if json.Unmarshal(data, &st) != nil {
		return nil
	}
	for _, p := range st.Peers {
		if p.Role == RoleGuest {
			_, _ = run.Run(ctx, nil, "wg", "set", iface, "peer", p.PublicKey, "remove")
		}
	}
	log.Printf("pare-feu de %s retiré (retour arrière) ; invités coupés", iface)
	return nil
}

// ---- dernière connexion ----

func (s *Server) handshakes(ctx context.Context) map[string]time.Time {
	out, err := s.Run.Run(ctx, nil, "wg", "show", s.Iface, "latest-handshakes")
	if err != nil {
		return nil
	}
	m := map[string]time.Time{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		if n, err := strconv.ParseInt(f[1], 10, 64); err == nil && n > 0 {
			m[f[0]] = time.Unix(n, 0)
		}
	}
	return m
}

func (s *Server) view(p *peerState, hs map[string]time.Time) Peer {
	v := Peer{ID: p.ID, Name: p.Name, Role: p.Role, IP: p.IP, Status: s.status(p), Created: p.Created,
		Expires: p.Expires, Key: p.PublicKey[:min(8, len(p.PublicKey))]}
	if t, ok := hs[p.PublicKey]; ok {
		v.LastHandshake = &t
	}
	return v
}

// ---- mot de passe ----

// checkPassword compare au hash du service, jamais à celui du daemon (dev
// peut le réécrire). 5 échecs en 15 minutes bloquent tout changement 15 minutes.
func (s *Server) checkPassword(pw string) error {
	now := s.now()
	if now.Before(s.lockedUntil) {
		return &Error{ErrLocked, "trop d'essais : changements bloqués jusqu'à " + s.lockedUntil.Local().Format("15:04")}
	}
	hash, err := os.ReadFile(s.PasswordPath)
	if err != nil {
		return &Error{ErrInternal, "aucun mot de passe d'accès défini : lance `sudo deploy/install.sh access`"}
	}
	if pw != "" && bcrypt.CompareHashAndPassword(bytes.TrimSpace(hash), []byte(pw)) == nil {
		return nil
	}
	recent := s.fails[:0]
	for _, t := range s.fails {
		if now.Sub(t) < failWindow {
			recent = append(recent, t)
		}
	}
	s.fails = append(recent, now)
	if len(s.fails) >= maxFails {
		s.lockedUntil = now.Add(lockFor)
		s.fails = nil
		log.Printf("mot de passe d'accès : %d échecs, changements bloqués %s", maxFails, lockFor)
	}
	time.Sleep(time.Second)
	return &Error{ErrPassword, "mot de passe incorrect"}
}

// SetPassword enregistre le hash bcrypt du mot de passe d'accès.
func SetPassword(path, pw string) error {
	if len(pw) < 8 {
		return errors.New("8 caractères au moins")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), 12)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeFile(path, append(h, '\n'), 0o600)
}

// ---- actions ----

// mutating : actions qui demandent le mot de passe (sauf à root).
var mutating = map[string]bool{"create": true, "rename": true, "disable": true, "enable": true,
	"revoke": true, "arm-firewall": true, "confirm-firewall": true}

// Handle traite une demande. root est vrai si l'appelant est root.
func (s *Server) Handle(ctx context.Context, req Request, root bool) (*Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.Action != "list" && !mutating[req.Action] && !(root && req.Action == "firewall-off") {
		return nil, &Error{ErrInvalid, "action inconnue"}
	}
	if mutating[req.Action] && !root {
		if err := s.checkPassword(req.Password); err != nil {
			return nil, err
		}
	}
	switch req.Action {
	case "list":
		return s.list(ctx), nil
	case "create":
		return s.create(ctx, req)
	case "arm-firewall":
		if err := s.arm(ctx); err != nil {
			return nil, err
		}
		log.Printf("pare-feu de %s à l'essai : retour arrière dans %s sans confirmation", s.Iface, s.delay())
		return s.list(ctx), nil
	case "confirm-firewall":
		if err := s.confirm(ctx); err != nil {
			return nil, err
		}
		log.Printf("pare-feu de %s confirmé", s.Iface)
		return s.list(ctx), nil
	case "firewall-off":
		_, _ = s.Run.Run(ctx, nil, "systemctl", "stop", s.unit()+".timer")
		_ = os.Remove(s.ConfirmedPath)
		s.st.RollbackAt = nil
		if err := s.save(); err != nil {
			return nil, err
		}
		if err := s.apply(ctx, true); err != nil {
			return nil, err
		}
		log.Printf("pare-feu de %s retiré par root ; invités coupés", s.Iface)
		return s.list(ctx), nil
	}
	p := s.find(req.ID)
	if p == nil {
		return nil, &Error{ErrNotFound, "accès inconnu"}
	}
	switch req.Action {
	case "rename":
		if !ValidName(req.Name) {
			return nil, &Error{ErrInvalid, "nom invalide : 1 à 32 caractères, a-z, 0-9 et tiret"}
		}
		if q := s.byName(req.Name); q != nil && q != p {
			return nil, &Error{ErrConflict, "ce nom est déjà pris"}
		}
		old := p.Name
		p.Name = req.Name
		log.Printf("accès %s renommé en %s", old, p.Name)
	case "disable", "revoke":
		if p.Role == RoleAdmin && s.status(p) == StatusActive && s.activeAdmins() <= 1 {
			return nil, &Error{ErrConflict, "c'est le dernier administrateur actif : crée d'abord un autre accès administrateur"}
		}
		if req.Action == "disable" {
			p.Disabled = true
			log.Printf("accès %s (%s) désactivé", p.Name, p.IP)
		} else {
			s.st.Peers = slices.DeleteFunc(s.st.Peers, func(x *peerState) bool { return x == p })
			log.Printf("accès %s (%s) révoqué", p.Name, p.IP)
		}
	case "enable":
		if p.Expires != nil && !s.now().Before(*p.Expires) {
			return nil, &Error{ErrConflict, "accès expiré : crée un nouvel accès"}
		}
		if p.Role == RoleGuest && s.firewallState(ctx) == FirewallOff {
			return nil, &Error{ErrConflict, "pare-feu de wg0 inactif : un invité joindrait SSH et tous les ports. Active-le d'abord"}
		}
		p.Disabled = false
		log.Printf("accès %s (%s) réactivé", p.Name, p.IP)
	}
	if err := s.save(); err != nil {
		return nil, err
	}
	if err := s.apply(ctx, false); err != nil {
		return nil, err
	}
	resp := s.list(ctx)
	if req.Action != "revoke" {
		v := s.view(p, nil)
		resp.Peer = &v
	}
	return resp, nil
}

func (s *Server) find(id string) *peerState {
	if !idRe.MatchString(id) {
		return nil
	}
	for _, p := range s.st.Peers {
		if p.ID == id {
			return p
		}
	}
	return nil
}

func (s *Server) byName(name string) *peerState {
	for _, p := range s.st.Peers {
		if p.Name == name {
			return p
		}
	}
	return nil
}

func (s *Server) activeAdmins() int {
	n := 0
	for _, p := range s.st.Peers {
		if p.Role == RoleAdmin && s.status(p) == StatusActive {
			n++
		}
	}
	return n
}

func (s *Server) list(ctx context.Context) *Response {
	hs := s.handshakes(ctx)
	r := &Response{Peers: []Peer{}, Firewall: &Firewall{State: s.firewallState(ctx)}}
	if r.Firewall.State == FirewallPending {
		r.Firewall.RollbackAt = s.st.RollbackAt
	}
	for _, p := range s.st.Peers {
		r.Peers = append(r.Peers, s.view(p, hs))
	}
	sort.Slice(r.Peers, func(i, j int) bool { return ipNum(r.Peers[i].IP) < ipNum(r.Peers[j].IP) })
	return r
}

func (s *Server) create(ctx context.Context, req Request) (*Response, error) {
	if !ValidName(req.Name) {
		return nil, &Error{ErrInvalid, "nom invalide : 1 à 32 caractères, a-z, 0-9 et tiret"}
	}
	if s.byName(req.Name) != nil {
		return nil, &Error{ErrConflict, "ce nom est déjà pris"}
	}
	if req.Role != RoleAdmin && req.Role != RoleGuest {
		return nil, &Error{ErrInvalid, "rôle invalide : admin ou invite"}
	}
	if req.ExpiresDays < 0 || req.ExpiresDays > MaxExpiresDays {
		return nil, &Error{ErrInvalid, fmt.Sprintf("expiration invalide : 0 (jamais) à %d jours", MaxExpiresDays)}
	}
	if req.Role == RoleGuest {
		if s.firewallState(ctx) == FirewallOff {
			return nil, &Error{ErrConflict, "pare-feu de wg0 inactif : un invité joindrait SSH et tous les ports. Active-le d'abord"}
		}
	}
	ip := s.freeIP(req.Role)
	if ip == "" {
		return nil, &Error{ErrConflict, "plus d'adresse libre pour ce rôle"}
	}
	priv, pub, err := newKeyPair()
	if err != nil {
		return nil, err
	}
	psk, err := newPSK()
	if err != nil {
		return nil, err
	}
	serverPub, err := publicOf((&wgConf{header: s.header}).serverPrivateKey())
	if err != nil {
		return nil, err
	}
	p := &peerState{ID: newID(), Name: req.Name, Role: req.Role, IP: ip, PublicKey: pub, PresharedKey: psk,
		Created: s.now()}
	if req.ExpiresDays > 0 {
		t := s.now().Add(time.Duration(req.ExpiresDays) * 24 * time.Hour)
		p.Expires = &t
	}
	s.st.Peers = append(s.st.Peers, p)
	if err := s.save(); err != nil {
		s.st.Peers = s.st.Peers[:len(s.st.Peers)-1]
		return nil, err
	}
	if err := s.apply(ctx, false); err != nil {
		return nil, err
	}
	log.Printf("accès %s créé : %s, %s", p.Name, p.Role, p.IP)
	resp := s.list(ctx)
	v := s.view(p, nil)
	resp.Peer = &v
	resp.Conf = clientConf(priv, ip, serverPub, psk, s.Endpoint, s.ServerIP)
	return resp, nil
}

// freeIP rend la première adresse libre de la plage du rôle. Les adresses
// des accès désactivés restent réservées.
func (s *Server) freeIP(role string) string {
	first, last := AdminFirst, AdminLast
	if role == RoleGuest {
		first, last = GuestFirst, GuestLast
	}
	used := map[string]bool{}
	for _, p := range s.st.Peers {
		used[p.IP] = true
	}
	for n := first; n <= last; n++ {
		if !used[ipOf(n)] {
			return ipOf(n)
		}
	}
	return ""
}

// ---- boucle et socket ----

// Tick applique les changements qui viennent du temps : expiration d'un
// accès, retour arrière du pare-feu.
func (s *Server) Tick(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.apply(ctx, false); err != nil {
		log.Printf("mise à jour de %s : %v", s.Iface, err)
	}
}

// Start applique l'état au lancement (wg0.conf, pare-feu).
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apply(ctx, true)
}

// Serve écoute sur le socket. Seuls root et dev y sont admis ; dev doit
// donner le mot de passe pour tout changement.
func (s *Server) Serve(ctx context.Context, l *net.UnixListener) error {
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	for {
		c, err := l.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go s.serveConn(ctx, c)
	}
}

func peerUID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return -1, err
	}
	var cred *syscall.Ucred
	var serr error
	if err := raw.Control(func(fd uintptr) {
		cred, serr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return -1, err
	}
	if serr != nil {
		return -1, serr
	}
	return int(cred.Uid), nil
}

func (s *Server) serveConn(ctx context.Context, c *net.UnixConn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(connTimeout))
	enc := json.NewEncoder(c)
	uid, err := peerUID(c)
	if err != nil || (uid != 0 && uid != s.DevUID) {
		_ = enc.Encode(Response{Error: "appelant refusé", Code: ErrInvalid})
		return
	}
	var req Request
	dec := json.NewDecoder(bufio.NewReader(io.LimitReader(c, maxRequest)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		_ = enc.Encode(Response{Error: "demande illisible", Code: ErrInvalid})
		return
	}
	rctx, cancel := context.WithTimeout(ctx, connTimeout)
	defer cancel()
	resp, err := s.Handle(rctx, req, uid == 0)
	req.Password = ""
	if err != nil {
		var e *Error
		if !errors.As(err, &e) {
			log.Printf("action %s : %v", req.Action, err)
			e = &Error{ErrInternal, err.Error()}
		}
		_ = enc.Encode(Response{Error: e.Msg, Code: e.Code})
		return
	}
	_ = enc.Encode(resp)
}
