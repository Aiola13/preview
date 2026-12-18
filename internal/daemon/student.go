package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"preview/internal/access"
	"preview/internal/config"
	"preview/internal/daemonconf"
	"preview/internal/names"
	"preview/internal/publish"
	"preview/internal/share"
	"preview/internal/store"
	"preview/internal/student"
)

// Previews d'étudiants.
//
// Un accès WireGuard (en pratique un invité, un étudiant) pousse un projet
// par git sur http://etudiant.<domaine>/git/<projet>.git. Il est reconnu à
// l'IP de la connexion, jamais à un en-tête ni à un mot de passe. Chaque
// branche poussée devient une preview : version figée au commit poussé,
// setup, build et run dans un conteneur Podman sans root au réseau
// verrouillé, aux limites fixées par l'administrateur. Le proxy ne la montre
// qu'à son propriétaire (et aux administrateurs). La page
// http://etudiant.<domaine> lui montre ses previews, et rien d'autre.
//
// Désactivé ou expiré : ses previews s'arrêtent. Révoqué : ses dépôts, ses
// previews et leurs données sont effacés.
const (
	studentLabel = "etudiant"                // page étudiant et dépôts git
	studentSlice = "preview-etudiants.slice" // à l'intérieur de preview.slice
	studentKeep  = 7 * 24 * time.Hour        // RuntimeMaxSec d'une preview d'étudiant
	studentTimer = 20 * time.Minute          // setup + build
	studentIdle  = time.Minute               // fréquence du contrôle d'inactivité
	studentRefs  = 20                        // branches suivies par dépôt
	studentRepos = 10                        // dépôts par accès
)

type students struct {
	dir   string      // <état>/students/<accès>/{repos,apps}
	bin   string      // binaire preview, monté dans les conteneurs pour verrouiller le réseau
	units share.Units // systemd (d.run) ; remplacé dans les tests

	mu       sync.Mutex
	jobs     map[string]context.CancelFunc // label -> build ou lancement en cours
	notes    map[string]string             // accès -> dernier message pour sa page
	lastIdle time.Time
}

func (d *Daemon) initStudents(ctx context.Context, stateDir string) error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Join(stateDir, "students")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	d.stu = &students{dir: dir, bin: bin, units: d.run, jobs: map[string]context.CancelFunc{}, notes: map[string]string{}}
	return d.writeSlice(ctx, studentSlice, "previews d'étudiants (limites communes)",
		fmt.Sprintf("CPUQuota=%d%%", int(d.conf.StudentCPUTotal*100+0.5)), "MemoryMax="+d.conf.StudentMemoryTotal,
		"MemorySwapMax=0", "TasksMax=4096", "CPUWeight=50")
}

// writeSlice écrit une tranche systemd utilisateur et applique ses limites.
func (d *Daemon) writeSlice(ctx context.Context, name, desc string, props ...string) error {
	cfg, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(cfg, "systemd", "user")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	unit := fmt.Sprintf("# Écrit par preview daemon d'après %s : ne pas modifier ici.\n[Unit]\nDescription=%s\n\n[Slice]\n%s\n",
		daemonconf.Path(), desc, strings.Join(props, "\n"))
	if err := os.WriteFile(filepath.Join(dir, name), []byte(unit), 0o644); err != nil {
		return err
	}
	return d.run.SliceLimits(ctx, name, props...)
}

func (d *Daemon) studentHome(accessID string) string { return filepath.Join(d.stu.dir, accessID) }
func (d *Daemon) studentRepos(accessID string) string {
	return filepath.Join(d.studentHome(accessID), "repos")
}

func (d *Daemon) studentLimits() student.Limits {
	return student.Limits{Images: d.conf.StudentImages, Memory: d.conf.StudentMemory, CPU: d.conf.StudentCPU, Timeout: studentTimer}
}

