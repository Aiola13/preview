package daemon

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"preview/internal/api"
	"preview/internal/config"
	"preview/internal/runner"
	"preview/internal/store"
)

//go:embed check/check.mjs
var checkScript []byte

const checkPrefix = "preview_check-"

func checkUnit(p *store.Preview) string { return checkPrefix + p.Label + ".service" }

// Chromium vient du paquet Debian (mises à jour de sécurité par apt).
var browsers = []string{"/usr/bin/chromium-headless-shell", "/usr/lib/chromium/chromium-headless-shell", "/usr/bin/chromium"}

func playwrightDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "preview", "playwright")
}

// findNode cherche node dans le PATH de l'appelant, puis aux endroits habituels.
func findNode(pathEnv string) string {
	for _, dir := range filepath.SplitList(pathEnv) {
		if f := filepath.Join(dir, "node"); isExec(f) {
			return f
		}
	}
	home, _ := os.UserHomeDir()
	for _, f := range []string{filepath.Join(home, ".local", "node", "bin", "node"), "/usr/local/bin/node", "/usr/bin/node"} {
		if isExec(f) {
			return f
		}
	}
	if f, err := exec.LookPath("node"); err == nil {
		return f
	}
	return ""
}

func isExec(f string) bool {
	info, err := os.Stat(f)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

type checkInput struct {
	URL          string   `json:"url"`
	Paths        []string `json:"paths"`
	Ignore       []string `json:"ignore"`
	ResolverRule string   `json:"resolverRule,omitempty"`
	Browser      string   `json:"browser"`
	Modules      string   `json:"modules"`
	Out          string   `json:"out"`
}

// check ouvre la preview dans Chromium (ordinateur et mobile), prend les
// captures et relève les erreurs console et réseau.
func (d *Daemon) check(ctx context.Context, req api.Request) api.Response {
	p, err := d.store.Get(req.Path)
	if errors.Is(err, store.ErrNotFound) {
		return errResp(errors.New("aucune preview pour ce dossier : lance `preview up`"))
	} else if err != nil {
		return errResp(err)
	}
	if p.Type != config.TypeWeb {
		return errResp(errors.New("preview check vérifie un projet web ; un projet artifact se vérifie par son build (`preview reload`)"))
	}
	if st, err := d.run.State(ctx, runUnit(p)); err != nil || !st.Running() {
		return errResp(errors.New("la preview ne tourne pas : lance `preview up` ou `preview reload`"))
	}
	cfg, err := config.Load(p.Path)
	if err != nil {
		return errResp(err)
	}
	paths := req.Paths
	if len(paths) == 0 {
		paths = cfg.Check.Paths
	}
	if len(paths) == 0 {
		paths = []string{"/"}
	}
	for _, s := range paths {
		if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || len(paths) > 10 {
			return errResp(fmt.Errorf("chemin %q : il doit commencer par un seul / (10 chemins au plus)", s))
		}
	}
	browser := ""
	for _, b := range browsers {
		if isExec(b) {
			browser = b
			break
		}
	}
	mods := playwrightDir()
	if _, err := os.Stat(filepath.Join(mods, "node_modules", "playwright-core")); err != nil || browser == "" {
		return errResp(errors.New("Playwright ou Chromium absent : lance `sudo deploy/install.sh playwright`"))
	}
	node := findNode(p.PathEnv)
	if node == "" {
		return errResp(errors.New("node introuvable"))
	}

	u, host := d.pub.URL(route(p))
	in := checkInput{URL: u, Paths: paths, Ignore: cfg.Check.Ignore, Browser: browser, Modules: mods}
	if in.Ignore == nil {
		in.Ignore = []string{}
	}
	// Chromium résout lui-même le nom de la preview : pas de dépendance au DNS.
	if pu, err := url.Parse(u); err == nil && net.ParseIP(pu.Hostname()) == nil {
		in.ResolverRule = "MAP " + pu.Hostname() + " " + d.conf.ListenIP
	}
	_ = host
	id := time.Now().Format("20060102-150405.000")
	in.Out = filepath.Join(d.checksDir, p.Label, id)
	if err := os.MkdirAll(in.Out, 0o700); err != nil {
		return errResp(err)
	}
	script := filepath.Join(d.checksDir, "check.mjs")
	if err := os.WriteFile(script, checkScript, 0o600); err != nil {
		return errResp(err)
	}
	inFile := filepath.Join(in.Out, "input.json")
	data, _ := json.Marshal(in)
	if err := os.WriteFile(inFile, data, 0o600); err != nil {
		return errResp(err)
	}
	logFile := filepath.Join(in.Out, "check.log")
	err = d.run.RunWait(context.WithoutCancel(ctx), runner.Spec{
		Unit: checkUnit(p), Desc: "preview " + p.Label + " : check", Dir: in.Out,
		Argv: []string{node, script, inFile}, Memory: "1G", CPU: 1, Slice: previewSlice,
		LogPath: logFile, Timeout: 2 * time.Minute,
	})
	defer d.pruneChecks(p.Label)
	if err != nil {
		tail, _ := tailFile(logFile, 30)
		return api.Response{Error: "la vérification n'a pas pu tourner : " + err.Error(), LogTail: tail}
	}
	var rep api.CheckReport
	raw, err := os.ReadFile(filepath.Join(in.Out, "report.json"))
	if err == nil {
		err = json.Unmarshal(raw, &rep)
	}
	if err != nil {
		tail, _ := tailFile(logFile, 30)
		return api.Response{Error: "rapport illisible : " + err.Error(), LogTail: tail}
	}
	rep.ID, rep.Dir = p.Label, in.Out
	for _, pg := range rep.Pages {
		rep.Errors += len(pg.Errors)
		rep.Warnings += len(pg.Warnings)
	}
	resp := api.Response{OK: rep.Errors == 0, Check: &rep}
	if rep.Errors > 0 {
		resp.Error = fmt.Sprintf("%d erreur(s) dans la page", rep.Errors)
	}
	return resp
}

// pruneChecks garde les checkKeep dernières vérifications de la preview.
func (d *Daemon) pruneChecks(label string) {
	for _, it := range d.oldChecks(map[string]bool{label: true}) {
		if filepath.Base(filepath.Dir(it.Target)) == label {
			_ = os.RemoveAll(it.Target)
		}
	}
}
