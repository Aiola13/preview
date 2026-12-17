package gateway

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type seen struct {
	cookie, host, xff atomic.Value
	hits              atomic.Int32
}

// setup : une appli de test qui note ce qu'elle reçoit, et sa passerelle.
func setup(t *testing.T) (*Gateway, *httptest.Server, *seen, *time.Time) {
	t.Helper()
	s := &seen{}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.cookie.Store(r.Header.Get("Cookie"))
		s.host.Store(r.Host)
		s.xff.Store(r.Header.Get("X-Forwarded-For"))
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "forgé"})
		http.SetCookie(w, &http.Cookie{Name: "app", Value: "1"})
		io.WriteString(w, "appli:"+r.URL.Path)
	}))
	t.Cleanup(app.Close)
	hash, err := Hash("k7m4-x9qp-2hrt")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	cfg := &Config{Listen: "127.0.0.1:4999", Target: app.URL, PasswordHash: hash, Secret: Secret(),
		Until: now.Add(time.Hour), Visits: filepath.Join(t.TempDir(), "visits.jsonl")}
	g, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.Now = func() time.Time { return now }
	gw := httptest.NewServer(g)
	t.Cleanup(gw.Close)
	return g, gw, s, &now
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func do(t *testing.T, method, u string, body url.Values, hdr map[string]string) (*http.Response, string) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(body.Encode())
	}
	req, _ := http.NewRequest(method, u, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	r, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r, string(b)
}

func login(t *testing.T, gw string, pw, ip string) *http.Response {
	r, _ := do(t, "POST", gw+"/__preview/login", url.Values{"password": {pw}, "next": {"/compte?x=1"}}, map[string]string{"CF-Connecting-IP": ip})
	return r
}

func cookieOf(r *http.Response) string {
	for _, c := range r.Cookies() {
		if c.Name == CookieName {
			return c.Name + "=" + c.Value
		}
	}
	return ""
}

func TestSansMotDePasse(t *testing.T) {
	_, gw, s, _ := setup(t)
	r, body := do(t, "GET", gw.URL+"/secret", nil, nil)
	if r.StatusCode != 401 || !strings.Contains(body, "Mot de passe") || strings.Contains(body, "appli") {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
	r, _ = do(t, "POST", gw.URL+"/api/x", url.Values{"a": {"1"}}, nil)
	if r.StatusCode != 401 {
		t.Fatalf("POST sans mot de passe : %d", r.StatusCode)
	}
	// Un cookie forgé, ou signé par une autre clé, ne suffit pas.
	other, _, _, _ := setup(t)
	for _, c := range []string{CookieName + "=v1.AAAA", CookieName + "=" + other.token(time.Now().Add(time.Hour)), CookieName + "=forgé"} {
		if r, _ := do(t, "GET", gw.URL+"/", nil, map[string]string{"Cookie": c}); r.StatusCode != 401 {
			t.Errorf("cookie %q accepté", c)
		}
	}
	if s.hits.Load() != 0 {
		t.Fatalf("l'appli a reçu %d requête(s) sans mot de passe", s.hits.Load())
	}
}

func TestConnexion(t *testing.T) {
	_, gw, s, _ := setup(t)
	r := login(t, gw.URL, "k7m4-x9qp-2hrt", "203.0.113.7")
	if r.StatusCode != 303 || r.Header.Get("Location") != "/compte?x=1" {
		t.Fatalf("%d %q", r.StatusCode, r.Header.Get("Location"))
	}
	var ck *http.Cookie
	for _, c := range r.Cookies() {
		if c.Name == CookieName {
			ck = c
		}
	}
	if ck == nil || !ck.Secure || !ck.HttpOnly || ck.Path != "/" || ck.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie : %+v", ck)
	}
	r, body := do(t, "GET", gw.URL+"/compte", nil, map[string]string{
		"Cookie": "app=1; " + cookieOf(r) + "; autre=2", "Host": "dev.10-77-0-1.nip.io", "CF-Connecting-IP": "203.0.113.7"})
	if r.StatusCode != 200 || body != "appli:/compte" {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
	// Le cookie de la passerelle n'arrive pas à l'appli, les autres oui.
	if c := s.cookie.Load().(string); c != "app=1; autre=2" {
		t.Errorf("cookies transmis : %q", c)
	}
	// Quel que soit le Host demandé (ici celui de l'interface), seule l'appli répond.
	if h := s.host.Load().(string); h != "dev.10-77-0-1.nip.io" {
		t.Errorf("Host : %q", h)
	}
	if x := s.xff.Load().(string); x != "203.0.113.7" {
		t.Errorf("X-Forwarded-For : %q", x)
	}
	// L'appli ne peut pas poser le cookie de la passerelle.
	for _, c := range r.Cookies() {
		if c.Name == CookieName {
			t.Error("cookie de la passerelle posé par l'appli")
		}
	}
}

func TestEssaisLimites(t *testing.T) {
	g, gw, _, now := setup(t)
	for i := 1; i <= ipFails; i++ {
		if r := login(t, gw.URL, "faux", "198.51.100.1"); r.StatusCode != 401 {
			t.Fatalf("essai %d : %d", i, r.StatusCode)
		}
	}
	// Bloqué, même avec le bon mot de passe.
	r := login(t, gw.URL, "k7m4-x9qp-2hrt", "198.51.100.1")
	if r.StatusCode != 429 || r.Header.Get("Retry-After") == "" || cookieOf(r) != "" {
		t.Fatalf("après %d échecs : %d", ipFails, r.StatusCode)
	}
	// Une autre IP n'est pas bloquée.
	if r := login(t, gw.URL, "k7m4-x9qp-2hrt", "198.51.100.2"); r.StatusCode != 303 {
		t.Fatalf("autre IP : %d", r.StatusCode)
	}
	// Le blocage tombe après la fenêtre.
	*now = now.Add(ipWindow + time.Second)
	if r := login(t, gw.URL, "k7m4-x9qp-2hrt", "198.51.100.1"); r.StatusCode != 303 {
		t.Fatalf("après le blocage : %d", r.StatusCode)
	}
	// Limite globale : beaucoup d'IP différentes finissent par tout bloquer.
	for i := 0; i < globalFails; i++ {
		login(t, gw.URL, "faux", "192.0.2."+strconv.Itoa(i))
	}
	if r := login(t, gw.URL, "k7m4-x9qp-2hrt", "203.0.113.99"); r.StatusCode != 429 {
		t.Fatalf("limite globale : %d", r.StatusCode)
	}
	_ = g
}

func TestExpiration(t *testing.T) {
	g, gw, s, now := setup(t)
	r := login(t, gw.URL, "k7m4-x9qp-2hrt", "203.0.113.7")
	ck := cookieOf(r)
	*now = g.cfg.Until
	for _, path := range []string{"/", "/__preview/login", "/__preview/health"} {
		r, body := do(t, "GET", gw.URL+path, nil, map[string]string{"Cookie": ck})
		if r.StatusCode != 410 || !strings.Contains(body, "expiré") {
			t.Errorf("%s après expiration : %d", path, r.StatusCode)
		}
	}
	if r := login(t, gw.URL, "k7m4-x9qp-2hrt", "203.0.113.8"); r.StatusCode != 410 {
		t.Errorf("connexion après expiration : %d", r.StatusCode)
	}
	if s.hits.Load() != 0 {
		t.Errorf("l'appli a reçu %d requête(s)", s.hits.Load())
	}
}

func TestRedirectionLocale(t *testing.T) {
	for in, want := range map[string]string{"/a?b=1": "/a?b=1", "//evil.example": "/", "https://evil.example": "/",
		"/\\evil.example": "/", "": "/", "/__preview/login": "/", "/a\r\nSet-Cookie: x": "/"} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q", in, got)
		}
	}
}

