package share

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"preview/internal/config"
	"preview/internal/runner"
)

func cfgOf(t *testing.T, yml string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte(yml))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const baseYml = "name: app\ntype: web\nrun: pnpm dev\nenv_file: .env.preview\n"

func TestWriteEnv(t *testing.T) {
	repo := t.TempDir()
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".env", "SECRET=prod\n")
	write(".env.preview", "SECRET=dev\n")
	write(".env.share", "# test\nexport API_KEY='test-key'\nDEMO=\"oui\"\n")
	a := &App{Dir: t.TempDir(), Label: "app-main"}
	c := cfgOf(t, baseYml+"share:\n  image: docker.io/library/node:22\n  run: node s.js\n  env_file: .env.share\n  env:\n    DATABASE_URL: file:${PREVIEW_DATA_DIR}/test.db\n    OTHER: $HOME\n")
	if err := a.writeEnv(repo, c, "https://a-b.trycloudflare.com"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(a.envFile())
	got := string(data)
	for _, want := range []string{"API_KEY=test-key\n", "DEMO=oui\n", "DATABASE_URL=file:/data/test.db\n", "OTHER=$HOME\n",
		"NODE_ENV=production\n", "PORT=8080\n", "PREVIEW_ID=app-main-share\n", "PREVIEW_DATA_DIR=/data\n",
		"PREVIEW_URL=https://a-b.trycloudflare.com\n", "PREVIEW_HOST=a-b.trycloudflare.com\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("manque %q dans\n%s", want, got)
		}
	}
	if strings.Contains(got, "SECRET") {
		t.Fatalf("le .env habituel a fuité :\n%s", got)
	}

	// Un lien symbolique vers le .env habituel, ou vers env_file, est refusé.
	for _, target := range []string{".env", ".env.preview"} {
		_ = os.Remove(filepath.Join(repo, ".env.lien"))
		if err := os.Symlink(target, filepath.Join(repo, ".env.lien")); err != nil {
			t.Fatal(err)
		}
		c.Share.EnvFile = ".env.lien"
		if err := a.writeEnv(repo, c, ""); err == nil || !strings.Contains(err.Error(), "habituel") {
			t.Errorf("lien vers %s : %v", target, err)
		}
	}
	// Hors du projet : refusé.
	c.Share.EnvFile = "../x"
	if err := a.writeEnv(repo, c, ""); err == nil {
		t.Error("env_file hors du projet accepté")
	}
	// Une variable fournie par preview ne vient jamais du fichier.
	write(".env.share", "PREVIEW_ID=autre\n")
	c.Share.EnvFile = ".env.share"
	if err := a.writeEnv(repo, c, ""); err == nil || !strings.Contains(err.Error(), "PREVIEW_ID") {
		t.Errorf("PREVIEW_ID dans le fichier : %v", err)
	}
}

func TestPodmanArgv(t *testing.T) {
	a := &App{Dir: "/s/app-main", Label: "app-main", Bin: "/bin/preview"}
	argv := strings.Join(a.podman("preview-share-app-main", "docker.io/library/node:22", "node s.js", 4567), " ")
	for _, want := range []string{"--cap-drop=all", "--cap-add=NET_ADMIN,SETPCAP", "--publish 127.0.0.1:4567:8080",
		"--env-file /s/app-main/env", "--entrypoint /.preview/preview", "/bin/preview:/.preview/preview:ro",
		"docker.io/library/node:22 sandbox -- /bin/sh -c node s.js"} {
		if !strings.Contains(argv, want) {
			t.Errorf("manque %q dans %s", want, argv)
		}
	}
	if strings.Contains(argv, " --env ") || strings.Contains(argv, "0.0.0.0") {
		t.Errorf("valeurs ou écoute publique dans la commande : %s", argv)
	}
	if strings.Contains(strings.Join(a.podman("x", "docker.io/library/node:22", "true", 0), " "), "--publish") {
		t.Error("build publié")
	}
}

