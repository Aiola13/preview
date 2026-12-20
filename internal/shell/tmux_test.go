package shell

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestTmux lance un vrai serveur tmux, dans un process à part (en production :
// une unité systemd), sur un socket de test.
func TestTmux(t *testing.T) {
	tm := NewTest(t)
	ctx := context.Background()

	if tabs, err := tm.List(ctx); err != nil || len(tabs) != 0 {
		t.Fatalf("liste de départ : %v %v", tabs, err)
	}
	a, err := tm.New(ctx, "", "")
	if err != nil || a.ID != "s1" || a.Title != "shell 1" || a.Dir != tm.Home {
		t.Fatalf("premier onglet : %+v %v", a, err)
	}
	dir := t.TempDir()
	b, err := tm.New(ctx, "site-main", dir)
	if err != nil || b.ID != "s2" {
		t.Fatalf("onglet dans un dossier : %+v %v", b, err)
	}
	tabs, _ := tm.List(ctx)
	if len(tabs) != 2 || tabs[1].Title != "site-main" || tabs[1].Dir != dir {
		t.Fatalf("liste : %+v", tabs)
	}
	for _, c := range []struct{ title, dir string }{{"", "relatif"}, {"", "/nexiste/pas"}, {"$(id)", ""}, {"a\tb", ""}} {
		if _, err := tm.New(ctx, c.title, c.dir); err == nil {
			t.Errorf("onglet accepté : %+v", c)
		}
	}
	for _, id := range []string{"", "s0", "s01", "1", "s1;id", "=s1", "s1 ", "../s1", "s12345"} {
		if tm.Has(ctx, id) || ValidID(id) {
			t.Errorf("identifiant accepté : %q", id)
		}
	}

	// Attaché : une commande, puis on se détache ; la session continue.
	p, err := tm.Attach("s2", 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	out := &screen{}
	go io.Copy(out, p)
	io.WriteString(p, "pwd; echo marqueur-$((40+2)); export GARDE=oui\r")
	out.wait(t, "marqueur-42")
	out.wait(t, dir)
	p.Close()
	if !tm.Has(ctx, "s2") {
		t.Fatal("détacher a fermé la session")
	}

	// Un nouveau gestionnaire, comme après un redémarrage du daemon : la
	// session, son écran et son état sont là.
	tm2 := &Tmux{Bin: "tmux", Sock: tm.Sock, Conf: tm.Conf, Home: tm.Home, StartServer: func(context.Context, []string) error {
		t.Fatal("le serveur a été relancé")
		return nil
	}}
	if err := tm2.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	p, err = tm2.Attach("s2", 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	out = &screen{}
	go io.Copy(out, p)
	out.wait(t, "marqueur-42") // tmux redessine l'écran
	io.WriteString(p, "echo garde=$GARDE\r")
	out.wait(t, "garde=oui")
	// exit ferme l'onglet ; le client se termine.
	io.WriteString(p, "exit\r")
	deadline := time.Now().Add(5 * time.Second)
	for tm2.Has(ctx, "s2") {
		if time.Now().After(deadline) {
			t.Fatal("exit n'a pas fermé l'onglet")
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.Close()

	// Fermer, et la limite d'onglets.
	if err := tm.Close(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := tm.Close(ctx, "s1"); err != ErrNoTab {
		t.Fatalf("fermer deux fois : %v", err)
	}
	for i := 0; i < MaxTabs; i++ {
		if _, err := tm.New(ctx, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tm.New(ctx, "", ""); err != ErrTooMany {
		t.Fatalf("au-delà de la limite : %v", err)
	}
	if _, err := tm.Attach("s99", 80, 24); err != ErrNoTab {
		t.Fatalf("attacher un onglet absent : %v", err)
	}
}

// Le shell ne reçoit pas l'environnement du daemon.
func TestTmuxEnv(t *testing.T) {
	t.Setenv("PREVIEW_SECRET_DU_DAEMON", "fuite")
	tm := NewTest(t)
	ctx := context.Background()
	if _, err := tm.New(ctx, "", ""); err != nil {
		t.Fatal(err)
	}
	p, err := tm.Attach("s1", 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	out := &screen{}
	go io.Copy(out, p)
	io.WriteString(p, "echo compte=$(env | grep -c PREVIEW_SECRET) shell=$0\r")
	out.wait(t, "compte=0 shell=-bash") // shell de connexion, sans la variable du daemon
}

// NewTest démarre un serveur tmux de test et l'arrête à la fin du test.
func NewTest(t *testing.T) *Tmux {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux absent")
	}
	dir, err := os.MkdirTemp("/tmp", "pvsh") // court : un socket unix a 108 caractères au plus
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var srv *exec.Cmd
	tm := &Tmux{Bin: "tmux", Sock: filepath.Join(dir, "run", "s"), Conf: filepath.Join(dir, "run", "c"), Home: t.TempDir(),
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

type screen struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *screen) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(b)
}
func (s *screen) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.buf.String() }
func (s *screen) wait(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !strings.Contains(s.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("%q jamais affiché ; écran :\n%s", want, s.String())
		}
		time.Sleep(30 * time.Millisecond)
	}
}