func studentRoute(a *store.StudentApp) publish.Route {
	return publish.Route{Label: a.Label, Port: a.Port}
}

func (d *Daemon) studentApp(a *store.StudentApp) *share.App {
	lim := d.studentLimits()
	url, _ := d.pub.URL(studentRoute(a))
	return &share.App{Units: d.stu.units, Bin: d.stu.bin, Dir: filepath.Join(d.studentHome(a.Access), "apps", a.Label),
		Label: a.Label, Slice: studentSlice, Kind: "student", Commit: a.Commit, URL: url,
		Load: func(dir string) (*config.Config, error) { return student.Load(dir, lim) }}
}

func (d *Daemon) studentNote(accessID, format string, args ...any) {
	d.stu.mu.Lock()
	d.stu.notes[accessID] = fmt.Sprintf(format, args...)
	d.stu.mu.Unlock()
}

// studentPeer reconnaît l'accès à l'IP de la connexion reçue par le proxy.
func (d *Daemon) studentPeer(r *http.Request) (access.Peer, int, string) {
	ip := publish.ClientIP(r)
	if ip == nil || access.RoleOfIP(ip) == "" {
		return access.Peer{}, http.StatusForbidden, "cette page s'ouvre depuis un appareil WireGuard"
	}
	if d.acc == nil {
		return access.Peer{}, http.StatusServiceUnavailable, "service d'accès absent"
	}
	p, ok, fresh := d.acc.byIP(ip.String())
	switch {
	case !fresh:
		return p, http.StatusServiceUnavailable, "service d'accès injoignable : réessaie dans un instant"
	case !ok:
		return p, http.StatusForbidden, "accès inconnu"
	case !p.Active():
		return p, http.StatusForbidden, "accès " + p.Status
	}
	return p, 0, ""
}

// ownedBy dit si la preview d'étudiant label appartient à cet accès.
func (d *Daemon) ownedBy(accessID, label string) bool {
	if d.stu == nil {
		return false
	}
	a, err := d.store.StudentApp(label)
	return err == nil && a.Access == accessID
}

// ---- git push ----

func (d *Daemon) studentGit(p access.Peer) *student.Git {
	return &student.Git{
		Dir: d.studentRepos(p.ID), MaxMB: d.conf.StudentRepoMB, User: p.Name,
		Create: func(project string) error {
			if n := len(student.Projects(d.studentRepos(p.ID))); n >= studentRepos {
				return fmt.Errorf("%d dépôts au plus : supprimes-en un depuis ta page", studentRepos)
			}
			log.Printf("étudiant %s : nouveau dépôt %s", p.Name, project)
			return student.Init(filepath.Join(d.studentRepos(p.ID), project+".git"), d.conf.StudentRepoMB)
		},
		Pushed: func(project string, before, after map[string]string) { d.studentPushed(p, project, before, after) },
	}
}

func (d *Daemon) studentPushed(p access.Peer, project string, before, after map[string]string) {
	var branches []string
	for b := range after {
		branches = append(branches, b)
	}
	sort.Strings(branches)
	for _, b := range branches {
		if before[b] != after[b] {
			d.studentDeploy(p, project, b, after[b])
		}
	}
	for b := range before {
		if _, ok := after[b]; ok {
			continue
		}
		if a, err := d.store.StudentAppFor(p.ID, project, b); err == nil {
			log.Printf("étudiant %s : branche %s/%s supprimée", p.Name, project, b)
			go d.studentRemove(context.Background(), a)
		}
	}
}

// studentLabelFor : <accès>-<projet> pour main ou master, sinon
// <accès>-<projet>-<branche>.
func studentLabelFor(owner, project, branch string) string {
	base := owner + "-" + project
	if branch == "main" || branch == "master" {
		return names.Label(base)
	}
	return names.Host(base, branch)
}