func TestJournal(t *testing.T) {
	g, gw, _, _ := setup(t)
	do(t, "GET", gw.URL+"/", nil, map[string]string{"CF-Connecting-IP": "203.0.113.7"})
	login(t, gw.URL, "faux", "203.0.113.7")
	ck := cookieOf(login(t, gw.URL, "k7m4-x9qp-2hrt", "203.0.113.7"))
	do(t, "GET", gw.URL+"/page", nil, map[string]string{"Cookie": ck, "Sec-Fetch-Dest": "document", "CF-Connecting-IP": "203.0.113.7"})
	do(t, "GET", gw.URL+"/app.js", nil, map[string]string{"Cookie": ck, "Sec-Fetch-Dest": "script", "CF-Connecting-IP": "203.0.113.7"})
	f, err := os.Open(g.cfg.Visits)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var events []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if !strings.Contains(sc.Text(), `"ip":"203.0.113.7"`) {
			t.Errorf("IP absente : %s", sc.Text())
		}
		for _, e := range []string{"refus", "login", "page"} {
			if strings.Contains(sc.Text(), `"event":"`+e+`"`) {
				events = append(events, e+" "+strings.Split(strings.Split(sc.Text(), `"path":"`)[1], `"`)[0])
			}
		}
	}
	if got := strings.Join(events, ", "); got != "refus /, refus /__preview/login, login /__preview/login, page /page" {
		t.Errorf("journal : %s", got)
	}
}

func TestConfig(t *testing.T) {
	ok := Config{Listen: "127.0.0.1:4999", Target: "http://127.0.0.1:4500", Secret: Secret(), Until: time.Now()}
	ok.PasswordHash, _ = Hash("x")
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Config){
		"écoute publique":   func(c *Config) { c.Listen = "0.0.0.0:4999" },
		"écoute WireGuard":  func(c *Config) { c.Listen = "10.77.0.1:4999" },
		"cible interface":   func(c *Config) { c.Target = "http://10.77.0.1:80" },
		"cible localhost":   func(c *Config) { c.Target = "http://localhost:4000" },
		"cible avec chemin": func(c *Config) { c.Target = "http://127.0.0.1:4000/api" },
		"cible elle-même":   func(c *Config) { c.Target = "http://127.0.0.1:4999" },
		"mot de passe brut": func(c *Config) { c.PasswordHash = "k7m4-x9qp-2hrt" },
		"clé courte":        func(c *Config) { c.Secret = "YWJj" },
	} {
		c := ok
		mod(&c)
		if c.Validate() == nil {
			t.Errorf("%s accepté", name)
		}
	}
	if p := Password(); len(p) != 14 || strings.ContainsAny(p, "01lio") || strings.Count(p, "-") != 2 {
		t.Errorf("mot de passe %q", p)
	}
}
