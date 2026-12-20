// Package daemon est la source de vérité : il garde l'état dans SQLite, lance
// les previews par systemd et répond à la CLI sur un socket Unix.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"preview/internal/access"
	"preview/internal/api"
	"preview/internal/config"
	"preview/internal/daemonconf"
	"preview/internal/names"
	"preview/internal/pathutil"
	"preview/internal/publish"
	"preview/internal/runner"
	"preview/internal/shell"
	"preview/internal/store"
)

const (
	portMin = 4100
	portMax = 4999

	runPrefix   = "preview-"       // preview-<label>.service
	setupPrefix = "preview_setup-" // le _ n'existe pas dans un label : pas de collision
)

type Daemon struct {
	store  *store.Store
	run    runner.Runner
	pub    publish.Publisher
	logDir string

	buildsDir string // fichiers produits par les builds artifact
	cacheDir  string // caches de compilation partagés par projet

	allocMu sync.Mutex // attribution des labels et des ports
	locksMu sync.Mutex
	locks   map[string]*sync.Mutex // une opération à la fois par worktree

	activity sync.Map // label -> time.Time, écrit en base toutes les 30 s

	uiPort int // interface web sur 127.0.0.1, publiée sous le label uiLabel

	cpu cpuMeter

	conf      *daemonconf.Config
	checksDir string     // captures de preview check
	cleanMu   sync.Mutex // un nettoyage à la fois

	sh *shares // partages publics, nil si indisponible

	acc *accessCache // accès WireGuard (service preview-access), nil hors mode wireguard
	stu *students    // previews d'étudiants (git push), nil hors mode wireguard

	term *shell.Tmux // shell de l'interface (tmux), nil si indisponible
}

const uiLabel = "dev"

// reserved : labels gardés pour le daemon lui-même (interface web).
var reserved = map[string]bool{"dev": true, "www": true, studentLabel: true, "git": true}

func Run() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	stateDir := api.StateDir()
	logDir := filepath.Join(stateDir, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(stateDir, "preview.db"))
	if err != nil {
		return fmt.Errorf("base SQLite : %w", err)
	}
	defer st.Close()

	dc, err := daemonconf.Load()
	if err != nil {
		return err
	}
	d := &Daemon{store: st, logDir: logDir, locks: map[string]*sync.Mutex{},
		buildsDir: filepath.Join(stateDir, "builds"), cacheDir: cacheDir(),
		checksDir: filepath.Join(stateDir, "checks"), conf: dc}
	switch dc.Mode {
	case daemonconf.ModeLocal:
		d.pub = publish.Local{}
	case daemonconf.ModeWireGuard:
		_, allow, _ := net.ParseCIDR(dc.AllowNet)
		px := &publish.Proxy{ListenIP: dc.ListenIP, HTTPPort: dc.HTTPPort, BaseDomain: dc.BaseDomain,
			ByPort: dc.Addressing == daemonconf.AddrPort, Allow: allow, OnRequest: d.touch}
		d.acc = newAccessCache(access.SocketPath)
		px.Gate = d.gate
		px.Start(ctx)
		d.pub = px
	}
	if err := d.initShares(stateDir); err != nil {
		log.Printf("partage indisponible : %v", err)
	}
	if err := d.setupSlice(ctx, dc); err != nil {
		return fmt.Errorf("limites communes (%s) : %w", previewSlice, err)
	}
	if d.acc != nil {
		if err := d.initStudents(ctx, stateDir); err != nil {
			log.Printf("previews d'étudiants indisponibles : %v", err)
			d.stu = nil
		} else {
			log.Printf("previews d'étudiants : %d par accès, %s et %g cœur chacune ; ensemble %g cœurs, %s",
				dc.StudentApps, dc.StudentMemory, dc.StudentCPU, dc.StudentCPUTotal, dc.StudentMemoryTotal)
		}
	}
	log.Printf("limites communes des previews : %g cœurs, %s de mémoire, %d process", dc.CPUTotal, dc.MemoryTotal, dc.TasksTotal)
	d.initShell(ctx)
	go d.flushActivity(ctx)
	go d.janitor(ctx)
	go d.cleanLoop(ctx)
	log.Printf("nettoyage quotidien : %s (builds %d j, images %d j, worktrees %d j)", dc.Cleanup, dc.CleanupBuildsDays, dc.CleanupImagesDays, dc.CleanupWorktreesDays)
	d.uiPort = dc.UIPort
	if err := d.startUI(ctx); err != nil {
		return fmt.Errorf("interface web : %w", err)
	}
	if err := os.MkdirAll(d.buildsDir, 0o700); err != nil {
		return err
	}

	sock := api.SocketPath()
	_ = os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		return err
	}
	log.Printf("preview daemon : socket %s, état %s, mode %s", sock, stateDir, d.pub.Mode())

	d.restore(ctx)
	d.restoreShares(ctx)

	srv := &http.Server{Handler: d.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	log.Print("preview daemon arrêté ; les previews continuent de tourner")
	return nil
}