func (d *Daemon) studentDeploy(p access.Peer, project, branch, commit string) {
	a, err := d.store.StudentAppFor(p.ID, project, branch)
	if errors.Is(err, store.ErrNotFound) {
		apps, _ := d.store.StudentApps(p.ID)
		if len(apps) >= d.conf.StudentApps {
			d.studentNote(p.ID, "%s/%s reçu, mais pas lancé : %d previews au plus. Supprime-en une, puis pousse à nouveau.", project, branch, d.conf.StudentApps)
			log.Printf("étudiant %s : %s/%s non lancé (limite de %d previews)", p.Name, project, branch, d.conf.StudentApps)
			return
		}
		if len(branch) > 100 || names.Label(branch) == "" {
			d.studentNote(p.ID, "branche %q ignorée : choisis un nom plus court, en lettres et chiffres", branch)
			return
		}
		d.allocMu.Lock()
		label, err1 := d.freeLabel(studentLabelFor(p.Name, project, branch), "student:"+p.ID+"/"+project+"/"+branch)
		port, err2 := 0, err1
		if err1 == nil {
			port, err2 = d.freePort()
		}
		if err2 == nil {
			a = &store.StudentApp{Label: label, Access: p.ID, Owner: p.Name, Project: project, Branch: branch, Port: port}
			err2 = d.store.SaveStudentApp(a)
		}
		d.allocMu.Unlock()
		if err2 != nil {
			d.studentNote(p.ID, "%s/%s : %v", project, branch, err2)
			log.Printf("étudiant %s : %s/%s : %v", p.Name, project, branch, err2)
			return
		}
	} else if err != nil {
		log.Printf("étudiant %s : %v", p.Name, err)
		return
	}
	a.Commit, a.Desired, a.State, a.Step, a.LastError = commit, "running", "queued", "en attente", ""
	a.LastActivity = time.Now()
	_ = d.store.SaveStudentApp(a)
	d.studentNote(p.ID, "%s/%s reçu (commit %s) : construction lancée", project, branch, commit[:min(7, len(commit))])
	log.Printf("étudiant %s : %s/%s au commit %.12s, preview %s", p.Name, project, branch, commit, a.Label)
	go d.studentRun(a.Label, true)
}

// studentRun (re)lance une preview d'étudiant ; rebuild : nouvelle version
// figée, setup et build compris.
func (d *Daemon) studentRun(label string, rebuild bool) {
	ctx, cancel := context.WithCancel(context.Background())
	d.stu.mu.Lock()
	if prev := d.stu.jobs[label]; prev != nil {
		prev()
	}
	d.stu.jobs[label] = cancel
	d.stu.mu.Unlock()
	defer func() {
		d.stu.mu.Lock()
		cancel()
		delete(d.stu.jobs, label)
		d.stu.mu.Unlock()
	}()
	unlock := d.lock("student:" + label)
	defer unlock()
	if ctx.Err() != nil {
		return // remplacé par un push plus récent
	}
	a, err := d.store.StudentApp(label)
	if err != nil {
		return
	}
	app := d.studentApp(a)
	repo := filepath.Join(d.studentRepos(a.Access), a.Project+".git")
	fail := func(err error) {
		if ctx.Err() != nil {
			return
		}
		a.State, a.Desired, a.Step, a.LastError = "failed", "stopped", "", err.Error()
		app.Logf("échec : %v", err)
		_ = d.store.SaveStudentApp(a)
	}
	save := func(state, step string) {
		a.State, a.Step = state, step
		_ = d.store.SaveStudentApp(a)
	}
	var cfg *config.Config
	if rebuild || !app.Ready() {
		save("building", "setup et build dans le conteneur")
		_, cfg, err = app.Prepare(ctx, repo)
	} else {
		cfg, err = app.Config()
	}
	if err != nil {
		fail(err)
		return
	}
	_ = d.store.UseImage(cfg.Share.Image, time.Now())
	save("starting", "lancement de l'application")
	if err := d.pub.Publish(ctx, studentRoute(a)); err != nil {
		fail(fmt.Errorf("publication : %w", err))
		return
	}
	if err := app.Start(ctx, repo, cfg, a.Port, time.Now().Add(studentKeep), ""); err != nil {
		fail(err)
		return
	}
	a.LastError = ""
	a.LastActivity = time.Now()
	save("running", "")
}

