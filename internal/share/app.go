// Package share prépare et lance la version figée d'une preview ouverte au
// public : un worktree détaché au dernier commit, compilé et lancé dans un
// conteneur Podman au réseau verrouillé (voir internal/sandbox), avec un
// dossier de données vide et des variables propres au partage.
package share

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"preview/internal/config"
	"preview/internal/pathutil"
	"preview/internal/runner"
)

const (
	appPort  = 8080 // port de l'application dans le conteneur
	appDir   = "/app"
	dataDir  = "/data"
	homeDir  = "/share-home"
	binMount = "/.preview/preview"
)

// Units : ce que le partage demande à systemd (runner.Runner en production).
type Units interface {
	Start(ctx context.Context, s runner.Spec) error
	RunWait(ctx context.Context, s runner.Spec) error
	Stop(ctx context.Context, unit string)
	State(ctx context.Context, unit string) (runner.State, error)
}

// App : la version figée d'une preview. Dir lui appartient en entier.
type App struct {
	Units Units
	Bin   string // binaire preview (statique), monté dans le conteneur pour verrouiller le réseau
	Dir   string // <état>/shares/<label>
	Label string
	Slice string

	// Les champs suivants servent aux previews d'étudiants (internal/student) ;
	// vides, l'App est celle d'un partage public.
	Kind   string                                   // "student" : noms d'unités et variables propres
	Commit string                                   // commit à figer au lieu de HEAD
	Load   func(dir string) (*config.Config, error) // lecture de preview.yml dans la version figée
	URL    string                                   // adresse de la preview, pour PREVIEW_URL
}

func (a *App) kind() string {
	if a.Kind == "" {
		return "share"
	}
	return a.Kind
}
func (a *App) student() bool     { return a.Kind == "student" }
func (a *App) RunUnit() string   { return "preview_" + a.kind() + "-" + a.Label + ".service" }
func (a *App) BuildUnit() string { return "preview_" + a.kind() + "build-" + a.Label + ".service" }
func (a *App) runName() string   { return "preview-" + a.kind() + "-" + a.Label }
func (a *App) buildName() string { return "preview-" + a.kind() + "build-" + a.Label }
func (a *App) LogPath() string   { return filepath.Join(a.Dir, "app.log") }
func (a *App) src() string       { return filepath.Join(a.Dir, "src") }
func (a *App) data() string      { return filepath.Join(a.Dir, "data") }
func (a *App) home() string      { return filepath.Join(a.Dir, "home") }
func (a *App) envFile() string   { return filepath.Join(a.Dir, "env") }

// Logf ajoute une ligne au journal du partage.
func (a *App) Logf(format string, args ...any) {
	f, err := os.OpenFile(a.LogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[preview] "+format+"\n", args...)
}

// Version : ce qui est partagé.
type Version struct {
	Commit string // complet
	Short  string
	Dirty  bool // le worktree avait des modifications, qui ne sont pas partagées
}

// Prepare crée le worktree figé au dernier commit de repo, un dossier de
// données vide, puis lance setup et build. La configuration est celle du
// commit figé, pas celle du worktree en cours. Tout ce qui existait dans Dir
// est remplacé.
func (a *App) Prepare(ctx context.Context, repo string) (*Version, *config.Config, error) {
	a.Stop(ctx)
	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return nil, nil, err
	}
	_ = os.Remove(a.LogPath())
	what := "partage"
	if a.student() {
		what = "build"
	}
	a.Logf("=== %s %s, %s ===", what, a.Label, time.Now().Format("2006-01-02 15:04:05"))

	var v *Version
	var err error
	if a.Commit != "" {
		v, err = commitOf(repo, a.Commit)
	} else {
		v, err = head(repo)
	}
	if err != nil {
		return nil, nil, err
	}
	if v.Dirty {
		a.Logf("attention : les modifications non commitées ne sont pas partagées")
	}
	if err := a.removeWorktree(repo); err != nil {
		return nil, nil, err
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", repo, "worktree", "add", "--detach", "--lock", "--reason", "preview : version figée", "--quiet", a.src(), v.Commit).CombinedOutput(); err != nil {
		return nil, nil, fmt.Errorf("worktree du partage : %v : %s", err, strings.TrimSpace(string(out)))
	}
	a.Logf("version figée : commit %s, dans %s", v.Short, a.src())
	cfg, err := a.Config()
	if err != nil {
		return v, nil, err
	}
	for _, d := range []string{a.data(), a.home()} {
		if err := os.RemoveAll(d); err != nil {
			return v, nil, err
		}
		if err := os.Mkdir(d, 0o700); err != nil {
			return v, nil, err
		}
	}
	if err := a.writeEnv(repo, cfg, ""); err != nil {
		return v, nil, err
	}

	sh := cfg.Share
	var steps []string
	for _, s := range []string{sh.Setup, sh.Build} {
		if s = strings.TrimSpace(s); s != "" {
			steps = append(steps, "("+s+")")
		}
	}
	cmd := "true"
	if len(steps) > 0 {
		cmd = strings.Join(steps, " && ")
		a.Logf("setup et build : %s (image %s)", cmd, sh.Image)
	}
	err = a.Units.RunWait(ctx, runner.Spec{
		Unit: a.BuildUnit(), Desc: "preview " + a.Label + " : build (" + a.kind() + ")", Dir: a.Dir,
		Argv:   a.podman(a.buildName(), sh.Image, cmd, 0),
		Memory: sh.Memory, CPU: sh.CPU, Slice: a.Slice, LogPath: a.LogPath(), Timeout: sh.Timeout.Duration,
	})
	if err != nil {
		return v, nil, fmt.Errorf("setup ou build : %v (détails dans le journal)", err)
	}
	return v, cfg, nil
}