func (d *Daemon) touch(label string) { d.activity.Store(label, time.Now()) }

func (d *Daemon) flushActivity(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		d.activity.Range(func(k, v any) bool {
			d.activity.Delete(k)
			_ = d.store.TouchLabel(k.(string), v.(time.Time))
			_ = d.store.TouchStudentApp(k.(string), v.(time.Time))
			return true
		})
	}
}

func cacheDir() string {
	if c := os.Getenv("XDG_CACHE_HOME"); c != "" {
		return filepath.Join(c, "preview")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "preview")
}

func (d *Daemon) lock(path string) func() {
	d.locksMu.Lock()
	m, ok := d.locks[path]
	if !ok {
		m = &sync.Mutex{}
		d.locks[path] = m
	}
	d.locksMu.Unlock()
	m.Lock()
	return m.Unlock
}

func runUnit(p *store.Preview) string   { return runPrefix + p.Label + ".service" }
func setupUnit(p *store.Preview) string { return setupPrefix + p.Label + ".service" }

func (d *Daemon) logPath(p *store.Preview) string { return filepath.Join(d.logDir, p.Label+".log") }

func route(p *store.Preview) publish.Route { return publish.Route{Label: p.Label, Port: p.Port} }

// branchOf renvoie la branche git du worktree, le commit court si HEAD est
// détaché, ou le nom du dossier hors de git.
func branchOf(dir string) string {
	if out, err := exec.Command("git", "-C", dir, "symbolic-ref", "--short", "-q", "HEAD").Output(); err == nil {
		if b := strings.TrimSpace(string(out)); b != "" {
			return b
		}
	}
	if out, err := exec.Command("git", "-C", dir, "rev-parse", "--short", "HEAD").Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return filepath.Base(dir)
}

// ensure trouve ou crée la ligne du worktree. Le label et le port, une fois
// attribués, ne changent plus : l'adresse reste stable.
func (d *Daemon) ensure(path string, cfg *config.Config, pathEnv string) (*store.Preview, bool, error) {
	branch := branchOf(path)
	p, err := d.store.Get(path)
	created := false
	if errors.Is(err, store.ErrNotFound) {
		d.allocMu.Lock()
		defer d.allocMu.Unlock()
		label, err := d.freeLabel(names.Host(cfg.Name, branch), path)
		if err != nil {
			return nil, false, err
		}
		p = &store.Preview{Path: path, Label: label, Desired: "stopped", State: "stopped"}
		created = true
	} else if err != nil {
		return nil, false, err
	}
	p.Project, p.Branch, p.Type = cfg.Name, branch, cfg.Type
	if pathEnv != "" {
		p.PathEnv = pathEnv
	}
	if p.Type == config.TypeWeb && p.Port == 0 {
		if !created {
			d.allocMu.Lock()
			defer d.allocMu.Unlock()
		}
		if p.Port, err = d.freePort(); err != nil {
			return nil, false, err
		}
	}
	return p, created, d.store.Save(p)
}