func (d *Daemon) studentCancel(label string) {
	d.stu.mu.Lock()
	if c := d.stu.jobs[label]; c != nil {
		c()
	}
	d.stu.mu.Unlock()
}

func (d *Daemon) studentStop(ctx context.Context, a *store.StudentApp, why string) {
	d.studentCancel(a.Label)
	unlock := d.lock("student:" + a.Label)
	defer unlock()
	d.studentApp(a).Stop(ctx)
	a.Desired, a.State, a.Step = "stopped", "stopped", ""
	if why != "" {
		a.LastError = why
	}
	_ = d.store.SaveStudentApp(a)
}

func (d *Daemon) studentRemove(ctx context.Context, a *store.StudentApp) {
	d.studentCancel(a.Label)
	unlock := d.lock("student:" + a.Label)
	defer unlock()
	repo := filepath.Join(d.studentRepos(a.Access), a.Project+".git")
	if _, err := os.Stat(repo); err != nil {
		repo = ""
	}
	if err := d.studentApp(a).Remove(ctx, repo); err != nil {
		log.Printf("étudiant %s : suppression de %s : %v", a.Owner, a.Label, err)
	}
	_ = d.pub.Unpublish(ctx, a.Label)
	_ = d.store.DeleteStudentApp(a.Label)
}

// studentForget efface tout ce qui appartient à un accès révoqué.
func (d *Daemon) studentForget(ctx context.Context, accessID string) {
	apps, _ := d.store.StudentApps(accessID)
	for _, a := range apps {
		d.studentRemove(ctx, a)
	}
	if err := os.RemoveAll(d.studentHome(accessID)); err != nil {
		log.Printf("étudiant %s : effacement : %v", accessID, err)
	}
	d.stu.mu.Lock()
	delete(d.stu.notes, accessID)
	d.stu.mu.Unlock()
	log.Printf("accès %s révoqué : dépôts, previews et données effacés", accessID)
}

// studentReconcile suit la liste des accès : désactivé ou expiré, ses
// previews s'arrêtent ; révoqué, tout est effacé. Appelée après chaque
// lecture réussie de la liste.
func (d *Daemon) studentReconcile(ctx context.Context, list *access.Response) {
	if d.stu == nil || list == nil || len(list.Peers) == 0 {
		return // une liste vide ne prouve rien : il reste toujours un administrateur
	}
	peers := map[string]access.Peer{}
	for _, p := range list.Peers {
		peers[p.ID] = p
	}
	apps, err := d.store.StudentApps("")
	if err != nil {
		return
	}
	gone := map[string]bool{}
	for _, a := range apps {
		p, ok := peers[a.Access]
		switch {
		case !ok:
			gone[a.Access] = true
		case !p.Active() && (a.Desired == "running" || d.studentBusy(a.Label)):
			log.Printf("accès %s %s : preview %s arrêtée", p.Name, p.Status, a.Label)
			d.studentStop(ctx, a, "accès "+p.Status+" : preview arrêtée")
		}
	}
	// Dossiers sans accès (dépôts sans preview, par exemple).
	if ents, err := os.ReadDir(d.stu.dir); err == nil {
		for _, e := range ents {
			if _, ok := peers[e.Name()]; !ok && e.IsDir() {
				gone[e.Name()] = true
			}
		}
	}
	for id := range gone {
		d.studentForget(ctx, id)
	}
	d.stu.mu.Lock()
	due := time.Since(d.stu.lastIdle) >= studentIdle
	if due {
		d.stu.lastIdle = time.Now()
	}
	d.stu.mu.Unlock()
	if due {
		d.studentStopIdle(ctx)
	}
}

