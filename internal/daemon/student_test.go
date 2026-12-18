package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"preview/internal/access"
	"preview/internal/runner"
	"preview/internal/store"
)

// fakeUnits remplace systemd et Podman : le build réussit (sauf si la
// commande contient « false »), l'application est un petit serveur HTTP sur
// le port publié, qui répond son nom.
type fakeUnits struct {
	mu   sync.Mutex
	srvs map[string]*http.Server
	cmds []string
}

func (f *fakeUnits) RunWait(_ context.Context, s runner.Spec) error {
	cmd := s.Argv[len(s.Argv)-1]
	f.mu.Lock()
	f.cmds = append(f.cmds, cmd)
	f.mu.Unlock()
	if strings.Contains(cmd, "false") {
		return errors.New("code de sortie 1")
	}
	return nil
}

func (f *fakeUnits) Start(_ context.Context, s runner.Spec) error {
	var port string
	for i, a := range s.Argv {
		if a == "--publish" {
			port = strings.Split(s.Argv[i+1], ":")[1]
		}
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		return err
	}
	unit := s.Unit
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "app %s cookie=%q", unit, r.Header.Get("Cookie"))
	})}
	go srv.Serve(l)
	f.mu.Lock()
	if f.srvs == nil {
		f.srvs = map[string]*http.Server{}
	}
	f.srvs[s.Unit] = srv
	f.mu.Unlock()
	return nil
}

func (f *fakeUnits) Stop(_ context.Context, unit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.srvs[unit]; s != nil {
		s.Close()
		delete(f.srvs, unit)
	}
}

func (f *fakeUnits) State(_ context.Context, unit string) (runner.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.srvs[unit] != nil {
		return runner.State{Active: "active"}, nil
	}
	return runner.State{Active: "inactive"}, nil
}

const stHost = "etudiant.10-77-0-1.nip.io:1"

// gitServer sert le proxy à git comme s'il arrivait de l'appareil ip.
func gitServer(t *testing.T, h http.Handler, ip string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = ip + ":40000"
		r.Host = stHost
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=e", "GIT_AUTHOR_EMAIL=e@x", "GIT_COMMITTER_NAME=e", "GIT_COMMITTER_EMAIL=e@x")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v : %v\n%s", args, err, out)
	}
	return string(out)
}

func gitFails(dir string, args ...string) (string, bool) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	return string(out), err != nil
}

// project crée un dépôt local avec un preview.yml et un fichier marqueur.
func project(t *testing.T, yml, mark string) string {
	dir := t.TempDir()
	gitRun(t, dir, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "preview.yml"), []byte(yml), 0o644)
	os.WriteFile(filepath.Join(dir, "mark.txt"), []byte(mark), 0o644)
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "-q", "-m", mark)
	return dir
}

const okYml = "image: node:22\nsetup: npm install\nrun: node server.js\n"

