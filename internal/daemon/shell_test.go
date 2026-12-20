package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"preview/internal/shell"
	"preview/internal/store"
)

// testTmux démarre un vrai serveur tmux, dans un process à part, comme
// l'unité systemd de production.
func testTmux(t *testing.T) *shell.Tmux {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux absent")
	}
	dir, err := os.MkdirTemp("/tmp", "pvsh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var srv *exec.Cmd
	tm := &shell.Tmux{Bin: "tmux", Sock: filepath.Join(dir, "run", "s"), Conf: filepath.Join(dir, "run", "c"), Home: t.TempDir(),
		StartServer: func(_ context.Context, argv []string) error {
			srv = exec.Command(argv[0], argv[1:]...)
			srv.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "LANG=C.UTF-8", "SHELL=/bin/bash"}
			srv.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			return srv.Start()
		}}
	if err := tm.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if srv != nil && srv.Process != nil {
			_ = syscall.Kill(-srv.Process.Pid, syscall.SIGKILL)
			_ = srv.Wait()
		}
	})
	return tm
}

const uiHost = "dev.10-77-0-1.nip.io:1"

// wsServer sert le proxy comme s'il recevait la connexion de l'appareil ip.
func wsServer(t *testing.T, h http.Handler, ip string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = ip + ":40000"
		r.Host = uiHost
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

type term struct {
	c   *websocket.Conn
	mu  sync.Mutex
	buf bytes.Buffer
	end chan websocket.StatusCode
}

func dialShell(base, tab, ticket, origin, cookie string) (*term, *http.Response, error) {
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	if cookie != "" {
		h.Set("Cookie", cookie)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, resp, err := websocket.Dial(ctx, base+"/api/shell/"+tab+"/ws?cols=100&rows=30&ticket="+ticket, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		return nil, resp, err
	}
	tm := &term{c: c, end: make(chan websocket.StatusCode, 1)}
	go func() {
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				tm.end <- websocket.CloseStatus(err)
				return
			}
			tm.mu.Lock()
			tm.buf.Write(data)
			tm.mu.Unlock()
		}
	}()
	return tm, resp, nil
}

func (tm *term) send(s string) {
	_ = tm.c.Write(context.Background(), websocket.MessageBinary, []byte(s))
}