func (d *Daemon) studentBusy(label string) bool {
	d.stu.mu.Lock()
	defer d.stu.mu.Unlock()
	return d.stu.jobs[label] != nil
}

func (d *Daemon) studentStopIdle(ctx context.Context) {
	apps, _ := d.store.StudentApps("")
	for _, a := range apps {
		if a.State != "running" {
			continue
		}
		last := a.LastActivity
		if v, ok := d.activity.Load(a.Label); ok && v.(time.Time).After(last) {
			last = v.(time.Time)
		}
		if time.Since(last) >= d.conf.StudentIdle {
			log.Printf("étudiant %s : %s arrêtée, sans visite depuis %s", a.Owner, a.Label, d.conf.StudentIdleStop)
			d.studentStop(ctx, a, "arrêtée après "+d.conf.StudentIdleStop+" sans visite : relance-la depuis ta page")
		}
	}
}

// studentRestore remet les routes et relance ce qui devait tourner.
func (d *Daemon) studentRestore(ctx context.Context) []publish.Route {
	if d.stu == nil {
		return nil
	}
	apps, err := d.store.StudentApps("")
	if err != nil {
		return nil
	}
	var routes []publish.Route
	for _, a := range apps {
		routes = append(routes, studentRoute(a))
		if a.Desired != "running" {
			continue
		}
		if d.studentApp(a).Alive(ctx) {
			if a.State != "running" {
				a.State, a.Step = "running", ""
				_ = d.store.SaveStudentApp(a)
			}
			continue
		}
		go d.studentRun(a.Label, a.State == "queued" || a.State == "building")
	}
	return routes
}

// ---- vues ----