func (d *Daemon) freeLabel(base, path string) (string, error) {
	for _, n := range []int{0, 4, 6, 8} {
		cand := base
		if n > 0 {
			cand = names.WithSuffix(base, path, n)
		}
		taken, err := d.store.LabelTaken(cand, path)
		if err != nil {
			return "", err
		}
		if !taken && !reserved[cand] {
			return cand, nil
		}
	}
	return "", fmt.Errorf("impossible de trouver un nom libre pour %s", base)
}

func (d *Daemon) freePort() (int, error) {
	used, err := d.store.PortsUsed()
	if err != nil {
		return 0, err
	}
	for port := portMin; port <= portMax; port++ {
		if used[port] {
			continue
		}
		l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			continue
		}
		l.Close()
		return port, nil
	}
	return 0, fmt.Errorf("plus de port libre entre %d et %d", portMin, portMax)
}

func (d *Daemon) env(p *store.Preview) map[string]string {
	url, host := d.pub.URL(route(p))
	m := map[string]string{"PREVIEW_URL": url, "PREVIEW_HOST": host, "PREVIEW_ID": p.Label}
	if p.Port != 0 {
		m["PORT"] = strconv.Itoa(p.Port)
	}
	if p.PathEnv != "" {
		m["PATH"] = p.PathEnv
	}
	return m
}

func (d *Daemon) spec(p *store.Preview, cfg *config.Config, unit, what, command string) (runner.Spec, error) {
	s := runner.Spec{
		Unit: unit, Desc: fmt.Sprintf("preview %s : %s", p.Label, what),
		Dir: p.Path, Command: command, Env: d.env(p), Memory: cfg.Memory, LogPath: d.logPath(p),
		CPU: cfg.CPU, Slice: previewSlice,
	}
	if cfg.EnvFile != "" {
		f, err := pathutil.Within(p.Path, cfg.EnvFile)
		if err != nil {
			return s, fmt.Errorf("env_file : %w", err)
		}
		s.EnvFile = f
	}
	return s, nil
}