func waitState(t *testing.T, st *store.Store, label, want string) *store.StudentApp {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		a, err := st.StudentApp(label)
		if err == nil && a.State == want {
			return a
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s : état %+v (attendu %s), err %v", label, a, want, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestStudents(t *testing.T) {
	if _, err := os.Stat("/usr/lib/git-core/git-http-backend"); err != nil {
		t.Skip("git-http-backend absent")
	}
	db := filepath.Join(t.TempDir(), "state.db")
	px, u, stop := testUI(t, db)
	defer stop()
	d := u.d
	sock := startAccess(t)
	d.acc = newAccessCache(sock)
	px.Gate = d.gate
	ctx := context.Background()
	call := func(r access.Request) *access.Response {
		r.Password = accessPw
		resp, err := access.Call(ctx, sock, r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	call(access.Request{Action: "arm-firewall"})
	alice := call(access.Request{Action: "create", Name: "alice", Role: access.RoleGuest, ExpiresDays: 7}).Peer
	bob := call(access.Request{Action: "create", Name: "bob", Role: access.RoleGuest, ExpiresDays: 7}).Peer
	if alice.IP != "10.77.0.128" || bob.IP != "10.77.0.129" {
		t.Fatalf("adresses : %s %s", alice.IP, bob.IP)
	}
	if _, err := d.acc.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	d.conf.StudentImages = []string{"docker.io/library/node:22"}
	d.conf.StudentApps, d.conf.StudentMemory, d.conf.StudentCPU, d.conf.StudentRepoMB = 2, "1G", 1, 5
	d.conf.StudentIdle, d.conf.StudentIdleStop = time.Hour, "1h"
	d.locks = map[string]*sync.Mutex{}
	fu := &fakeUnits{}
	d.stu = &students{dir: t.TempDir(), bin: "/bin/true", units: fu, jobs: map[string]context.CancelFunc{}, notes: map[string]string{}}
	px.Handle(studentLabel, d.studentHandler())
	t.Cleanup(func() {
		for _, s := range fu.srvs {
			s.Close()
		}
	})

	aliceURL := gitServer(t, px, alice.IP) + "/git/site.git"
	bobURL := gitServer(t, px, bob.IP) + "/git/site.git"

	// Alice pousse : sa preview est construite et lancée.
	pa := project(t, okYml, "alice")
	gitRun(t, pa, "push", "-q", aliceURL, "main")
	waitState(t, d.store, "alice-site", "running")
	get := func(host, ip string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+host+"/", nil)
		req.RemoteAddr = ip + ":40000"
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		px.ServeHTTP(rec, req)
		return rec
	}
	if rec := get("alice-site.10-77-0-1.nip.io:1", alice.IP, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "app preview_student-alice-site") {
		t.Fatalf("alice vers sa preview : %d %s", rec.Code, rec.Body)
	}
	if rec := get("alice-site.10-77-0-1.nip.io:1", "10.77.0.2", nil); rec.Code != 200 {
		t.Fatalf("administrateur vers la preview d'alice : %d", rec.Code)
	}
	// Bob ne la joint pas, même réponse qu'une preview inconnue, en-têtes ou pas.
	denied := get("alice-site.10-77-0-1.nip.io:1", bob.IP, map[string]string{"X-Forwarded-For": alice.IP, "Forwarded": "for=" + alice.IP})
	unknown := get("rien-du-tout.10-77-0-1.nip.io:1", bob.IP, nil)
	if denied.Code != 403 || denied.Body.String() != unknown.Body.String() {
		t.Fatalf("bob vers la preview d'alice : %d", denied.Code)
	}
	// Ni l'un ni l'autre ne joint l'interface ; le refus montre leur page.
	if rec := get("dev.10-77-0-1.nip.io:1", alice.IP, nil); rec.Code != 403 || !strings.Contains(rec.Body.String(), "etudiant.10-77-0-1.nip.io") {
		t.Fatalf("alice vers l'interface : %d %s", rec.Code, rec.Body)
	}

	// Bob pousse un projet du même nom : un dépôt à lui, une preview à lui.
	pb := project(t, okYml, "bob")
	gitRun(t, pb, "push", "-q", bobURL, "main")
	waitState(t, d.store, "bob-site", "running")
	clone := filepath.Join(t.TempDir(), "c")
	gitRun(t, "/", "clone", "-q", bobURL, clone)
	if b, _ := os.ReadFile(filepath.Join(clone, "mark.txt")); string(b) != "bob" {
		t.Fatalf("bob clone son dépôt et lit %q", b)
	}
	// Aucun chemin ne mène au dépôt d'un autre.
	for _, p := range []string{"/git/../" + alice.ID + "/repos/site.git/info/refs?service=git-upload-pack",
		"/git/%2e%2e%2f" + alice.ID + "%2frepos%2fsite.git/info/refs?service=git-upload-pack",
		"/git/site.git/HEAD", "/git/site.git/config", "/git/site.git/objects/info/packs"} {
		req := httptest.NewRequest("GET", "http://"+stHost+p, nil)
		req.RemoteAddr = bob.IP + ":40000"
		rec := httptest.NewRecorder()
		px.ServeHTTP(rec, req)
		if rec.Code == 200 && strings.Contains(rec.Body.String(), "alice") {
			t.Fatalf("%s : %d %s", p, rec.Code, rec.Body)
		}
		if p != "/git/site.git/HEAD" && rec.Code == 200 {
			t.Fatalf("%s servi : %s", p, rec.Body)
		}
	}
	// Un push ne venant pas d'un accès est refusé.
	if out, failed := gitFails(pb, "push", gitServer(t, px, "10.77.0.250")+"/git/site.git", "main"); !failed {
		t.Fatalf("push d'une adresse sans accès accepté : %s", out)
	}

	// Page étudiant : seulement ses previews, en-tête et origine exigés.
	api := func(method, path, ip, origin string, ui bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://"+stHost+path, nil)
		req.RemoteAddr = ip + ":40000"
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if ui {
			req.Header.Set("X-Preview-UI", "1")
		}
		rec := httptest.NewRecorder()
		px.ServeHTTP(rec, req)
		return rec
	}
	stOrigin := "http://" + stHost
	rec := api("GET", "/api/me", alice.IP, "", true)
	var me struct {
		Name string           `json:"name"`
		Apps []studentAppView `json:"apps"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &me)
	if rec.Code != 200 || me.Name != "alice" || len(me.Apps) != 1 || me.Apps[0].Label != "alice-site" || strings.Contains(rec.Body.String(), "bob") {
		t.Fatalf("page d'alice : %d %s", rec.Code, rec.Body)
	}
	if rec := api("GET", "/api/me", alice.IP, "", false); rec.Code != 403 {
		t.Fatalf("sans X-Preview-UI : %d", rec.Code)
	}
	if rec := api("POST", "/api/apps/alice-site/stop", alice.IP, "http://alice-site.10-77-0-1.nip.io:1", true); rec.Code != 403 {
		t.Fatalf("action depuis une preview : %d", rec.Code)
	}
	if rec := api("POST", "/api/apps/alice-site/stop", alice.IP, "", true); rec.Code != 403 {
		t.Fatalf("action sans origine : %d", rec.Code)
	}
	if rec := api("POST", "/api/apps/bob-site/stop", alice.IP, stOrigin, true); rec.Code != 404 {
		t.Fatalf("alice arrête la preview de bob : %d", rec.Code)
	}
	if rec := api("GET", "/api/apps/bob-site/log", alice.IP, "", true); rec.Code != 404 {
		t.Fatalf("alice lit le journal de bob : %d", rec.Code)
	}
	if rec := api("GET", "/api/me", "10.77.0.250", "", true); rec.Code != 403 {
		t.Fatalf("adresse sans accès : %d", rec.Code)
	}
	if rec := api("GET", "/", alice.IP, "", false); rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("page : %d", rec.Code)
	}

	// Une deuxième branche, puis une troisième au-delà de la limite (2).
	gitRun(t, pa, "checkout", "-q", "-b", "feature/titre")
	os.WriteFile(filepath.Join(pa, "mark.txt"), []byte("alice v2"), 0o644)
	gitRun(t, pa, "commit", "-q", "-am", "v2")
	gitRun(t, pa, "push", "-q", aliceURL, "feature/titre")
	waitState(t, d.store, "alice-site-feature-titre", "running")
	gitRun(t, pa, "checkout", "-q", "-b", "trois")
	gitRun(t, pa, "push", "-q", aliceURL, "trois")
	if apps, _ := d.store.StudentApps(alice.ID); len(apps) != 2 {
		t.Fatalf("limite de previews : %d", len(apps))
	}
	if !strings.Contains(d.stu.notes[alice.ID], "2 previews au plus") {
		t.Fatalf("message de limite : %q", d.stu.notes[alice.ID])
	}
	// Supprimer une branche supprime sa preview.
	gitRun(t, pa, "push", "-q", aliceURL, ":feature/titre")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := d.store.StudentApp("alice-site-feature-titre"); errors.Is(err, store.ErrNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("branche supprimée : preview toujours là")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// preview.yml invalide : échec lisible, pas de lancement.
	bad := project(t, "image: alpine:3\nrun: sh\n", "bad")
	gitRun(t, bad, "push", "-q", strings.Replace(aliceURL, "site.git", "mauvais.git", 1), "main")
	if a := waitState(t, d.store, "alice-mauvais", "failed"); !strings.Contains(a.LastError, "non autorisée") {
		t.Fatalf("image refusée : %q", a.LastError)
	}
	for _, c := range fu.cmds {
		if strings.Contains(c, "alpine") {
			t.Fatal("une image non autorisée a été lancée")
		}
	}

	// Action de l'étudiant : arrêter sa preview.
	if rec := api("POST", "/api/apps/alice-site/stop", alice.IP, stOrigin, true); rec.Code != 200 {
		t.Fatalf("arrêt : %d %s", rec.Code, rec.Body)
	}
	if rec := get("alice-site.10-77-0-1.nip.io:1", alice.IP, nil); rec.Code == 200 {
		t.Fatal("preview arrêtée encore servie")
	}

	// Révocation : tout ce qui est à alice disparaît, bob ne perd rien.
	call(access.Request{Action: "revoke", ID: alice.ID})
	list, err := d.acc.refresh(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d.studentReconcile(ctx, list)
	if apps, _ := d.store.StudentApps(alice.ID); len(apps) != 0 {
		t.Fatalf("révoquée : %d previews restent", len(apps))
	}
	if _, err := os.Stat(d.studentHome(alice.ID)); !os.IsNotExist(err) {
		t.Fatal("révoquée : son dossier reste")
	}
	if rec := get("bob-site.10-77-0-1.nip.io:1", bob.IP, nil); rec.Code != 200 {
		t.Fatalf("bob après la révocation d'alice : %d", rec.Code)
	}
	if out, failed := gitFails(pa, "push", aliceURL, "main"); !failed {
		t.Fatalf("push après révocation accepté : %s", out)
	}

	// Désactivé : ses previews s'arrêtent, son dépôt reste.
	call(access.Request{Action: "disable", ID: bob.ID})
	list, _ = d.acc.refresh(ctx)
	d.studentReconcile(ctx, list)
	if a, _ := d.store.StudentApp("bob-site"); a == nil || a.State != "stopped" {
		t.Fatalf("désactivé : %+v", a)
	}
	if _, err := os.Stat(filepath.Join(d.studentRepos(bob.ID), "site.git")); err != nil {
		t.Fatal("désactivé : dépôt effacé")
	}
}

func TestStudentConfig(t *testing.T) {
	for _, c := range []struct{ owner, project, branch, want string }{
		{"alice", "site", "main", "alice-site"},
		{"alice", "site", "master", "alice-site"},
		{"alice", "site", "feature/Été", "alice-site-feature-ete"},
	} {
		if got := studentLabelFor(c.owner, c.project, c.branch); got != c.want {
			t.Errorf("%v : %s", c, got)
		}
	}
}
