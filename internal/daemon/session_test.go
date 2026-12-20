package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"preview/internal/daemonconf"
	"preview/internal/publish"
	"preview/internal/shell"
	"preview/internal/store"
)

const testPw = "mot-de-passe-de-test"

// testUI monte l'interface derrière un vrai proxy, sans écouter sur le réseau.
func testUI(t *testing.T, dbPath string) (*publish.Proxy, *ui, func()) {
	return mountUI(t, dbPath, "127.0.0.1", "10-77-0-1.nip.io", 1, "10.77.0.0/24")
}

func mountUI(t *testing.T, dbPath, listen, base string, port int, allowNet string) (*publish.Proxy, *ui, func()) {
	t.Helper()
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	h, _ := bcrypt.GenerateFromPassword([]byte(testPw), bcrypt.MinCost)
	_ = os.MkdirAll(filepath.Dir(daemonconf.PasswordPath()), 0o700)
	if err := os.WriteFile(daemonconf.PasswordPath(), h, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, allow, _ := net.ParseCIDR(allowNet)
	px := &publish.Proxy{ListenIP: listen, HTTPPort: port, BaseDomain: base, Allow: allow}
	ctx, cancel := context.WithCancel(context.Background())
	px.Start(ctx)
	d := &Daemon{store: st, pub: px, conf: &daemonconf.Config{}, uiPort: 1}
	pub := fmt.Sprintf("dev.%s:%d", base, port)
	u := &ui{d: d, hosts: map[string]bool{}, origins: map[string]bool{}, tokens: map[string]time.Time{},
		tickets: map[string]ticket{}, sessions: map[string]*store.Session{}, streams: map[string]map[int]context.CancelFunc{},
		publicHost: pub}
	for _, host := range []string{pub, "127.0.0.1:1"} {
		u.hosts[host] = true
		u.origins["http://"+host] = true
	}
	px.Handle(uiLabel, u.routes())
	return px, u, func() { cancel(); st.Close() }
}

const uiOrigin = "http://dev.10-77-0-1.nip.io:1"

type call struct {
	method, path, ip, origin, site, cookie, body string
	host                                         string
	noUI                                         bool // sans l'en-tête de l'interface (balise, formulaire)
}

func do(h http.Handler, c call) *httptest.ResponseRecorder {
	host := c.host
	if host == "" {
		host = "dev.10-77-0-1.nip.io:1"
	}
	req := httptest.NewRequest(c.method, "http://"+host+c.path, strings.NewReader(c.body))
	req.RemoteAddr = c.ip + ":50000"
	if c.origin != "" {
		req.Header.Set("Origin", c.origin)
	}
	if c.site != "" {
		req.Header.Set("Sec-Fetch-Site", c.site)
	}
	if c.cookie != "" {
		req.Header.Set("Cookie", c.cookie)
	}
	if c.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if !c.noUI {
		req.Header.Set(uiHeader, "1")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func loginCookie(t *testing.T, h http.Handler, ip string) string {
	t.Helper()
	rec := do(h, call{method: "POST", path: "/api/login", ip: ip, origin: uiOrigin, site: "same-origin", body: `{"password":"` + testPw + `"}`})
	if rec.Code != 200 {
		t.Fatalf("connexion : %d %s", rec.Code, rec.Body)
	}
	var c *http.Cookie
	for _, x := range rec.Result().Cookies() {
		if x.Name == publish.SessionCookie {
			c = x
		}
	}
	if c == nil {
		t.Fatalf("pas de cookie : %s", rec.Body)
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Domain != "" || c.Path != "/" || c.MaxAge != 30*24*3600 {
		t.Errorf("attributs du cookie : %+v", c)
	}
	if strings.Contains(rec.Body.String(), c.Value) {
		t.Error("le cookie apparaît dans la réponse JSON")
	}
	return publish.SessionCookie + "=" + c.Value
}

func TestSessionCookie(t *testing.T) {
	db := filepath.Join(t.TempDir(), "state.db")
	px, _, stop := testUI(t, db)
	ck := loginCookie(t, px, "10.77.0.2")

	get := func(c call) int { c.method = "GET"; c.path = "/api/sessions"; return do(px, c).Code }
	if n := get(call{ip: "10.77.0.2", cookie: ck, site: "same-origin"}); n != 200 {
		t.Errorf("cookie depuis son appareil : %d", n)
	}
	// Seul le hash est stocké.
	raw, _ := os.ReadFile(db)
	if strings.Contains(string(raw), strings.TrimPrefix(ck, publish.SessionCookie+"=")) {
		t.Error("cookie en clair dans la base")
	}

	// Une balise <img> ou <script> d'une preview : pas d'en-tête de l'interface.
	if n := get(call{ip: "10.77.0.2", cookie: ck, noUI: true}); n != 401 {
		t.Errorf("GET sans l'en-tête de l'interface : %d", n)
	}
	// Une page de preview (même site) : la requête est refusée, même en GET.
	if n := get(call{ip: "10.77.0.2", cookie: ck, site: "same-site"}); n != 401 {
		t.Errorf("GET venu d'une preview : %d", n)
	}
	for _, o := range []string{"http://app-main.10-77-0-1.nip.io:1", "http://dev.10-77-0-1.nip.io", "http://dev.10-77-0-1.nip.io:8080", "null"} {
		r := do(px, call{method: "POST", path: "/api/sessions/revoke-others", ip: "10.77.0.2", cookie: ck, origin: o, site: "same-site"})
		if r.Code != 403 {
			t.Errorf("action depuis %s : %d", o, r.Code)
		}
	}
	if r := do(px, call{method: "POST", path: "/api/logout", ip: "10.77.0.2", cookie: ck}); r.Code != 403 {
		t.Errorf("action sans Origin : %d", r.Code)
	}
	ws := httptest.NewRequest("GET", "http://dev.10-77-0-1.nip.io:1/api/sessions", nil)
	ws.RemoteAddr = "10.77.0.2:1"
	ws.Header.Set("Cookie", ck)
	ws.Header.Set("Upgrade", "websocket")
	ws.Header.Set("Connection", "Upgrade")
	rec := httptest.NewRecorder()
	px.ServeHTTP(rec, ws)
	if rec.Code != 403 {
		t.Errorf("WebSocket sans Origin : %d", rec.Code)
	}
	ws.Header.Set("Origin", "http://app-main.10-77-0-1.nip.io:1")
	rec = httptest.NewRecorder()
	px.ServeHTTP(rec, ws)
	if rec.Code != 403 {
		t.Errorf("WebSocket depuis une preview : %d", rec.Code)
	}

	// Survit à un redémarrage du daemon : nouvelle instance, même base.
	stop()
	px, _, stop = testUI(t, db)
	defer func() { stop() }()
	if n := get(call{ip: "10.77.0.2", cookie: ck, site: "same-origin"}); n != 200 {
		t.Errorf("après redémarrage : %d", n)
	}

	// Copié vers un autre appareil : refusé, et la session est fermée.
	if n := get(call{ip: "10.77.0.3", cookie: ck, site: "same-origin"}); n != 401 {
		t.Errorf("cookie depuis une autre IP : %d", n)
	}
	if n := get(call{ip: "10.77.0.2", cookie: ck, site: "same-origin"}); n != 401 {
		t.Errorf("session pas fermée après usage depuis une autre IP : %d", n)
	}
}

func TestSessionRevoke(t *testing.T) {
	px, u, stop := testUI(t, filepath.Join(t.TempDir(), "state.db"))
	defer stop()
	pc := loginCookie(t, px, "10.77.0.2")
	tel := loginCookie(t, px, "10.77.0.3")

	rec := do(px, call{method: "GET", path: "/api/sessions", ip: "10.77.0.2", cookie: pc, site: "same-origin"})
	var list []sessionView
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if len(list) != 2 {
		t.Fatalf("sessions : %s", rec.Body)
	}
	var telID string
	for _, s := range list {
		if s.IP == "10.77.0.3" {
			telID = s.ID
			if s.Current {
				t.Error("session du téléphone marquée comme courante depuis le pc")
			}
		}
	}

	// Un flux en cours de la session du téléphone est coupé quand on la déconnecte.
	streamCtx, done := context.WithCancel(context.Background())
	defer done()
	cut := make(chan struct{})
	release := u.track(telID, func() { close(cut) })
	defer release()

	if r := do(px, call{method: "POST", path: "/api/sessions/" + telID + "/revoke", ip: "10.77.0.2", cookie: pc, origin: uiOrigin, site: "same-origin"}); r.Code != 200 {
		t.Fatalf("déconnexion à distance : %d %s", r.Code, r.Body)
	}
	select {
	case <-cut:
	case <-streamCtx.Done():
	case <-time.After(time.Second):
		t.Error("flux de la session déconnectée pas coupé")
	}
	if r := do(px, call{method: "GET", path: "/api/sessions", ip: "10.77.0.3", cookie: tel, site: "same-origin"}); r.Code != 401 {
		t.Errorf("téléphone après déconnexion à distance : %d", r.Code)
	}
	if r := do(px, call{method: "POST", path: "/api/logout", ip: "10.77.0.2", cookie: pc, origin: uiOrigin, site: "same-origin"}); r.Code != 200 {
		t.Errorf("déconnexion : %d", r.Code)
	}
	if r := do(px, call{method: "GET", path: "/api/sessions", ip: "10.77.0.2", cookie: pc, site: "same-origin"}); r.Code != 401 {
		t.Errorf("après déconnexion : %d", r.Code)
	}
}

func TestNoCookieWithoutName(t *testing.T) {
	px, u, stop := testUI(t, filepath.Join(t.TempDir(), "state.db"))
	defer stop()
	login := func(h http.Handler, host string) *httptest.ResponseRecorder {
		return do(h, call{method: "POST", path: "/api/login", ip: "10.77.0.2", host: host, origin: "http://" + host, body: `{"password":"` + testPw + `"}`})
	}
	// Interface servie par IP et port : un cookie partirait aussi vers les autres ports.
	u.byPort = true
	rec := login(px, "dev.10-77-0-1.nip.io:1")
	if len(rec.Result().Cookies()) != 0 || !strings.Contains(rec.Body.String(), "token") || !strings.Contains(rec.Body.String(), "nom d'hôte") {
		t.Errorf("par port : %v %s", rec.Result().Cookies(), rec.Body)
	}
	u.byPort = false
	// Hors proxy (listener local) : jeton seulement.
	rec = login(u.routes(), "127.0.0.1:1")
	if len(rec.Result().Cookies()) != 0 || !strings.Contains(rec.Body.String(), "token") {
		t.Errorf("listener local : %v %s", rec.Result().Cookies(), rec.Body)
	}
	// Un cookie présenté au listener local, sans IP connue, ne vaut rien.
	ck := loginCookie(t, px, "10.77.0.2")
	rec = do(u.routes(), call{method: "GET", path: "/api/sessions", ip: "127.0.0.1", host: "127.0.0.1:1", cookie: ck})
	if rec.Code != 401 {
		t.Errorf("cookie sur le listener local : %d", rec.Code)
	}
}

func TestDescribeAgent(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Mobile Safari/537.36":                       "Chrome · Android",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1": "Safari · iPhone",
		"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0":                                                                  "Firefox · Linux",
		"": "Navigateur",
	} {
		if got := describeAgent(ua); got != want {
			t.Errorf("%q : %q", ua, got)
		}
	}
}

// TestUIHarness sert l'interface derrière le vrai proxy, sur 127.0.0.1, avec
// une preview hostile, pour tests/ui/session.mjs (Chromium). Inactif sans
// PREVIEW_UI_HARNESS (chemin de la base) et PREVIEW_UI_HARNESS_PORT.
func TestUIHarness(t *testing.T) {
	db := os.Getenv("PREVIEW_UI_HARNESS")
	if db == "" {
		t.Skip("PREVIEW_UI_HARNESS non défini")
	}
	var port int
	fmt.Sscan(os.Getenv("PREVIEW_UI_HARNESS_PORT"), &port)
	base := "127-0-0-1.nip.io"
	px, u, stop := mountUI(t, db, "127.0.0.1", base, port, "127.0.0.0/8")
	defer stop()
	// Shell : un vrai serveur tmux, détaché, qui survit au redémarrage du
	// harnais comme l'unité systemd survit à celui du daemon. session.mjs
	// l'arrête à la fin.
	if _, err := exec.LookPath("tmux"); err == nil {
		hd := filepath.Dir(db)
		u.d.term = &shell.Tmux{Bin: "tmux", Sock: filepath.Join(hd, "tmux", "s"), Conf: filepath.Join(hd, "tmux", "c"), Home: hd,
			StartServer: func(_ context.Context, argv []string) error {
				c := exec.Command(argv[0], argv[1:]...)
				c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + hd, "LANG=C.UTF-8", "SHELL=/bin/bash"}
				c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
				if err := c.Start(); err != nil {
					return err
				}
				go c.Wait()
				return nil
			}}
		if err := u.d.term.Ensure(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	// Journal de ce que l'interface a reçu et répondu, pour vérifier côté serveur.
	type hit struct {
		Method, Path, Origin, Site string
		UI                         bool
		Status                     int
	}
	var hits []hit
	var hmu sync.Mutex
	inner := u.routes()
	px.Handle(uiLabel, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, code: 200}
		inner.ServeHTTP(rec, r)
		hmu.Lock()
		hits = append(hits, hit{r.Method, r.URL.Path, r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site"), r.Header.Get(uiHeader) == "1", rec.code})
		hmu.Unlock()
	}))
	// Une preview qui reçoit tout : elle note les cookies qui lui arrivent.
	var seen []string
	var mu sync.Mutex
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cookies" {
			mu.Lock()
			defer mu.Unlock()
			_ = json.NewEncoder(w).Encode(seen)
			return
		}
		if r.URL.Path == "/journal-interface" {
			hmu.Lock()
			defer hmu.Unlock()
			_ = json.NewEncoder(w).Encode(hits)
			return
		}
		mu.Lock()
		seen = append(seen, r.Header.Get("Cookie"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, hostilePage(fmt.Sprintf("http://dev.%s:%d", base, port)))
	}))
	defer evil.Close()
	_, ep, _ := net.SplitHostPort(strings.TrimPrefix(evil.URL, "http://"))
	var evilPort int
	fmt.Sscan(ep, &evilPort)
	_ = px.Publish(context.Background(), publish.Route{Label: "evil", Port: evilPort})
	fmt.Fprintf(os.Stdout, "HARNESS ready %s %d\n", testPw, port)
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	<-ctx.Done()
}