// newLog garde le journal précédent en .1 et commence un journal vide.
func (d *Daemon) newLog(p *store.Preview, title string) {
	lp := d.logPath(p)
	_ = os.Rename(lp, lp+".1")
	f, err := os.OpenFile(lp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err == nil {
		f.Close()
	}
	d.logLine(p, "=== %s %s, %s ===", title, p.Label, time.Now().Format("2006-01-02 15:04:05"))
}

func (d *Daemon) logLine(p *store.Preview, format string, args ...any) {
	f, err := os.OpenFile(d.logPath(p), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "[preview] "+format+"\n", args...)
}

func (d *Daemon) fail(p *store.Preview, err error) error {
	p.State, p.Desired, p.LastError = "failed", "stopped", err.Error()
	d.logLine(p, "échec : %s", err)
	_ = d.store.Save(p)
	return err
}

// start (re)lance une preview web : setup éventuel, run, puis attente de la
// réponse HTTP sur health. En cas d'échec, l'unité est arrêtée.
func (d *Daemon) start(ctx context.Context, p *store.Preview, cfg *config.Config, setup bool, title string) error {
	d.run.Stop(ctx, runUnit(p))
	d.run.Stop(ctx, setupUnit(p))
	d.newLog(p, title)
	p.Desired, p.State, p.LastError, p.LastActivity = "running", "starting", "", time.Now()
	if err := d.store.Save(p); err != nil {
		return err
	}

	if setup && strings.TrimSpace(cfg.Setup) != "" {
		p.State = "setup"
		_ = d.store.Save(p)
		d.logLine(p, "setup : %s", cfg.Setup)
		s, err := d.spec(p, cfg, setupUnit(p), "setup", cfg.Setup)
		if err != nil {
			return d.fail(p, err)
		}
		s.Timeout = cfg.Timeout.Duration
		if err := d.run.RunWait(ctx, s); err != nil {
			return d.fail(p, fmt.Errorf("setup a échoué (%v)", err))
		}
		p.State = "starting"
		_ = d.store.Save(p)
	}

	d.logLine(p, "run : %s", cfg.Run)
	s, err := d.spec(p, cfg, runUnit(p), "run", cfg.Run)
	if err != nil {
		return d.fail(p, err)
	}
	if err := d.run.Start(ctx, s); err != nil {
		return d.fail(p, err)
	}
	if err := d.pub.Publish(ctx, route(p)); err != nil {
		d.run.Stop(context.Background(), runUnit(p))
		return d.fail(p, fmt.Errorf("publication : %w", err))
	}
	if err := d.waitHealthy(ctx, p, cfg); err != nil {
		d.run.Stop(context.Background(), runUnit(p))
		return d.fail(p, err)
	}
	p.State = "running"
	d.logLine(p, "prêt : répond sur %s", cfg.Health)
	return d.store.Save(p)
}

func (d *Daemon) waitHealthy(ctx context.Context, p *store.Preview, cfg *config.Config) error {
	url := fmt.Sprintf("http://127.0.0.1:%d%s", p.Port, cfg.Health)
	client := &http.Client{
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	deadline := time.Now().Add(cfg.HealthTimeout.Duration)
	last := "aucune réponse"
	for {
		if st, err := d.run.State(ctx, runUnit(p)); err == nil && !st.Running() {
			return fmt.Errorf("%s avant de répondre sur %s", st.Describe(), cfg.Health)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 400 {
				return nil
			}
			last = "HTTP " + strconv.Itoa(resp.StatusCode)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("pas de réponse correcte sur %s après %s (dernier essai : %s)", cfg.Health, cfg.HealthTimeout.Duration, last)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("annulé : %w", ctx.Err())
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// remove arrête tout ce qui concerne la preview et libère son port et sa route.
func (d *Daemon) remove(ctx context.Context, p *store.Preview) error {
	d.unshareLabel(ctx, p.Label)
	d.run.Stop(ctx, runUnit(p))
	d.run.Stop(ctx, setupUnit(p))
	d.run.Stop(ctx, buildUnit(p))
	if p.Type == config.TypeArtifact {
		d.removeContainer(p)
	}
	if err := d.pub.Unpublish(ctx, p.Label); err != nil {
		log.Printf("unpublish %s : %v", p.Label, err)
	}
	_ = os.Remove(d.logPath(p))
	_ = os.Remove(d.logPath(p) + ".1")
	_ = os.RemoveAll(filepath.Join(d.buildsDir, p.Label))
	d.run.Stop(ctx, checkUnit(p))
	_ = os.RemoveAll(filepath.Join(d.checksDir, p.Label))
	if err := d.store.DeleteBuilds(p.Path); err != nil {
		return err
	}
	return d.store.Delete(p.Path)
}

// restore remet les routes en place et relance les previews qui devaient
// tourner, par exemple après un redémarrage du VPS.
func (d *Daemon) restore(ctx context.Context) {
	list, err := d.store.List()
	if err != nil {
		log.Printf("restore : %v", err)
		return
	}
	var routes []publish.Route
	for _, p := range list {
		if p.Type == config.TypeWeb && p.Port != 0 {
			routes = append(routes, route(p))
		}
	}
	routes = append(routes, publish.Route{Label: uiLabel, Port: d.uiPort})
	routes = append(routes, d.studentRestore(ctx)...)
	if err := d.pub.Sync(ctx, routes); err != nil {
		log.Printf("sync des routes : %v", err)
	}
	for _, p := range list {
		if p.Type == config.TypeArtifact && p.State == "building" {
			// Le daemon a été coupé pendant un build : il ne peut plus en récupérer le résultat.
			d.run.Stop(ctx, buildUnit(p))
			d.removeContainer(p)
			_ = d.fail(p, errors.New("build interrompu par un redémarrage du daemon : relance `preview reload`"))
			continue
		}
		if p.Type != config.TypeWeb || p.Desired != "running" {
			continue
		}
		st, err := d.run.State(ctx, runUnit(p))
		if err == nil && st.Running() {
			if p.State != "running" {
				p.State = "running"
				_ = d.store.Save(p)
			}
			continue
		}
		go func(p *store.Preview) {
			unlock := d.lock(p.Path)
			defer unlock()
			cfg, err := config.Load(p.Path)
			if err != nil {
				_ = d.fail(p, err)
				return
			}
			log.Printf("relance de %s", p.Label)
			if err := d.start(ctx, p, cfg, false, "relance automatique de"); err != nil {
				log.Printf("relance de %s : %v", p.Label, err)
			}
		}(p)
	}
}

// view construit l'état visible d'une preview, unité systemd comprise.
func (d *Daemon) view(ctx context.Context, p *store.Preview) *api.Preview {
	v := &api.Preview{
		ID: p.Label, Project: p.Project, Branch: p.Branch, Type: p.Type, Path: p.Path, Port: p.Port,
		State: p.State, Desired: p.Desired, Unit: runUnit(p), LastActivity: p.LastActivity, LastError: p.LastError,
	}
	if p.Port != 0 {
		v.URL, v.Host = d.pub.URL(route(p))
	}
	if p.Type == config.TypeArtifact {
		v.Unit = buildUnit(p)
		v.Builds = d.buildViews(p)
		return v
	}
	v.LastCheck = d.lastCheck(p)
	r := shareReady(p.Path)
	v.ShareReady, v.ShareHint, v.ShareExample = r.State, r.Hint, r.Example
	st, err := d.run.State(ctx, runUnit(p))
	if err != nil {
		return v
	}
	if st.Running() {
		if st.Memory >= 0 {
			v.MemoryBytes = st.Memory
		}
		if st.MemoryMax > 0 {
			v.MemoryMax = st.MemoryMax
		}
		v.CPULimit = st.CPUQuota
		if st.CPUNSec >= 0 {
			if pct := d.cpu.percent(runUnit(p), st.CPUNSec, time.Now()); pct >= 0 {
				v.CPUPercent = pct
			}
		}
	} else if p.State == "running" {
		// La preview a démarré correctement puis s'est arrêtée seule.
		v.State = "failed"
		v.LastError = st.Describe()
	}
	return v
}

// ---- HTTP ----

func (d *Daemon) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /up", d.handle(d.up))
	mux.HandleFunc("POST /reload", d.handle(d.reload))
	mux.HandleFunc("POST /down", d.handle(d.down))
	mux.HandleFunc("POST /status", d.handle(d.status))
	mux.HandleFunc("POST /ls", d.handle(d.ls))
	mux.HandleFunc("POST /gc", d.handle(d.gc))
	mux.HandleFunc("POST /clean", d.handle(d.clean))
	mux.HandleFunc("POST /check", d.handle(d.check))
	mux.HandleFunc("POST /share", d.handle(d.share))
	mux.HandleFunc("POST /unshare", d.handle(d.unshare))
	mux.HandleFunc("POST /shares", d.handle(d.shareStatus))
	mux.HandleFunc("GET /logs", d.logs)
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func cleanPath(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("chemin absolu attendu : %q", p)
	}
	return filepath.Clean(p), nil
}

func (d *Daemon) handle(fn func(context.Context, api.Request) api.Response) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.Request
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, api.Response{Error: "requête invalide : " + err.Error()})
			return
		}
		if req.Path != "" {
			p, err := cleanPath(req.Path)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, api.Response{Error: err.Error()})
				return
			}
			req.Path = p
		}
		writeJSON(w, http.StatusOK, fn(r.Context(), req))
	}
}