// Config lit preview.yml dans la version figée.
func (a *App) Config() (*config.Config, error) {
	if a.Load != nil {
		return a.Load(a.src())
	}
	cfg, err := config.Load(a.src())
	if err != nil {
		return nil, fmt.Errorf("version figée : %w", err)
	}
	if cfg.Share == nil {
		return nil, errors.New("la section share de preview.yml n'est pas dans le dernier commit : commite-la puis relance `preview share`")
	}
	return cfg, nil
}

// Ready dit si la version figée existe encore (après un redémarrage du VPS).
func (a *App) Ready() bool {
	st, err := os.Stat(filepath.Join(a.src(), config.FileName))
	return err == nil && st.Mode().IsRegular()
}

// Start lance la version figée, publiée sur 127.0.0.1:port seulement, et
// attend qu'elle réponde sur share.health. until : systemd l'arrête à cette
// heure, même sans le daemon.
func (a *App) Start(ctx context.Context, repo string, cfg *config.Config, port int, until time.Time, public string) error {
	sh := cfg.Share
	left := time.Until(until)
	if left <= 0 {
		return errors.New("délai dépassé")
	}
	a.stopRun(ctx)
	// Les variables sont réécrites : PREVIEW_URL change à chaque tunnel.
	if err := a.writeEnv(repo, cfg, public); err != nil {
		return err
	}
	a.Logf("lancement : %s, sur 127.0.0.1:%d", sh.Run, port)
	err := a.Units.Start(ctx, runner.Spec{
		Unit: a.RunUnit(), Desc: "preview " + a.Label + " : application (" + a.kind() + ")", Dir: a.Dir,
		Argv:   a.podman(a.runName(), sh.Image, sh.Run, port),
		Memory: sh.Memory, CPU: sh.CPU, Slice: a.Slice, LogPath: a.LogPath(), Timeout: left,
	})
	if err != nil {
		return err
	}
	if err := a.waitHealthy(ctx, port, sh.Health, cfg.HealthTimeout.Duration); err != nil {
		a.Units.Stop(context.Background(), a.RunUnit())
		return err
	}
	a.Logf("prête : répond sur %s", sh.Health)
	return nil
}

// Alive dit si la version partagée tourne.
func (a *App) Alive(ctx context.Context) bool {
	st, err := a.Units.State(ctx, a.RunUnit())
	return err == nil && st.Running()
}

// Stop arrête la version partagée, sans rien effacer.
func (a *App) Stop(ctx context.Context) {
	a.stopRun(ctx)
	a.Units.Stop(ctx, a.BuildUnit())
	forgetContainer(a.buildName())
}

func (a *App) stopRun(ctx context.Context) {
	a.Units.Stop(ctx, a.RunUnit())
	forgetContainer(a.runName())
}