// TestReal : un vrai dépôt, Podman et systemd. Seulement avec PREVIEW_SHARE_TEST=1.
func TestReal(t *testing.T) {
	if os.Getenv("PREVIEW_SHARE_TEST") != "1" {
		t.Skip("PREVIEW_SHARE_TEST=1 pour lancer une vraie version partagée")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "preview")
	build := exec.Command("go", "build", "-o", bin, "preview/cmd/preview")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v : %s", err, out)
	}
	repo := filepath.Join(tmp, "repo")
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v : %v %s", args, err, out)
		}
	}
	_ = os.MkdirAll(repo, 0o700)
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	yml := baseYml + `share:
  image: docker.io/library/busybox:1.37
  setup: echo "donnée de test" > $PREVIEW_DATA_DIR/db.txt
  build: mkdir -p www && cp index.html www/
  run: cp $PREVIEW_DATA_DIR/db.txt www/ && env > www/env.txt && (nc -w 3 10.77.0.1 80 </dev/null && echo ouvert || echo bloqué) > www/wg.txt && exec httpd -f -p $PORT -h www
  env_file: .env.share
`
	write("preview.yml", yml)
	write("index.html", "version commitée\n")
	write(".gitignore", ".env*\n")
	git("init", "-q", "-b", "main")
	git("-c", "user.name=t", "-c", "user.email=t@t", "add", ".")
	git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "v1")
	// Sans section share dans le commit, refus, même si le worktree en a une.
	noShare := &App{Units: runner.Runner{}, Bin: bin, Dir: filepath.Join(tmp, "shares", "sans"), Label: "sans"}
	write("preview.yml", baseYml)
	git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-am", "sans share")
	write("preview.yml", yml)
	if _, _, err := noShare.Prepare(ctx, repo); err == nil || !strings.Contains(err.Error(), "pas dans le dernier commit") {
		t.Fatalf("share non commité : %v", err)
	}
	_ = noShare.Remove(ctx, repo)
	git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-am", "avec share")
	write("index.html", "modification non commitée\n")
	write(".env", "SECRET=prod\n")
	write(".env.preview", "SECRET=dev\n")
	write(".env.share", "DEMO=oui\n")

	a := &App{Units: runner.Runner{}, Bin: bin, Dir: filepath.Join(tmp, "shares", "test-share"), Label: "test-share"}
	defer a.Remove(ctx, repo)
	v, c, err := a.Prepare(ctx, repo)
	if err != nil {
		log, _ := os.ReadFile(a.LogPath())
		t.Fatalf("%v\n%s", err, log)
	}
	if !v.Dirty {
		t.Error("modification non commitée non signalée")
	}
	port := 4790
	if err := a.Start(ctx, repo, c, port, time.Now().Add(10*time.Minute), "https://essai.trycloudflare.com"); err != nil {
		log, _ := os.ReadFile(a.LogPath())
		t.Fatalf("%v\n%s", err, log)
	}
	get := func(p string) string {
		r, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + p)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return string(b)
	}
	if s := get("/"); s != "version commitée\n" {
		t.Errorf("page : %q", s)
	}
	if s := get("/db.txt"); s != "donnée de test\n" {
		t.Errorf("données : %q", s)
	}
	if s := get("/wg.txt"); s != "bloqué\n" {
		t.Errorf("10.77.0.1 depuis le partage : %q", s)
	}
	env := get("/env.txt")
	if strings.Contains(env, "SECRET") || !strings.Contains(env, "DEMO=oui") || !strings.Contains(env, "NODE_ENV=production") || !strings.Contains(env, "PREVIEW_URL=https://essai.trycloudflare.com") {
		t.Errorf("variables :\n%s", env)
	}
	if out, _ := exec.Command("git", "-C", repo, "worktree", "list", "-v").Output(); !strings.Contains(string(out), "(detached HEAD)") || !strings.Contains(string(out), "locked") {
		t.Errorf("worktree détaché absent :\n%s", out)
	}
	if err := a.Remove(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if a.Alive(ctx) {
		t.Error("toujours lancée après Remove")
	}
	if out, _ := exec.Command("git", "-C", repo, "worktree", "list").Output(); strings.Count(string(out), "\n") != 1 {
		t.Errorf("worktree laissé :\n%s", out)
	}
	if _, err := os.Stat(a.Dir); !os.IsNotExist(err) {
		t.Error("dossier du partage laissé")
	}
	if out, _ := exec.Command("podman", "ps", "-a", "--format", "{{.Names}}").Output(); strings.Contains(string(out), "preview-share") {
		t.Errorf("conteneur laissé :\n%s", out)
	}
}
