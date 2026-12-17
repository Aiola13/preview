package publish

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func TestLabelOf(t *testing.T) {
	p := &Proxy{BaseDomain: "10-77-0-1.nip.io"}
	cases := map[string]string{
		"demo-main.10-77-0-1.nip.io":      "demo-main",
		"Demo-Main.10-77-0-1.NIP.IO:80":   "demo-main",
		"demo-main.10-77-0-1.nip.io.":     "demo-main",
		"a.b.10-77-0-1.nip.io":            "",
		"10-77-0-1.nip.io":                "",
		"demo-main.10-77-0-1.nip.io.evil": "",
		"evil.com":                        "",
	}
	for in, want := range cases {
		if got := p.labelOf(in); got != want {
			t.Errorf("labelOf(%q) = %q, attendu %q", in, got, want)
		}
	}
}

func TestProxy(t *testing.T) {
	var gotHost string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		io.WriteString(w, "ok "+r.URL.Path)
	}))
	defer backend.Close()
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	port, _ := strconv.Atoi(portStr)

	_, allow, _ := net.ParseCIDR("127.0.0.0/8")
	var touched string
	p := &Proxy{ListenIP: "127.0.0.1", HTTPPort: 80, BaseDomain: "x.nip.io", Allow: allow, OnRequest: func(l string) { touched = l }}
	p.Start(context.Background())
	_ = p.Publish(context.Background(), Route{Label: "app-main", Port: port})
	h := p.guard(http.HandlerFunc(p.serveHost))

	req := httptest.NewRequest("GET", "http://app-main.x.nip.io/page", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "ok /page" || gotHost != "app-main.x.nip.io" || touched != "app-main" {
		t.Errorf("relais : %d %q host=%q touched=%q", rec.Code, rec.Body.String(), gotHost, touched)
	}

	req = httptest.NewRequest("GET", "http://autre.x.nip.io/", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Errorf("preview inconnue : %d", rec.Code)
	}

	req = httptest.NewRequest("GET", "http://app-main.x.nip.io/", nil)
	req.RemoteAddr = "203.0.113.5:5000"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Errorf("adresse hors du réseau autorisé : %d", rec.Code)
	}

	_ = p.Unpublish(context.Background(), "app-main")
	req = httptest.NewRequest("GET", "http://app-main.x.nip.io/", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Errorf("après Unpublish : %d", rec.Code)
	}
}

func TestProxyClientAndCookie(t *testing.T) {
	var got http.Header
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
	}))
	defer backend.Close()
	_, portStr, _ := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	port, _ := strconv.Atoi(portStr)
	_, allow, _ := net.ParseCIDR("10.77.0.0/24")
	p := &Proxy{ListenIP: "127.0.0.1", HTTPPort: 1, BaseDomain: "x.nip.io", Allow: allow}
	p.Start(context.Background())
	_ = p.Publish(context.Background(), Route{Label: "app", Port: port})
	var seen net.IP
	var seenXFF string
	p.Handle("dev", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, seenXFF = ClientIP(r), r.Header.Get("X-Forwarded-For")
	}))

	// La preview ne reçoit jamais le cookie de session, ni l'IP inventée par le client.
	req := httptest.NewRequest("GET", "http://app.x.nip.io/", nil)
	req.RemoteAddr = "10.77.0.3:4000"
	req.Header.Set("Cookie", "a=1; "+SessionCookie+"=secret; b=2")
	req.Header.Add("Cookie", SessionCookie+"=encore")
	req.Header.Set("X-Forwarded-For", "10.77.0.2")
	p.ServeHTTP(httptest.NewRecorder(), req)
	if c := strings.Join(got.Values("Cookie"), "|"); strings.Contains(c, "secret") || strings.Contains(c, "encore") || c != "a=1; b=2" {
		t.Errorf("cookie transmis à la preview : %q", c)
	}
	if xff := got.Get("X-Forwarded-For"); xff != "10.77.0.3" {
		t.Errorf("X-Forwarded-For vers la preview : %q", xff)
	}

	// L'interface, servie dans le process, connaît l'IP de la connexion.
	req = httptest.NewRequest("GET", "http://dev.x.nip.io/", nil)
	req.RemoteAddr = "10.77.0.3:4000"
	req.Header.Set("X-Forwarded-For", "10.77.0.2")
	p.ServeHTTP(httptest.NewRecorder(), req)
	if seen.String() != "10.77.0.3" || seenXFF != "" {
		t.Errorf("interface : IP %v, X-Forwarded-For %q", seen, seenXFF)
	}
	if ClientIP(httptest.NewRequest("GET", "/", nil)) != nil {
		t.Error("requête hors proxy : IP inventée")
	}
}

func TestStripCookie(t *testing.T) {
	h := http.Header{}
	h.Set("Cookie", SessionCookie+"=x")
	stripCookie(h, SessionCookie)
	if _, ok := h["Cookie"]; ok {
		t.Errorf("en-tête Cookie vide gardé : %v", h)
	}
	h.Set("Cookie", "preview_session_old=1;"+SessionCookie+" = y ;z=3")
	stripCookie(h, SessionCookie)
	if h.Get("Cookie") != "preview_session_old=1; z=3" {
		t.Errorf("%q", h.Get("Cookie"))
	}
}