// forgetContainer : les processus meurent avec l'unité, mais Podman garde une
// fiche « en cours ». Le premier rm la marque arrêtée, le second la retire.
func forgetContainer(name string) {
	for i := 0; i < 2; i++ {
		cmd := exec.Command("podman", "rm", "--force", "--ignore", "--time", "0", name)
		cmd.Dir = os.TempDir()
		if cmd.Run() == nil {
			return
		}
	}
}

// Remove arrête tout et efface le worktree figé, les données et le journal.
func (a *App) Remove(ctx context.Context, repo string) error {
	a.Stop(ctx)
	err := a.removeWorktree(repo)
	if e := os.RemoveAll(a.Dir); e != nil && err == nil {
		err = e
	}
	return err
}

func (a *App) removeWorktree(repo string) error {
	if _, err := os.Stat(a.src()); err == nil && repo != "" {
		_ = exec.Command("git", "-C", repo, "worktree", "remove", "--force", "--force", a.src()).Run()
	}
	if err := os.RemoveAll(a.src()); err != nil {
		return err
	}
	if repo != "" {
		_ = exec.Command("git", "-C", repo, "worktree", "prune").Run()
	}
	return nil
}

// podman construit la commande du conteneur. port 0 : rien n'est publié
// (setup et build).
func (a *App) podman(name, image, command string, port int) []string {
	argv := []string{"podman", "run", "--rm", "--replace", "--name", name,
		// Le conteneur reste dans le cgroup de l'unité : MemoryMax s'applique
		// et l'arrêt de l'unité tue le conteneur.
		"--cgroups=split", "--pull=missing", "--init",
		// NET_ADMIN pour verrouiller les routes, SETPCAP pour abandonner
		// ensuite toutes les capacités : la commande n'en a aucune.
		"--cap-drop=all", "--cap-add=NET_ADMIN,SETPCAP", "--security-opt=no-new-privileges",
		"--volume", a.src() + ":" + appDir, "--workdir", appDir,
		"--volume", a.data() + ":" + dataDir,
		"--volume", a.home() + ":" + homeDir,
		"--volume", a.Bin + ":" + binMount + ":ro", "--entrypoint", binMount,
		"--env-file", a.envFile(),
	}
	if port != 0 {
		argv = append(argv, "--publish", "127.0.0.1:"+strconv.Itoa(port)+":"+strconv.Itoa(appPort))
	}
	return append(argv, image, "sandbox", "--", "/bin/sh", "-c", command)
}

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// reserved : fournies par preview, jamais lues dans un fichier du projet.
func reserved(k string) bool {
	return k == "PORT" || k == "PATH" || k == "HOME" || k == "NODE_ENV" || strings.HasPrefix(k, "PREVIEW_")
}

// writeEnv écrit les variables du partage : share.env_file (jamais le .env
// habituel, même par lien symbolique), share.env, puis celles de preview.
// Les valeurs ne passent pas par la ligne de commande.
func (a *App) writeEnv(repo string, cfg *config.Config, public string) error {
	sh := cfg.Share
	vars := map[string]string{}
	var order []string
	set := func(k, v string) {
		if _, ok := vars[k]; !ok {
			order = append(order, k)
		}
		vars[k] = v
	}
	if sh.EnvFile != "" {
		f, err := pathutil.Within(repo, sh.EnvFile)
		if err != nil {
			return fmt.Errorf("share.env_file : %w", err)
		}
		if err := notUsualEnv(repo, cfg, f); err != nil {
			return err
		}
		kv, err := readEnvFile(f)
		if err != nil {
			return fmt.Errorf("share.env_file : %w", err)
		}
		for _, p := range kv {
			if reserved(p[0]) {
				return fmt.Errorf("share.env_file : %s est fourni par preview", p[0])
			}
			set(p[0], p[1])
		}
	}
	keys := make([]string, 0, len(sh.Env))
	for k := range sh.Env {
		keys = append(keys, k)
	}
	sortStrings(keys)
	expand := func(s string) string {
		return os.Expand(s, func(k string) string {
			switch k {
			case "PREVIEW_DATA_DIR":
				return dataDir
			case "PORT":
				return strconv.Itoa(appPort)
			}
			return "$" + k
		})
	}
	for _, k := range keys {
		set(k, expand(sh.Env[k]))
	}
	set("PORT", strconv.Itoa(appPort))
	set("HOME", homeDir)
	set("PREVIEW_DATA_DIR", dataDir)
	if a.student() {
		// Pas de NODE_ENV imposé : npm install sauterait les devDependencies.
		set("PREVIEW_ID", a.Label)
		public = a.URL
	} else {
		set("NODE_ENV", "production")
		set("PREVIEW_ID", a.Label+"-share")
		set("PREVIEW_SHARE", "1")
	}
	if public != "" {
		set("PREVIEW_URL", public)
		host := strings.TrimPrefix(strings.TrimPrefix(public, "https://"), "http://")
		set("PREVIEW_HOST", strings.TrimSuffix(host, "/"))
	}
	var b strings.Builder
	for _, k := range order {
		if strings.ContainsAny(vars[k], "\n\r\x00") {
			return fmt.Errorf("variable %s : une valeur sur une seule ligne", k)
		}
		fmt.Fprintf(&b, "%s=%s\n", k, vars[k])
	}
	return os.WriteFile(a.envFile(), []byte(b.String()), 0o600)
}