func (tm *term) wait(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		tm.mu.Lock()
		ok := strings.Contains(tm.buf.String(), want)
		tm.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			tm.mu.Lock()
			t.Fatalf("%q jamais affiché :\n%s", want, tm.buf.String())
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func (tm *term) closedWith(t *testing.T, want websocket.StatusCode) {
	t.Helper()
	select {
	case got := <-tm.end:
		if got != want {
			t.Fatalf("fermé avec %d, attendu %d", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("toujours ouvert, attendu une fermeture %d", want)
	}
}

func TestShell(t *testing.T) {
	db := filepath.Join(t.TempDir(), "state.db")
	px, u, stop := testUI(t, db)
	defer stop()
	tmx := testTmux(t)
	u.d.term = tmx
	var logs syncBuffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)

	ck := loginCookie(t, px, "10.77.0.2")
	ui := func(method, path, ip, origin, body string, noUI bool) *httptest.ResponseRecorder {
		return do(px, call{method: method, path: path, ip: ip, origin: origin, cookie: ck, body: body, noUI: noUI})
	}
	ticket := func(tab string) string {
		rec := ui("POST", "/api/shell/"+tab+"/ticket", "10.77.0.2", uiOrigin, "", false)
		if rec.Code != 200 {
			t.Fatalf("ticket : %d %s", rec.Code, rec.Body)
		}
		var r struct{ Ticket string }
		_ = json.Unmarshal(rec.Body.Bytes(), &r)
		return r.Ticket
	}

	// Un onglet dans le dossier d'une preview connue ; aucun autre chemin.
	wt := t.TempDir()
	if err := u.d.store.Save(&store.Preview{Path: wt, Label: "site-main", Port: 4100, Project: "site", Branch: "main", Type: "web", Desired: "running", State: "running"}); err != nil {
		t.Fatal(err)
	}
	rec := ui("POST", "/api/shell", "10.77.0.2", uiOrigin, `{"preview":"site-main"}`, false)
	var tab shell.Tab
	_ = json.Unmarshal(rec.Body.Bytes(), &tab)
	if rec.Code != 200 || tab.ID != "s1" || tab.Dir != wt || tab.Title != "site-main" {
		t.Fatalf("onglet de preview : %d %s", rec.Code, rec.Body)
	}
	for _, body := range []string{`{"preview":"../../etc"}`, `{"preview":"inconnue"}`, `{"dir":"/etc"}`} {
		rec := ui("POST", "/api/shell", "10.77.0.2", uiOrigin, body, false)
		if body == `{"dir":"/etc"}` {
			_ = json.Unmarshal(rec.Body.Bytes(), &tab)
			if rec.Code != 200 || tab.Dir != tmx.Home {
				t.Fatalf("dir ignoré : %d %s", rec.Code, rec.Body)
			}
			continue
		}
		if rec.Code != 404 {
			t.Fatalf("%s : %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := ui("GET", "/api/shell", "10.77.0.2", "", "", false); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"available":true`) || !strings.Contains(rec.Body.String(), `"s2"`) {
		t.Fatalf("liste : %d %s", rec.Code, rec.Body)
	}

	// Une page de preview ne peut ni obtenir de ticket, ni appeler l'API :
	// Origin d'une preview refusé, en-tête X-Preview-UI exigé.
	prevOrigin := "http://site-main.10-77-0-1.nip.io:1"
	if rec := ui("POST", "/api/shell/s1/ticket", "10.77.0.2", prevOrigin, "", false); rec.Code != 403 {
		t.Fatalf("ticket depuis une preview : %d", rec.Code)
	}
	if rec := ui("POST", "/api/shell/s1/ticket", "10.77.0.2", uiOrigin, "", true); rec.Code != 401 {
		t.Fatalf("ticket sans X-Preview-UI : %d", rec.Code)
	}
	if rec := ui("POST", "/api/shell", "10.77.0.2", prevOrigin, `{}`, false); rec.Code != 403 {
		t.Fatalf("onglet depuis une preview : %d", rec.Code)
	}
	if rec := ui("GET", "/api/shell", "10.77.0.2", "", "", true); rec.Code != 401 {
		t.Fatalf("liste sans X-Preview-UI (balise, formulaire) : %d", rec.Code)
	}
	if rec := ui("POST", "/api/shell", "10.77.0.130", uiOrigin, `{}`, false); rec.Code != 403 {
		t.Fatalf("invité : %d", rec.Code)
	}

	base := wsServer(t, px, "10.77.0.2")
	// Le WebSocket : jamais depuis l'origine d'une preview, même avec un ticket
	// valide et le cookie (même site : le navigateur l'enverrait).
	tk := ticket("s1")
	if _, resp, err := dialShell(base, "s1", tk, prevOrigin, ck); err == nil || resp == nil || resp.StatusCode != 403 {
		t.Fatalf("WebSocket depuis une preview : %v %v", err, resp)
	}
	for name, c := range map[string]struct{ tab, ticket, origin, cookie string }{
		"sans ticket":       {"s1", "", uiOrigin, ck},
		"ticket inventé":    {"s1", strings.Repeat("ab", 32), uiOrigin, ck},
		"sans Origin":       {"s1", ticket("s1"), "", ck},
		"sans cookie":       {"s1", ticket("s1"), uiOrigin, ""},
		"autre onglet":      {"s2", ticket("s1"), uiOrigin, ck},
		"onglet invalide":   {"..", ticket("s1"), uiOrigin, ck},
		"cookie d'un autre": {"s1", ticket("s1"), uiOrigin, loginCookie(t, px, "10.77.0.2")},
	} {
		if _, resp, err := dialShell(base, c.tab, c.ticket, c.origin, c.cookie); err == nil || resp == nil || resp.StatusCode < 400 {
			t.Errorf("%s : accepté", name)
		}
	}
	// Un ticket pris depuis un autre appareil ne sert pas ici.
	if _, resp, err := dialShell(wsServer(t, px, "10.77.0.3"), "s1", ticket("s1"), uiOrigin, ck); err == nil || resp.StatusCode != 401 {
		t.Fatal("ticket utilisé depuis un autre appareil")
	}

	// Le bon chemin : une commande, dans le worktree de la preview.
	tk = ticket("s1")
	sh, _, err := dialShell(base, "s1", tk, uiOrigin, ck)
	if err != nil {
		t.Fatal(err)
	}
	sh.send("pwd; echo SECRET-TAPE-$((6*7))\r")
	sh.wait(t, "SECRET-TAPE-42")
	sh.wait(t, wt)
	_ = sh.c.Write(context.Background(), websocket.MessageText, []byte(`{"cols":61,"rows":17}`))
	// tmux transmet la taille au shell un instant après (SIGWINCH).
	for i := 0; i < 20; i++ {
		time.Sleep(100 * time.Millisecond)
		sh.send("stty size\r")
		sh.mu.Lock()
		ok := strings.Contains(sh.buf.String(), "17 61")
		sh.mu.Unlock()
		if ok {
			break
		}
	}
	sh.wait(t, "17 61")
	// Ticket à usage unique.
	if _, resp, err := dialShell(base, "s1", tk, uiOrigin, ck); err == nil || resp.StatusCode != 401 {
		t.Fatal("ticket réutilisé")
	}
	// Fermer le navigateur détache ; la session continue.
	sh.c.Close(websocket.StatusNormalClosure, "")
	time.Sleep(200 * time.Millisecond)
	if !tmx.Has(context.Background(), "s1") {
		t.Fatal("fermer le navigateur a fermé l'onglet")
	}

	// Redémarrage du daemon : une nouvelle interface, même base, même serveur
	// tmux. Le cookie vaut toujours, l'onglet et son état sont là.
	px2, u2, stop2 := testUI(t, db)
	defer stop2()
	u2.d.term = &shell.Tmux{Bin: "tmux", Sock: tmx.Sock, Conf: tmx.Conf, Home: tmx.Home, StartServer: func(context.Context, []string) error {
		return errors.New("le serveur tmux aurait dû survivre")
	}}
	rec = do(px2, call{method: "POST", path: "/api/shell/s1/ticket", ip: "10.77.0.2", origin: uiOrigin, cookie: ck})
	var r2 struct{ Ticket string }
	_ = json.Unmarshal(rec.Body.Bytes(), &r2)
	sh, _, err = dialShell(wsServer(t, px2, "10.77.0.2"), "s1", r2.Ticket, uiOrigin, ck)
	if err != nil {
		t.Fatalf("après redémarrage : %d %s %v", rec.Code, rec.Body, err)
	}
	sh.wait(t, "SECRET-TAPE-42") // l'écran est redessiné

	// Session fermée (déconnexion à distance, accès révoqué) : coupé tout de suite.
	var sessions []struct {
		ID      string `json:"id"`
		Current bool   `json:"current"`
	}
	_ = json.Unmarshal(do(px2, call{method: "GET", path: "/api/sessions", ip: "10.77.0.2", cookie: ck}).Body.Bytes(), &sessions)
	for _, s := range sessions {
		if s.Current {
			u2.closeSession(s.ID, "test")
		}
	}
	sh.closedWith(t, 4401)
	if !tmx.Has(context.Background(), "s1") {
		t.Fatal("la session tmux doit survivre à la déconnexion")
	}

	// exit dans le shell : l'onglet se ferme, le navigateur l'apprend.
	ck2 := loginCookie(t, px2, "10.77.0.2")
	rec = do(px2, call{method: "POST", path: "/api/shell/s2/ticket", ip: "10.77.0.2", origin: uiOrigin, cookie: ck2})
	_ = json.Unmarshal(rec.Body.Bytes(), &r2)
	sh, _, err = dialShell(wsServer(t, px2, "10.77.0.2"), "s2", r2.Ticket, uiOrigin, ck2)
	if err != nil {
		t.Fatal(err)
	}
	sh.send("echo pret-$((1+1)); exit\r")
	sh.closedWith(t, 4404)
	if rec := do(px2, call{method: "POST", path: "/api/shell/s2/ticket", ip: "10.77.0.2", origin: uiOrigin, cookie: ck2}); rec.Code != 404 {
		t.Fatalf("ticket d'un onglet fermé : %d", rec.Code)
	}
	if rec := do(px2, call{method: "POST", path: "/api/shell/s1/close", ip: "10.77.0.2", origin: uiOrigin, cookie: ck2}); rec.Code != 200 || tmx.Has(context.Background(), "s1") {
		t.Fatalf("fermer un onglet : %d %s", rec.Code, rec.Body)
	}

	// Rien de ce qui est tapé ou affiché n'est journalisé.
	if strings.Contains(logs.String(), "SECRET-TAPE") || strings.Contains(logs.String(), "6*7") {
		t.Fatalf("saisie journalisée :\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "shell : onglet s1 ouvert") {
		t.Fatalf("journal des onglets absent :\n%s", logs.String())
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