type studentAppView struct {
	Label        string    `json:"label"`
	Owner        string    `json:"owner"`
	Access       string    `json:"access,omitempty"`
	Project      string    `json:"project"`
	Branch       string    `json:"branch"`
	Commit       string    `json:"commit"`
	State        string    `json:"state"`
	Step         string    `json:"step,omitempty"`
	LastError    string    `json:"last_error,omitempty"`
	URL          string    `json:"url"`
	LastActivity time.Time `json:"last_activity"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func (d *Daemon) studentView(ctx context.Context, a *store.StudentApp, admin bool) studentAppView {
	url, _ := d.pub.URL(studentRoute(a))
	v := studentAppView{Label: a.Label, Owner: a.Owner, Project: a.Project, Branch: a.Branch,
		Commit: a.Commit[:min(7, len(a.Commit))], State: a.State, Step: a.Step, LastError: a.LastError,
		URL: url, LastActivity: a.LastActivity, UpdatedAt: a.UpdatedAt}
	if admin {
		v.Access = a.Access
	}
	if a.State == "running" && !d.studentBusy(a.Label) && !d.studentApp(a).Alive(ctx) {
		v.State, v.LastError = "failed", "l'application s'est arrêtée seule : regarde la fin du journal"
	}
	return v
}

// ---- page étudiant ----

func (d *Daemon) studentHost() string {
	url, _ := d.pub.URL(publish.Route{Label: studentLabel})
	return strings.ToLower(strings.TrimPrefix(url, "http://"))
}

// studentHandler sert http://etudiant.<domaine> : la page, son API (limitée
// aux previews de l'accès qui se connecte) et les dépôts git.
func (d *Daemon) studentHandler() http.Handler {
	host := d.studentHost()
	origin := "http://" + host
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", d.studentStatic("etudiant.html", "text/html; charset=utf-8"))
	mux.HandleFunc("GET /etudiant.js", d.studentStatic("etudiant.js", "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /app.css", d.studentStatic("app.css", "text/css; charset=utf-8"))
	mux.HandleFunc("GET /api/me", d.studentAPI(d.studentMe))
	mux.HandleFunc("GET /api/apps/{label}/log", d.studentAPI(d.studentLog))
	mux.HandleFunc("POST /api/apps/{label}/{action}", d.studentAPI(d.studentAction))
	mux.HandleFunc("POST /api/repos/{project}/delete", d.studentAPI(d.studentRepoDelete))
	mux.HandleFunc("/git/", func(w http.ResponseWriter, r *http.Request) {
		p, code, why := d.studentPeer(r)
		if code != 0 {
			http.Error(w, why, code)
			return
		}
		d.studentGit(p).ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("Cache-Control", "no-store")
		hd.Set("Cross-Origin-Resource-Policy", "same-origin")
		if strings.ToLower(r.Host) != host {
			http.Error(w, "hôte refusé", http.StatusMisdirectedRequest)
			return
		}
		// Une page d'un autre site (une preview, par exemple) ne pilote pas
		// celle-ci : Origin exact sur toute action, jamais de CORS.
		if o := r.Header.Get("Origin"); o != "" && o != origin {
			http.Error(w, "origine refusée", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (d *Daemon) studentStatic(name, typ string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := webFS.ReadFile("web/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", typ)
		_, _ = w.Write(data)
	}
}

type studentCtxKey struct{}

// studentAPI : accès reconnu à l'IP, en-tête X-Preview-UI exigé (une
// balise, un formulaire ou un fetch d'un autre site ne peuvent pas le
// poser), Origin exact sur toute action.
func (d *Daemon) studentAPI(h func(http.ResponseWriter, *http.Request, access.Peer)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Preview-UI") != "1" {
			jsonErr(w, http.StatusForbidden, "en-tête X-Preview-UI absent")
			return
		}
		if r.Method != http.MethodGet && r.Header.Get("Origin") == "" {
			jsonErr(w, http.StatusForbidden, "origine absente")
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			jsonErr(w, http.StatusForbidden, "requête d'un autre site")
			return
		}
		p, code, why := d.studentPeer(r)
		if code != 0 {
			jsonErr(w, code, why)
			return
		}
		h(w, r, p)
	}
}

func (d *Daemon) studentMe(w http.ResponseWriter, r *http.Request, p access.Peer) {
	apps, _ := d.store.StudentApps(p.ID)
	views := []studentAppView{}
	for _, a := range apps {
		views = append(views, d.studentView(r.Context(), a, false))
	}
	type repoView struct {
		Project  string   `json:"project"`
		Size     int64    `json:"size"`
		Branches []string `json:"branches"`
	}
	repos := []repoView{}
	for _, pr := range student.Projects(d.studentRepos(p.ID)) {
		dir := filepath.Join(d.studentRepos(p.ID), pr+".git")
		var br []string
		for b := range student.Branches(dir) {
			br = append(br, b)
		}
		sort.Strings(br)
		if br == nil {
			br = []string{}
		}
		repos = append(repos, repoView{Project: pr, Size: student.DirSize(dir), Branches: br})
	}
	d.stu.mu.Lock()
	note := d.stu.notes[p.ID]
	d.stu.mu.Unlock()
	jsonOut(w, http.StatusOK, map[string]any{
		"name": p.Name, "role": p.Role, "ip": p.IP, "expires": p.Expires,
		"git":    "http://" + d.studentHost() + "/git/",
		"images": student.Short(d.conf.StudentImages),
		"limits": map[string]any{"apps": d.conf.StudentApps, "memory": d.conf.StudentMemory, "cpu": d.conf.StudentCPU,
			"repo_mb": d.conf.StudentRepoMB, "idle_stop": d.conf.StudentIdleStop, "repos": studentRepos},
		"apps": views, "repos": repos, "note": note,
	})
}

// studentOwn rend la preview si elle appartient à l'accès ; sinon la même
// réponse qu'une preview inconnue.
func (d *Daemon) studentOwn(w http.ResponseWriter, r *http.Request, p access.Peer) *store.StudentApp {
	a, err := d.store.StudentApp(r.PathValue("label"))
	if err != nil || a.Access != p.ID {
		jsonErr(w, http.StatusNotFound, "preview inconnue")
		return nil
	}
	return a
}

func (d *Daemon) studentLog(w http.ResponseWriter, r *http.Request, p access.Peer) {
	a := d.studentOwn(w, r, p)
	if a == nil {
		return
	}
	lines, _ := tailFile(d.studentApp(a).LogPath(), 400)
	jsonOut(w, http.StatusOK, map[string]any{"lines": lines})
}

func (d *Daemon) studentAction(w http.ResponseWriter, r *http.Request, p access.Peer) {
	a := d.studentOwn(w, r, p)
	if a == nil {
		return
	}
	d.studentDo(w, r, a)
}

// studentDo : les actions sur une preview d'étudiant, pour lui comme pour
// un administrateur.
func (d *Daemon) studentDo(w http.ResponseWriter, r *http.Request, a *store.StudentApp) {
	switch r.PathValue("action") {
	case "reload", "rebuild":
		rebuild := r.PathValue("action") == "rebuild"
		a.Desired, a.State, a.Step, a.LastError = "running", "queued", "en attente", ""
		a.LastActivity = time.Now()
		_ = d.store.SaveStudentApp(a)
		go d.studentRun(a.Label, rebuild)
	case "stop":
		d.studentStop(r.Context(), a, "")
	case "delete":
		d.studentRemove(r.Context(), a)
		jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
		return
	default:
		jsonErr(w, http.StatusNotFound, "action inconnue")
		return
	}
	a, _ = d.store.StudentApp(a.Label)
	if a == nil {
		jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	jsonOut(w, http.StatusOK, d.studentView(r.Context(), a, false))
}

func (d *Daemon) studentRepoDelete(w http.ResponseWriter, r *http.Request, p access.Peer) {
	project := r.PathValue("project")
	dir := filepath.Join(d.studentRepos(p.ID), project+".git")
	if !student.ValidProject(project) {
		jsonErr(w, http.StatusNotFound, "dépôt inconnu")
		return
	}
	if _, err := os.Stat(dir); err != nil {
		jsonErr(w, http.StatusNotFound, "dépôt inconnu")
		return
	}
	apps, _ := d.store.StudentApps(p.ID)
	for _, a := range apps {
		if a.Project == project {
			d.studentRemove(r.Context(), a)
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("étudiant %s : dépôt %s supprimé", p.Name, project)
	jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- côté administrateur ----

func (u *ui) studentList(w http.ResponseWriter, r *http.Request) {
	out := []studentAppView{}
	if u.d.stu != nil {
		apps, err := u.d.store.StudentApps("")
		if err != nil {
			jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, a := range apps {
			out = append(out, u.d.studentView(r.Context(), a, true))
		}
	}
	jsonOut(w, http.StatusOK, map[string]any{"apps": out, "portal": "http://" + u.d.studentHost()})
}

func (u *ui) studentAdmin(w http.ResponseWriter, r *http.Request) {
	if u.d.stu == nil {
		jsonErr(w, http.StatusNotFound, "preview inconnue")
		return
	}
	a, err := u.d.store.StudentApp(r.PathValue("label"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, "preview inconnue")
		return
	}
	if r.PathValue("action") == "log" {
		lines, _ := tailFile(u.d.studentApp(a).LogPath(), 400)
		jsonOut(w, http.StatusOK, map[string]any{"lines": lines})
		return
	}
	u.d.studentDo(w, r, a)
}

// studentGate : la page étudiant et ses dépôts s'ouvrent à tout appareil
// WireGuard ; le gestionnaire vérifie lui-même l'accès.
func studentGateOK(ip net.IP, label string) bool { return label == studentLabel && ip != nil }