// notUsualEnv refuse un share.env_file qui serait, une fois les liens
// suivis, le .env de dev ou le env_file de la preview.
func notUsualEnv(repo string, cfg *config.Config, real string) error {
	var usual []string
	for _, n := range []string{".env", ".env.local", ".env.development", ".env.development.local", ".env.dev", cfg.EnvFile} {
		if n == "" {
			continue
		}
		if f, err := pathutil.Within(repo, n); err == nil {
			usual = append(usual, f)
		}
	}
	for _, u := range usual {
		if u == real {
			return fmt.Errorf("share.env_file %q mène au .env habituel (%s) : crée un fichier propre au partage", cfg.Share.EnvFile, filepath.Base(u))
		}
	}
	return nil
}

// readEnvFile lit des lignes KEY=VALUE (export facultatif, guillemets
// simples ou doubles autour de la valeur, # pour un commentaire).
func readEnvFile(f string) ([][2]string, error) {
	fh, err := os.Open(f)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	var out [][2]string
	sc := bufio.NewScanner(fh)
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || !envKeyRe.MatchString(k) {
			return nil, fmt.Errorf("ligne %d illisible (attendu NOM=valeur)", n)
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		out = append(out, [2]string{k, v})
	}
	return out, sc.Err()
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func head(repo string) (*Version, error) {
	out, err := exec.Command("git", "-C", repo, "rev-parse", "--verify", "HEAD^{commit}").Output()
	if err != nil {
		return nil, fmt.Errorf("%s : aucun commit à partager", repo)
	}
	v := &Version{Commit: strings.TrimSpace(string(out))}
	v.Short = v.Commit[:min(12, len(v.Commit))]
	if st, err := exec.Command("git", "-C", repo, "status", "--porcelain", "--untracked-files=no").Output(); err == nil {
		v.Dirty = len(strings.TrimSpace(string(st))) > 0
	}
	return v, nil
}

// commitOf vérifie que commit existe dans repo (un dépôt nu d'étudiant).
func commitOf(repo, commit string) (*Version, error) {
	out, err := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--end-of-options", commit+"^{commit}").Output()
	if err != nil {
		return nil, fmt.Errorf("commit %s introuvable", commit)
	}
	v := &Version{Commit: strings.TrimSpace(string(out))}
	v.Short = v.Commit[:min(12, len(v.Commit))]
	return v, nil
}

func (a *App) waitHealthy(ctx context.Context, port int, health string, timeout time.Duration) error {
	url := fmt.Sprintf("http://127.0.0.1:%d%s", port, health)
	client := &http.Client{Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	deadline := time.Now().Add(timeout)
	last := "aucune réponse"
	for {
		if st, err := a.Units.State(ctx, a.RunUnit()); err == nil && !st.Running() {
			return fmt.Errorf("application : %s avant de répondre sur %s", st.Describe(), health)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode < 400 {
				return nil
			}
			last = "HTTP " + strconv.Itoa(resp.StatusCode)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("application : pas de réponse correcte sur %s après %s (dernier essai : %s)", health, timeout, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
