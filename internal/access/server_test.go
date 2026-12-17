package access

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRun simule wg, wg-quick, nft et systemctl.
type fakeRun struct {
	mu      sync.Mutex
	armed   bool // minuteur du retour arrière actif
	nft     string
	nftOn   bool
	calls   []string
	removed []string
}

func (f *fakeRun) Run(_ context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, line)
	switch {
	case name == "systemctl" && args[0] == "is-active":
		if f.armed {
			return nil, nil
		}
		return nil, errors.New("inactive")
	case name == "systemctl" && args[0] == "stop":
		f.armed = false
	case name == "systemd-run":
		f.armed = true
	case name == "nft" && args[0] == "-f":
		f.nft, f.nftOn = string(stdin), true
	case name == "nft" && args[0] == "delete":
		f.nft, f.nftOn = "", false
	case name == "wg-quick":
		return []byte("stripped"), nil
	case name == "wg" && len(args) > 2 && args[2] == "latest-handshakes":
		return nil, nil
	case name == "wg" && args[0] == "set":
		f.removed = append(f.removed, args[3])
	}
	return nil, nil
}

const testHeader = `# Géré par preview/deploy/install.sh.
[Interface]
Address = 10.77.0.1/24
ListenPort = 51820
PrivateKey = MIQ2YOqvrEpZ6oVjAA8n6lfZVBX3pTuGEuDhuP6GHVU=
`

const pcPub = "Ztyc5lDxsHbT1Am+mvjU9m4JZMoXN4sBtnQ5vxbBy2M="
const telPub = "C8rEvEBwqF9ghd2Q2JfBGjsGkV6v6pQzrbT2zbN4wW0="