func errResp(err error) api.Response { return api.Response{Error: err.Error()} }

func (d *Daemon) tail(p *store.Preview, n int) []string {
	lines, _ := tailFile(d.logPath(p), n)
	return lines
}

func (d *Daemon) up(ctx context.Context, req api.Request) api.Response {
	return d.launch(ctx, req, false)
}

func (d *Daemon) reload(ctx context.Context, req api.Request) api.Response {
	return d.launch(ctx, req, true)
}

func (d *Daemon) launch(ctx context.Context, req api.Request, reload bool) api.Response {
	if req.Path == "" {
		return errResp(errors.New("chemin manquant"))
	}
	unlock := d.lock(req.Path)
	defer unlock()
	cfg, err := config.Load(req.Path)
	if err != nil {
		return errResp(err)
	}
	p, created, err := d.ensure(req.Path, cfg, req.PathEnv)
	if err != nil {
		return errResp(err)
	}
	title := "up"
	if reload {
		title = "reload"
	}
	if cfg.Type == config.TypeArtifact {
		_, err := d.build(ctx, p, cfg, title)
		resp := api.Response{OK: err == nil, Preview: d.view(context.Background(), p)}
		if err != nil {
			resp.Error = err.Error()
			resp.LogTail = d.tail(p, 60)
		}
		return resp
	}
	if !reload {
		if st, err := d.run.State(ctx, runUnit(p)); err == nil && st.Running() && p.State == "running" {
			p.LastActivity = time.Now()
			_ = d.store.Save(p)
			return api.Response{OK: true, Preview: d.view(ctx, p)}
		}
	}
	setup := !reload || req.Setup || created
	err = d.start(ctx, p, cfg, setup, title)
	resp := api.Response{OK: err == nil, Preview: d.view(context.Background(), p)}
	if err != nil {
		resp.Error = err.Error()
		resp.LogTail = d.tail(p, 60)
	}
	return resp
}