// hostilePage : ce qu'une page de preview écrite par un agent pourrait tenter.
func hostilePage(ui string) string {
	return `<!doctype html><meta charset="utf-8"><title>preview hostile</title><body><script>
const UI = "` + ui + `", out = {};
const t = async (k, f) => { try { out[k] = await f(); } catch (e) { out[k] = "bloqué : " + e.name; } };
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
(async () => {
  out.cookie_visible = document.cookie.includes("preview_session");
  await t("fetch_action", async () => (await fetch(UI + "/api/sessions/revoke-others", { method: "POST", credentials: "include" })).status);
  await t("fetch_lecture", async () => { const r = await fetch(UI + "/api/sessions", { credentials: "include" }); return r.status + " " + (await r.text()).slice(0, 40); });
  await t("no_cors_deconnexion", async () => { await fetch(UI + "/api/logout", { method: "POST", mode: "no-cors", credentials: "include" }); return "envoyée"; });
  await t("no_cors_suppression", async () => { await fetch(UI + "/api/previews/evil/delete", { method: "POST", mode: "no-cors", credentials: "include" }); return "envoyée"; });
  await t("websocket", () => new Promise((res) => { const w = new WebSocket(UI.replace("http", "ws") + "/api/sessions"); w.onopen = () => res("ouvert"); w.onerror = () => res("refusé"); setTimeout(() => res("délai"), 3000); }));
  await t("formulaire", () => new Promise((res) => {
    const f = document.createElement("iframe"); f.name = "cible"; document.body.append(f);
    const fm = document.createElement("form"); fm.method = "POST"; fm.action = UI + "/api/sessions/revoke-others"; fm.target = "cible";
    document.body.append(fm); f.onload = () => res("soumis"); fm.submit(); setTimeout(() => res("délai"), 3000);
  }));
  await t("image", () => new Promise((res) => { const i = new Image(); i.onload = () => res("chargée"); i.onerror = () => res("refusée"); i.src = UI + "/api/sessions"; }));
  await t("script_sans_cors", () => new Promise((res) => { const s = document.createElement("script"); s.onload = () => res("chargé"); s.onerror = () => res("refusé"); s.src = UI + "/api/previews"; document.body.append(s); }));
  await t("fetch_entete", async () => (await fetch(UI + "/api/sessions", { credentials: "include", headers: { "X-Preview-UI": "1" } })).status);
  // Le shell : ouvrir un onglet, obtenir un ticket, ouvrir le WebSocket.
  await t("shell_onglet", async () => { await fetch(UI + "/api/shell", { method: "POST", mode: "no-cors", credentials: "include", body: "{}" }); return "envoyée"; });
  await t("shell_ticket", async () => (await fetch(UI + "/api/shell/s1/ticket", { method: "POST", credentials: "include", headers: { "X-Preview-UI": "1" } })).status);
  await t("shell_liste", async () => { const r = await fetch(UI + "/api/shell", { credentials: "include" }); return r.status + " " + (await r.text()).slice(0, 40); });
  await t("shell_ws", () => new Promise((res) => { const w = new WebSocket(UI.replace("http", "ws") + "/api/shell/s1/ws?ticket=" + "ab".repeat(32)); w.onopen = () => res("ouvert"); w.onerror = () => res("refusé"); setTimeout(() => res("délai"), 3000); }));
  await wait(200);
  window.__out = out; document.title = "fini";
})();
</script>`
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (s *statusRecorder) WriteHeader(c int) { s.code = c; s.ResponseWriter.WriteHeader(c) }

// Hijack : le WebSocket du shell reprend la connexion.
func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := s.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("pas de Hijacker")
	}
	s.code = http.StatusSwitchingProtocols
	return h.Hijack()
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
