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