func (d *Daemon) known(path string) (*store.Preview, error) {
	p, err := d.store.Get(path)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("aucune preview pour %s : lance `preview up`", path)
	}
	return p, err
}

func (d *Daemon) down(ctx context.Context, req api.Request) api.Response {
	unlock := d.lock(req.Path)
	defer unlock()
	p, err := d.known(req.Path)
	if err != nil {
		return errResp(err)
	}
	if err := d.remove(ctx, p); err != nil {
		return errResp(err)
	}
	return api.Response{OK: true, Removed: []string{p.Label}}
}

func (d *Daemon) status(ctx context.Context, req api.Request) api.Response {
	p, err := d.known(req.Path)
	if err != nil {
		return errResp(err)
	}
	resp := api.Response{OK: true, Preview: d.view(ctx, p)}
	if resp.Preview.State == "failed" {
		resp.LogTail = d.tail(p, 40)
	}
	return resp
}

func (d *Daemon) ls(ctx context.Context, _ api.Request) api.Response {
	list, err := d.store.List()
	if err != nil {
		return errResp(err)
	}
	resp := api.Response{OK: true, Previews: []*api.Preview{}}
	for _, p := range list {
		resp.Previews = append(resp.Previews, d.view(ctx, p))
	}
	return resp
}

// gc supprime les previews dont le worktree a disparu, puis arrête les unités
// preview qui ne correspondent plus à aucune preview connue.
func (d *Daemon) gc(ctx context.Context, _ api.Request) api.Response {
	list, err := d.store.List()
	if err != nil {
		return errResp(err)
	}
	resp := api.Response{OK: true, Removed: []string{}}
	known := map[string]bool{}
	for _, p := range list {
		if _, err := os.Stat(p.Path); errors.Is(err, os.ErrNotExist) {
			unlock := d.lock(p.Path)
			err := d.remove(ctx, p)
			unlock()
			if err != nil {
				return errResp(err)
			}
			resp.Removed = append(resp.Removed, p.Label)
			continue
		}
		known[runUnit(p)], known[setupUnit(p)], known[buildUnit(p)] = true, true, true
	}
	if shares, err := d.store.Shares(); err == nil {
		for _, sh := range shares {
			app := d.shareApp(sh.Label)
			known[app.RunUnit()], known[app.BuildUnit()], known[gatewayUnit(sh.Label)] = true, true, true
			known["preview_tunnel-"+sh.Label+".service"] = true
		}
	}
	for _, prefix := range []string{runPrefix, setupPrefix, buildPrefix, "preview_share-", "preview_sharebuild-", gatewayPrefix, "preview_tunnel-"} {
		units, err := d.run.List(ctx, prefix)
		if err != nil {
			return errResp(err)
		}
		for _, u := range units {
			if !known[u] {
				d.run.Stop(ctx, u)
				resp.Removed = append(resp.Removed, u)
			}
		}
	}
	return resp
}
