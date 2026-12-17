package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"preview/internal/access"
	"preview/internal/publish"
	"preview/internal/store"
)

// accessFake simule systemctl, systemd-run, nft et wg pour le vrai service.
type accessFake struct {
	mu    sync.Mutex
	armed bool
}

func (f *accessFake) Run(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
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
	case name == "wg" && len(args) == 3 && args[2] == "public-key":
		return nil, errors.New("wg0 absent") // pas de syncconf dans les tests
	}
	return nil, nil
}

const accessPw = "mot-de-passe-acces"

// startAccess lance le vrai service preview-access sur un socket de test,
// avec un seul appareil : pc, administrateur, en 10.77.0.2.
func startAccess(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	conf := "[Interface]\nAddress = 10.77.0.1/24\nListenPort = 51820\nPrivateKey = MIQ2YOqvrEpZ6oVjAA8n6lfZVBX3pTuGEuDhuP6GHVU=\n" +
		"\n# BEGIN peer pc\n[Peer]\nPublicKey = Ztyc5lDxsHbT1Am+mvjU9m4JZMoXN4sBtnQ5vxbBy2M=\nAllowedIPs = 10.77.0.2/32\n# END peer pc\n"
	if err := os.WriteFile(filepath.Join(dir, "wg0.conf"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := access.SetPassword(filepath.Join(dir, "pw"), accessPw); err != nil {
		t.Fatal(err)
	}
	s := &access.Server{StatePath: filepath.Join(dir, "state.json"), PasswordPath: filepath.Join(dir, "pw"),
		ConfirmedPath: filepath.Join(dir, "ok"), WGConf: filepath.Join(dir, "wg0.conf"), Iface: "wg0",
		ServerIP: "10.77.0.1", Endpoint: "vps.example:51820", GuestPort: 80, RollbackCmd: []string{"/bin/true"},
		DevUID: os.Getuid(), Run: &accessFake{}}
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go s.Serve(ctx, l)
	return sock
}

func TestAccessGuest(t *testing.T) {
	db := filepath.Join(t.TempDir(), "state.db")
	px, u, stop := testUI(t, db)
	defer stop()
	u.d.acc = newAccessCache(startAccess(t))
	px.Gate = u.d.gate
	if _, err := u.d.acc.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Deux previews publiées, qui répondent leur nom.
	ctx := context.Background()
	for _, label := range []string{"site-main", "autre-main"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "preview %s cookie=%q", r.Host, r.Header.Get("Cookie"))
		}))
		defer srv.Close()
		port, _ := strconv.Atoi(srv.URL[strings.LastIndex(srv.URL, ":")+1:])
		if err := u.d.store.Save(&store.Preview{Path: "/w/" + label, Label: label, Port: port, Project: "site", Branch: label,
			Type: "web", Desired: "running", State: "running"}); err != nil {
			t.Fatal(err)
		}
		_ = px.Publish(ctx, publish.Route{Label: label, Port: port})
	}

	ck := loginCookie(t, px, "10.77.0.2")
	post := func(path, body string) *httptest.ResponseRecorder {
		return do(px, call{method: "POST", path: path, ip: "10.77.0.2", origin: uiOrigin, cookie: ck, body: body})
	}
	root := os.Getuid() == 0 // root n'a pas à donner le mot de passe au service

	// Mot de passe requis, vérifié par le service ; un échec ne déconnecte pas.
	if rec := post("/api/access", `{"password":"","name":"ami","role":"invite"}`); rec.Code != 403 {
		t.Fatalf("sans mot de passe : %d %s", rec.Code, rec.Body)
	}
	if !root {
		if rec := post("/api/access", `{"password":"faux","name":"ami","role":"invite"}`); rec.Code != 403 || !strings.Contains(rec.Body.String(), "incorrect") {
			t.Fatalf("mauvais mot de passe : %d %s", rec.Code, rec.Body)
		}
	}
	if rec := do(px, call{method: "GET", path: "/api/sessions", ip: "10.77.0.2", cookie: ck}); rec.Code != 200 {
		t.Fatalf("la session doit survivre à un mauvais mot de passe d'accès : %d", rec.Code)
	}
	// Invité refusé tant que le pare-feu n'est pas actif.
	if rec := post("/api/access", `{"password":"`+accessPw+`","name":"ami","role":"invite"}`); rec.Code != 409 {
		t.Fatalf("invité sans pare-feu : %d %s", rec.Code, rec.Body)
	}
	if rec := post("/api/access/firewall/arm", `{"password":"`+accessPw+`"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"en attente"`) {
		t.Fatalf("pare-feu : %d %s", rec.Code, rec.Body)
	}
	if rec := post("/api/access", `{"password":"`+accessPw+`","name":"ami","role":"invite","previews":["site-main"]}`); rec.Code != 400 {
		t.Fatalf("champ inconnu accepté : %d %s", rec.Code, rec.Body)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	rec := post("/api/access", `{"password":"`+accessPw+`","name":"ami","role":"invite","expires_days":7}`)
	log.SetOutput(os.Stderr)
	if rec.Code != 200 {
		t.Fatalf("création : %d %s", rec.Code, rec.Body)
	}
	var created struct {
		Peer access.Peer `json:"peer"`
		Conf string      `json:"conf"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.Peer.IP != "10.77.0.128" || !strings.Contains(created.Conf, "Address = 10.77.0.128/32") {
		t.Fatalf("invité créé : %+v", created)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("le fichier client ne doit pas être mis en cache")
	}
	priv := strings.TrimSpace(strings.SplitN(strings.SplitN(created.Conf, "PrivateKey = ", 2)[1], "\n", 2)[0])
	if strings.Contains(logs.String(), priv) || strings.Contains(logs.String(), accessPw) {
		t.Fatal("clé privée ou mot de passe dans le journal du daemon")
	}

	guest := func(host, path string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+host+path, nil)
		req.RemoteAddr = "10.77.0.128:40000"
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		px.ServeHTTP(rec, req)
		return rec
	}
	// Un invité ne voit que ce qu'il a lancé : ces deux previews sont à l'administrateur.
	denied := guest("autre-main.10-77-0-1.nip.io:1", "/", nil)
	unknown := guest("nexiste-pas.10-77-0-1.nip.io:1", "/", nil)
	if denied.Code != 403 || unknown.Code != 403 || denied.Body.String() != unknown.Body.String() {
		t.Fatalf("invité vers une autre preview : %d, vers une inconnue : %d (réponses identiques attendues)", denied.Code, unknown.Code)
	}
	for _, h := range []map[string]string{nil, {"X-Forwarded-For": "10.77.0.2"}, {"X-Real-Ip": "10.77.0.2"}, {"Forwarded": "for=10.77.0.2"}} {
		if rec := guest("dev.10-77-0-1.nip.io:1", "/", h); rec.Code != 403 {
			t.Fatalf("invité vers l'interface (%v) : %d", h, rec.Code)
		}
		if rec := guest("autre-main.10-77-0-1.nip.io:1", "/", h); rec.Code != 403 {
			t.Fatalf("invité vers une autre preview (%v) : %d", h, rec.Code)
		}
	}
	if rec := do(px, call{method: "POST", path: "/api/login", ip: "10.77.0.128", origin: uiOrigin, body: `{"password":"` + testPw + `"}`}); rec.Code != 403 {
		t.Fatalf("connexion d'un invité : %d", rec.Code)
	}
	// Un administrateur voit tout.
	req := httptest.NewRequest("GET", "http://autre-main.10-77-0-1.nip.io:1/", nil)
	req.RemoteAddr = "10.77.0.2:40000"
	adm := httptest.NewRecorder()
	px.ServeHTTP(adm, req)
	if adm.Code != 200 {
		t.Fatalf("admin vers une preview : %d", adm.Code)
	}

	// Désactivé : coupé aussitôt côté proxy.
	if rec := post("/api/access/"+created.Peer.ID+"/disable", `{"password":"`+accessPw+`"}`); rec.Code != 200 {
		t.Fatalf("désactivation : %d %s", rec.Code, rec.Body)
	}
	if rec := guest("site-main.10-77-0-1.nip.io:1", "/", nil); rec.Code != 403 {
		t.Fatalf("invité désactivé : %d", rec.Code)
	}
	// Liste trop ancienne (service muet) : un invité n'a accès à rien.
	if rec := post("/api/access/"+created.Peer.ID+"/enable", `{"password":"`+accessPw+`"}`); rec.Code != 200 {
		t.Fatalf("réactivation : %d %s", rec.Code, rec.Body)
	}
	u.d.acc.mu.Lock()
	u.d.acc.at = time.Now().Add(-time.Minute)
	u.d.acc.mu.Unlock()
	if rec := guest("site-main.10-77-0-1.nip.io:1", "/", nil); rec.Code != 403 {
		t.Fatalf("liste périmée : %d", rec.Code)
	}

	// Ne jamais couper l'appareil depuis lequel on agit.
	var list struct {
		Peers []accessView `json:"peers"`
	}
	_ = json.Unmarshal(do(px, call{method: "GET", path: "/api/access", ip: "10.77.0.2", cookie: ck}).Body.Bytes(), &list)
	var pc accessView
	for _, p := range list.Peers {
		if p.Name == "pc" {
			pc = p
		}
	}
	if !pc.Current {
		t.Fatalf("pc doit être marqué comme cet appareil : %+v", list.Peers)
	}
	if rec := post("/api/access/"+pc.ID+"/revoke", `{"password":"`+accessPw+`"}`); rec.Code != 409 {
		t.Fatalf("révoquer son propre appareil : %d %s", rec.Code, rec.Body)
	}

	// Révoquer un appareil ferme ses sessions tout de suite.
	rec = post("/api/access", `{"password":"`+accessPw+`","name":"tablette","role":"admin"}`)
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.Peer.IP != "10.77.0.3" {
		t.Fatalf("admin : %+v", created.Peer)
	}
	tab := loginCookie(t, px, "10.77.0.3")
	if rec := do(px, call{method: "GET", path: "/api/sessions", ip: "10.77.0.3", cookie: tab}); rec.Code != 200 {
		t.Fatalf("tablette : %d", rec.Code)
	}
	if rec := post("/api/access/"+created.Peer.ID+"/revoke", `{"password":"`+accessPw+`"}`); rec.Code != 200 {
		t.Fatalf("révocation : %d %s", rec.Code, rec.Body)
	}
	sessions, _ := u.d.store.Sessions()
	for _, s := range sessions {
		if s.IP == "10.77.0.3" {
			t.Fatal("la session de l'appareil révoqué doit être effacée")
		}
	}
	if rec := do(px, call{method: "GET", path: "/api/sessions", ip: "10.77.0.3", cookie: tab}); rec.Code != 401 {
		t.Fatalf("tablette révoquée : %d", rec.Code)
	}
	// La même IP reprise par un nouvel accès n'hérite pas des sessions de l'ancien.
	rec = post("/api/access", `{"password":"`+accessPw+`","name":"tablette2","role":"admin"}`)
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if created.Peer.IP != "10.77.0.3" {
		t.Fatalf("IP reprise attendue : %+v", created.Peer)
	}
	if rec := do(px, call{method: "GET", path: "/api/sessions", ip: "10.77.0.3", cookie: tab}); rec.Code != 401 {
		t.Fatalf("ancien cookie sur l'IP reprise : %d", rec.Code)
	}
}

// Une session ouverte avant le nouvel accès qui reprend l'IP tombe aussi,
// même si le daemon n'a pas vu la révocation (redémarrage entre les deux).
func TestSessionBoundToAccess(t *testing.T) {
	db := filepath.Join(t.TempDir(), "state.db")
	px, u, stop := testUI(t, db)
	defer stop()
	u.d.acc = newAccessCache(startAccess(t))
	if _, err := u.d.acc.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	ck := loginCookie(t, px, "10.77.0.2")
	list, _ := u.d.store.Sessions()
	if len(list) != 1 || list[0].Access == "" {
		t.Fatalf("la session doit retenir l'accès : %+v", list)
	}
	_ = u.d.store.SetSessionAccess(list[0].ID, "000000000000")
	u.mu.Lock()
	u.sessions = map[string]*store.Session{}
	u.mu.Unlock()
	if rec := do(px, call{method: "GET", path: "/api/sessions", ip: "10.77.0.2", cookie: ck}); rec.Code != 401 {
		t.Fatalf("session d'un autre accès : %d", rec.Code)
	}
}