func testServer(t *testing.T) (*Server, *fakeRun) {
	t.Helper()
	dir := t.TempDir()
	conf := testHeader + "\n# BEGIN peer pc\n[Peer]\nPublicKey = " + pcPub + "\nPresharedKey = 3l+3sBJu9W6EAeR6yH3cmw3Gh0gwPJbZ0Q8pHqLeQzE=\nAllowedIPs = 10.77.0.2/32\n# END peer pc\n" +
		"\n# BEGIN peer telephone\n[Peer]\nPublicKey = " + telPub + "\nPresharedKey = 9JZ8lYqgKk1yQvZt6b1k3bQ9Hqf2b0zD1mN3vC5xW7s=\nAllowedIPs = 10.77.0.3/32\n# END peer telephone\n"
	if err := os.WriteFile(filepath.Join(dir, "wg0.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetPassword(filepath.Join(dir, "pw"), "le-bon-mot-de-passe"); err != nil {
		t.Fatal(err)
	}
	f := &fakeRun{}
	s := &Server{StatePath: filepath.Join(dir, "state.json"), PasswordPath: filepath.Join(dir, "pw"),
		ConfirmedPath: filepath.Join(dir, "confirmed"), WGConf: filepath.Join(dir, "wg0.conf"), Iface: "wg0",
		ServerIP: "10.77.0.1", Endpoint: "vps.example:51820", GuestPort: 80, RollbackCmd: []string{"/usr/local/sbin/preview-access", "rollback"},
		DevUID: os.Getuid(), Run: f}
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func TestImportAndPlan(t *testing.T) {
	s, f := testServer(t)
	r, err := s.Handle(context.Background(), Request{Action: "list"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Peers) != 2 || r.Peers[0].Name != "pc" || r.Peers[0].Role != RoleAdmin || r.Peers[1].IP != "10.77.0.3" || r.Peers[1].Role != RoleAdmin {
		t.Fatalf("import : %+v", r.Peers)
	}
	if r.Firewall.State != FirewallOff || f.nftOn {
		t.Fatalf("pare-feu inactif attendu : %+v", r.Firewall)
	}
	data, _ := os.ReadFile(s.WGConf)
	for _, want := range []string{"PrivateKey = MIQ2", "# BEGIN peer pc", "AllowedIPs = 10.77.0.2/32", "# END peer telephone"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("wg0.conf réécrit sans %q :\n%s", want, data)
		}
	}
	for ip, role := range map[string]string{"10.77.0.2": RoleAdmin, "10.77.0.127": RoleAdmin, "10.77.0.128": RoleGuest,
		"10.77.0.254": RoleGuest, "10.77.0.1": "", "10.77.0.255": "", "10.78.0.130": "", "192.168.1.2": ""} {
		if got := RoleOfIP(net.ParseIP(ip)); got != role {
			t.Errorf("RoleOfIP(%s) = %q, attendu %q", ip, got, role)
		}
	}
}

func TestStrayPeerRefused(t *testing.T) {
	if _, err := parseWGConf(testHeader + "\n[Peer]\nPublicKey = x\nAllowedIPs = 10.77.0.9/32\n"); err == nil {
		t.Fatal("un [Peer] hors des blocs gérés doit être refusé, il serait perdu")
	}
}

func TestPassword(t *testing.T) {
	s, _ := testServer(t)
	ctx := context.Background()
	req := Request{Action: "create", Name: "x", Role: RoleAdmin}
	if _, err := s.Handle(ctx, req, false); code(err) != ErrPassword {
		t.Fatalf("sans mot de passe : %v", err)
	}
	req.Password = "le-bon-mot-de-passe"
	if _, err := s.Handle(ctx, req, false); err != nil {
		t.Fatalf("bon mot de passe : %v", err)
	}
	// root (install.sh) n'a pas à le donner.
	if _, err := s.Handle(ctx, Request{Action: "create", Name: "y", Role: RoleAdmin}, true); err != nil {
		t.Fatal(err)
	}
	// Un hash du daemon (réécrit par dev) n'y change rien : seul celui du service compte.
	// Le premier essai, sans mot de passe, compte déjà comme un échec.
	for i := 1; i < maxFails; i++ {
		if _, err := s.Handle(ctx, Request{Action: "create", Name: "z", Role: RoleAdmin, Password: "faux"}, false); code(err) != ErrPassword {
			t.Fatalf("essai %d : %v", i, err)
		}
	}
	if _, err := s.Handle(ctx, Request{Action: "create", Name: "z", Role: RoleAdmin, Password: "le-bon-mot-de-passe"}, false); code(err) != ErrLocked {
		t.Fatalf("après %d échecs, tout changement doit être bloqué : %v", maxFails, err)
	}
	if _, err := s.Handle(ctx, Request{Action: "list"}, false); err != nil {
		t.Fatalf("la liste reste lisible : %v", err)
	}
	if _, err := s.Handle(ctx, Request{Action: "firewall-off"}, false); code(err) != ErrInvalid {
		t.Fatalf("firewall-off est réservé à root : %v", err)
	}
}

func TestValidation(t *testing.T) {
	s, _ := testServer(t)
	ctx := context.Background()
	bad := []Request{
		{Action: "create", Name: "", Role: RoleAdmin},
		{Action: "create", Name: "Pc", Role: RoleAdmin},
		{Action: "create", Name: "-x", Role: RoleAdmin},
		{Action: "create", Name: "a b", Role: RoleAdmin},
		{Action: "create", Name: "x\n# END peer pc", Role: RoleAdmin},
		{Action: "create", Name: strings.Repeat("a", 33), Role: RoleAdmin},
		{Action: "create", Name: "x", Role: "root"},
		{Action: "create", Name: "x", Role: RoleAdmin, ExpiresDays: -1},
		{Action: "create", Name: "x", Role: RoleAdmin, ExpiresDays: 366},
		{Action: "rename", ID: "../../etc", Name: "x"},
		{Action: "shell"},
	}
	for _, r := range bad {
		if _, err := s.Handle(ctx, r, true); err == nil {
			t.Errorf("accepté : %+v", r)
		}
	}
	if _, err := s.Handle(ctx, Request{Action: "create", Name: "pc", Role: RoleAdmin}, true); code(err) != ErrConflict {
		t.Fatalf("nom pris : %v", err)
	}
}

func TestGuestNeedsFirewall(t *testing.T) {
	s, f := testServer(t)
	ctx := context.Background()
	if _, err := s.Handle(ctx, Request{Action: "create", Name: "ami", Role: RoleGuest}, true); code(err) != ErrConflict {
		t.Fatalf("invité sans pare-feu : %v", err)
	}
	if _, err := s.Handle(ctx, Request{Action: "arm-firewall"}, true); err != nil {
		t.Fatal(err)
	}
	if !f.armed || !f.nftOn {
		t.Fatal("arm doit armer le retour arrière puis poser la table")
	}
	armAt, nftAt := -1, -1
	for i, c := range f.calls {
		if strings.HasPrefix(c, "systemd-run") && armAt < 0 {
			armAt = i
			if !strings.Contains(c, "--on-active=180s") || !strings.HasSuffix(c, "preview-access rollback") {
				t.Fatalf("retour arrière : %s", c)
			}
		}
		if strings.HasPrefix(c, "nft -f") && armAt >= 0 && nftAt < 0 {
			nftAt = i
		}
	}
	if armAt < 0 || nftAt < armAt {
		t.Fatalf("le retour arrière doit être armé avant la table : %v", f.calls)
	}

	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	r, err := s.Handle(ctx, Request{Action: "create", Name: "ami", Role: RoleGuest, ExpiresDays: 7}, true)
	if err != nil {
		t.Fatal(err)
	}
	if r.Peer.IP != "10.77.0.128" || r.Peer.Role != RoleGuest || r.Peer.Expires == nil {
		t.Fatalf("invité : %+v", r.Peer)
	}
	priv := ""
	for _, l := range strings.Split(r.Conf, "\n") {
		if v, ok := strings.CutPrefix(l, "PrivateKey = "); ok {
			priv = v
		}
	}
	if !validKey(priv) || !strings.Contains(r.Conf, "Address = 10.77.0.128/32") || !strings.Contains(r.Conf, "AllowedIPs = 10.77.0.1/32") ||
		!strings.Contains(r.Conf, "Endpoint = vps.example:51820") {
		t.Fatalf("fichier client :\n%s", r.Conf)
	}
	pub, _ := publicOf(priv)
	state, _ := os.ReadFile(s.StatePath)
	conf, _ := os.ReadFile(s.WGConf)
	for name, data := range map[string]string{"état": string(state), "wg0.conf": string(conf), "journal": logs.String(), "nft": f.nft} {
		if strings.Contains(data, priv) {
			t.Fatalf("clé privée de l'appareil écrite dans %s", name)
		}
	}
	if !strings.Contains(string(conf), "PublicKey = "+pub) || !strings.Contains(string(conf), "AllowedIPs = 10.77.0.128/32") {
		t.Fatalf("invité absent de wg0.conf :\n%s", conf)
	}
	for _, want := range []string{"elements = { 10.77.0.2, 10.77.0.3 }", "elements = { 10.77.0.128 }",
		`iifname != "wg0" accept`, "ip saddr @guests ip daddr 10.77.0.1 tcp dport 80 accept", "counter drop"} {
		if !strings.Contains(f.nft, want) {
			t.Fatalf("règle %q absente :\n%s", want, f.nft)
		}
	}
	if fi, _ := os.Stat(s.StatePath); fi.Mode().Perm() != 0o600 {
		t.Fatalf("état en %v", fi.Mode().Perm())
	}

	// Sans confirmation, le minuteur coupe : la boucle retire l'invité de wg0.
	f.armed = false
	f.nft, f.nftOn = "", false
	s.Tick(ctx)
	conf, _ = os.ReadFile(s.WGConf)
	if strings.Contains(string(conf), "10.77.0.128") || f.nftOn {
		t.Fatal("pare-feu retiré : l'invité doit sortir de wg0")
	}
	if _, err := s.Handle(ctx, Request{Action: "confirm-firewall"}, true); code(err) != ErrConflict {
		t.Fatalf("confirmer sans essai : %v", err)
	}

	// Activé et confirmé : l'invité revient, et l'état survit au minuteur.
	if _, err := s.Handle(ctx, Request{Action: "arm-firewall"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Handle(ctx, Request{Action: "confirm-firewall"}, true); err != nil {
		t.Fatal(err)
	}
	if f.armed {
		t.Fatal("la confirmation doit arrêter le minuteur")
	}
	s.Tick(ctx)
	conf, _ = os.ReadFile(s.WGConf)
	if !strings.Contains(string(conf), "10.77.0.128") || !f.nftOn {
		t.Fatal("pare-feu confirmé : l'invité doit être dans wg0")
	}
}

func TestDisableRevokeExpire(t *testing.T) {
	s, f := testServer(t)
	ctx := context.Background()
	now := time.Now()
	s.Now = func() time.Time { return now }
	if _, err := s.Handle(ctx, Request{Action: "arm-firewall"}, true); err != nil {
		t.Fatal(err)
	}
	r, err := s.Handle(ctx, Request{Action: "create", Name: "ami", Role: RoleGuest, ExpiresDays: 1}, true)
	if err != nil {
		t.Fatal(err)
	}
	id := r.Peer.ID
	r, _ = s.Handle(ctx, Request{Action: "rename", ID: id, Name: "amie"}, true)
	if r.Peer.Name != "amie" {
		t.Fatalf("après renommage : %+v", r.Peer)
	}
	if _, err := s.Handle(ctx, Request{Action: "disable", ID: id}, true); err != nil {
		t.Fatal(err)
	}
	conf, _ := os.ReadFile(s.WGConf)
	if strings.Contains(string(conf), "10.77.0.128") || strings.Contains(f.nft, "10.77.0.128") {
		t.Fatal("désactivé : l'invité doit sortir de wg0 et du pare-feu")
	}
	if _, err := s.Handle(ctx, Request{Action: "enable", ID: id}, true); err != nil {
		t.Fatal(err)
	}
	// Expiration : la boucle le retire d'elle-même.
	now = now.Add(25 * time.Hour)
	s.Tick(ctx)
	conf, _ = os.ReadFile(s.WGConf)
	if strings.Contains(string(conf), "10.77.0.128") {
		t.Fatal("expiré : l'invité doit sortir de wg0")
	}
	r, _ = s.Handle(ctx, Request{Action: "list"}, true)
	if r.Peers[2].Status != StatusExpired {
		t.Fatalf("état : %+v", r.Peers[2])
	}
	if _, err := s.Handle(ctx, Request{Action: "enable", ID: id}, true); code(err) != ErrConflict {
		t.Fatalf("réactiver un expiré : %v", err)
	}
	if _, err := s.Handle(ctx, Request{Action: "revoke", ID: id}, true); err != nil {
		t.Fatal(err)
	}
	r, _ = s.Handle(ctx, Request{Action: "list"}, true)
	if len(r.Peers) != 2 {
		t.Fatalf("révoqué : %+v", r.Peers)
	}
	// Dernier administrateur actif : protégé.
	if _, err := s.Handle(ctx, Request{Action: "disable", ID: r.Peers[0].ID}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Handle(ctx, Request{Action: "revoke", ID: r.Peers[1].ID}, true); code(err) != ErrConflict {
		t.Fatalf("dernier admin : %v", err)
	}
}

func TestSocket(t *testing.T) {
	s, _ := testServer(t)
	sock := filepath.Join(t.TempDir(), "sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Serve(ctx, l)
	root := os.Getuid() == 0
	r, err := Call(ctx, sock, Request{Action: "list"})
	if err != nil || len(r.Peers) != 2 {
		t.Fatalf("list : %v %+v", err, r)
	}
	if !root {
		if _, err := Call(ctx, sock, Request{Action: "create", Name: "x", Role: RoleAdmin}); code(err) != ErrPassword {
			t.Fatalf("dev sans mot de passe : %v", err)
		}
		if _, err := Call(ctx, sock, Request{Action: "create", Name: "x", Role: RoleAdmin, Password: "le-bon-mot-de-passe"}); err != nil {
			t.Fatalf("dev avec mot de passe : %v", err)
		}
		s.DevUID = os.Getuid() + 1
		if _, err := Call(ctx, sock, Request{Action: "list"}); err == nil {
			t.Fatal("un autre utilisateur doit être refusé")
		}
	}
}
