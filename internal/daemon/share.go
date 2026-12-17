package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"preview/internal/api"
	"preview/internal/config"
	"preview/internal/gateway"
	"preview/internal/runner"
	"preview/internal/share"
	"preview/internal/store"
	"preview/internal/tunnel"
)

const (
	shareDefault  = 24 * time.Hour
	shareMin      = 5 * time.Minute
	shareMax      = 7 * 24 * time.Hour
	gatewayPrefix = "preview_gateway-"
	cloudflared   = "/usr/bin/cloudflared"
)

// shares : l'état propre aux partages dans le daemon.
type shares struct {
	dir    string // <état>/shares
	bin    string // binaire preview, pour la passerelle et le verrou réseau
	tunnel tunnel.Tunnel

	mu     sync.Mutex // création et suppression des partages
	cancel map[string]context.CancelFunc
}

func (d *Daemon) initShares(stateDir string) error {
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Join(stateDir, "shares")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	q := &tunnel.Quick{Units: d.run, Binary: cloudflared, Dir: filepath.Join(dir, "_tunnels"), Slice: previewSlice}
	q.OnRetry = func(id string, n int, err error) {
		log.Printf("partage %s : tunnel %d pas joignable (%v), essai suivant", id, n, err)
		if sh, e := d.store.GetShare(id); e == nil {
			d.shareStep(sh, fmt.Sprintf("ouverture du tunnel, essai %d sur 3 (Cloudflare tarde à publier le lien)", n+1))
		}
	}
	d.sh = &shares{dir: dir, bin: bin, tunnel: q, cancel: map[string]context.CancelFunc{}}
	return nil
}

func (d *Daemon) shareDir(label string) string { return filepath.Join(d.sh.dir, label) }
func gatewayUnit(label string) string          { return gatewayPrefix + label + ".service" }

func (d *Daemon) shareApp(label string) *share.App {
	return &share.App{Units: d.run, Bin: d.sh.bin, Dir: filepath.Join(d.shareDir(label), "app"), Label: label, Slice: previewSlice}
}

func (d *Daemon) shareStep(sh *store.Share, step string) {
	sh.Step = step
	_ = d.store.SaveShare(sh)
	d.shareApp(sh.Label).Logf("%s", step)
}

// freePorts : n ports libres, différents, non réservés en base.
func (d *Daemon) freePorts(n int) ([]int, error) {
	var out []int
	taken := map[int]bool{}
	used, err := d.store.PortsUsed()
	if err != nil {
		return nil, err
	}
	for port := portMin; port <= portMax && len(out) < n; port++ {
		if used[port] || taken[port] {
			continue
		}
		if l, err := listenLocal(port); err == nil {
			l.Close()
			out = append(out, port)
			taken[port] = true
		}
	}
	if len(out) < n {
		return nil, fmt.Errorf("plus de port libre entre %d et %d", portMin, portMax)
	}
	return out, nil
}

// share ouvre le partage public d'une preview. La réponse arrive tout de
// suite, avec le mot de passe ; la préparation continue en fond.
func (d *Daemon) share(ctx context.Context, req api.Request) api.Response {
	if d.sh == nil {
		return errResp(errors.New("partage indisponible sur ce daemon"))
	}
	cfg, err := config.Load(req.Path)
	if err != nil {
		return errResp(err)
	}
	if cfg.Share == nil {
		return errResp(errors.New("pas de section share dans preview.yml : un partage ne montre jamais le serveur de dev. Ajoute la commande de production (exemple dans SPEC.md, section « Le fichier preview.yml »), commite, puis relance"))
	}
	dur := shareDefault
	if req.For != "" {
		if dur, err = parseFor(req.For); err != nil {
			return errResp(err)
		}
	}
	pw := strings.TrimSpace(req.Password)
	if pw == "" {
		pw = gateway.Password()
	} else if len(pw) < 8 {
		return errResp(errors.New("mot de passe trop court : 8 caractères au moins (ou rien, pour en générer un)"))
	}
	if !isExecFile(cloudflared) {
		return errResp(errors.New("cloudflared absent : lance `sudo deploy/install.sh cloudflared`"))
	}

	d.sh.mu.Lock()
	defer d.sh.mu.Unlock()
	p, _, err := d.ensure(req.Path, cfg, req.PathEnv)
	if err != nil {
		return errResp(err)
	}
	if old, err := d.store.GetShare(p.Label); err == nil {
		if old.State != "failed" && time.Now().Before(old.Until) {
			v := d.shareView(old)
			v.Existing = true
			return api.Response{OK: true, Share: v}
		}
		d.teardown(context.Background(), old)
	}

	d.allocMu.Lock()
	ports, err := d.freePorts(2)
	if err != nil {
		d.allocMu.Unlock()
		return errResp(err)
	}
	sh := &store.Share{Label: p.Label, Path: p.Path, State: "preparing", Step: "version figée du dernier commit",
		AppPort: ports[0], GwPort: ports[1], Until: time.Now().Add(dur).Truncate(time.Second)}
	err = d.store.SaveShare(sh)
	d.allocMu.Unlock()
	if err != nil {
		return errResp(err)
	}
	if err := d.writeGateway(sh, pw); err != nil {
		d.teardown(context.Background(), sh)
		return errResp(err)
	}
	log.Printf("partage %s : ouverture pour %s", sh.Label, dur)
	v := d.shareView(sh)
	v.Password = pw
	d.openShare(sh, true)
	return api.Response{OK: true, Share: v}
}

func parseFor(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	var dur time.Duration
	var err error
	if n, e := strconv.Atoi(strings.TrimSuffix(s, "d")); strings.HasSuffix(s, "d") && e == nil {
		dur = time.Duration(n) * 24 * time.Hour
	} else if dur, err = time.ParseDuration(s); err != nil {
		return 0, fmt.Errorf("durée %q illisible (exemples : 30m, 2h, 24h, 3d)", s)
	}
	if dur < shareMin || dur > shareMax {
		return 0, fmt.Errorf("durée %s : entre %s et 7 jours", s, shareMin)
	}
	return dur, nil
}

// writeGateway écrit la configuration de la passerelle : seule cible la
// version partagée, mot de passe en bcrypt, clé de cookie neuve.
func (d *Daemon) writeGateway(sh *store.Share, password string) error {
	hash, err := gateway.Hash(password)
	if err != nil {
		return err
	}
	dir := d.shareDir(sh.Label)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	cfg := gateway.Config{
		Listen: "127.0.0.1:" + strconv.Itoa(sh.GwPort), Target: "http://127.0.0.1:" + strconv.Itoa(sh.AppPort),
		PasswordHash: hash, Secret: gateway.Secret(), Until: sh.Until, Visits: filepath.Join(dir, "visits.jsonl"),
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(cfg, "", "  ")
	return os.WriteFile(filepath.Join(dir, "gateway.json"), data, 0o600)
}

func (d *Daemon) startGateway(ctx context.Context, sh *store.Share) error {
	dir := d.shareDir(sh.Label)
	d.run.Stop(ctx, gatewayUnit(sh.Label))
	err := d.run.Start(ctx, runnerSpec(gatewayUnit(sh.Label), "preview "+sh.Label+" : passerelle du partage", dir,
		[]string{d.sh.bin, "gateway", "--config", filepath.Join(dir, "gateway.json")},
		"128M", 0.5, filepath.Join(dir, "gateway.log"), time.Until(sh.Until)))
	if err != nil {
		return err
	}
	url := "http://127.0.0.1:" + strconv.Itoa(sh.GwPort) + "/__preview/health"
	for i := 0; i < 50; i++ {
		if r, err := http.Get(url); err == nil {
			r.Body.Close()
			if r.StatusCode == http.StatusNoContent {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return errors.New("la passerelle ne répond pas (voir gateway.log)")
}

// openShare prépare (si build) puis lance la version partagée, la
// passerelle et le tunnel, en fond. La compilation et l'ouverture du tunnel
// avancent en même temps ; l'application démarre ensuite, avec son adresse
// publique dans PREVIEW_URL.
func (d *Daemon) openShare(sh *store.Share, build bool) {
	ctx, cancel := context.WithCancel(context.Background())
	d.sh.cancel[sh.Label] = cancel
	oldURL := sh.URL
	go func() {
		defer cancel()
		app := d.shareApp(sh.Label)
		fail := func(err error) {
			if ctx.Err() != nil {
				return // unshare en cours
			}
			log.Printf("partage %s : %v", sh.Label, err)
			d.stopShareUnits(context.Background(), sh)
			sh.State, sh.Step, sh.LastError = "failed", "", err.Error()
			_ = d.store.SaveShare(sh)
			app.Logf("échec : %v", err)
		}
		var cfg *config.Config
		var ver *share.Version
		var buildErr error
		var wg sync.WaitGroup
		bctx, bcancel := context.WithCancel(ctx)
		defer bcancel()
		if build {
			wg.Add(1)
			go func() {
				defer wg.Done()
				v, c, err := app.Prepare(bctx, sh.Path)
				ver, cfg, buildErr = v, c, err
				if err != nil {
					bcancel()
				}
			}()
			d.shareStep(sh, "compilation de la version figée, et ouverture du tunnel")
		} else {
			if cfg, buildErr = app.Config(); buildErr != nil {
				fail(buildErr)
				return
			}
			d.shareStep(sh, "relance : ouverture du tunnel")
		}
		var pub string
		err := d.startGateway(bctx, sh)
		if err == nil {
			pub, err = d.sh.tunnel.Open(bctx, sh.Label, "http://127.0.0.1:"+strconv.Itoa(sh.GwPort), sh.Until)
		}
		if err != nil {
			bcancel()
		} else if build {
			d.shareStep(sh, "tunnel prêt, fin de la compilation")
		}
		wg.Wait()
		if ver != nil {
			sh.Commit, sh.Dirty = ver.Short, ver.Dirty
		}
		if cfg != nil {
			_ = d.store.UseImage(cfg.Share.Image, time.Now())
		}
		switch {
		case buildErr != nil:
			fail(buildErr)
			return
		case err != nil:
			fail(fmt.Errorf("tunnel : %w", err))
			return
		}
		d.shareStep(sh, "lancement de la version partagée")
		if err := app.Start(ctx, sh.Path, cfg, sh.AppPort, sh.Until, pub); err != nil {
			fail(err)
			return
		}
		sh.URL, sh.State, sh.Step, sh.LastError = pub, "open", "", ""
		sh.URLChanged = oldURL != "" && oldURL != pub
		if err := d.store.SaveShare(sh); err != nil {
			log.Printf("partage %s : %v", sh.Label, err)
		}
		app.Logf("partage ouvert : %s, jusqu'au %s", pub, sh.Until.Format("2006-01-02 15:04"))
		log.Printf("partage %s ouvert : %s", sh.Label, pub)
	}()
}

func (d *Daemon) stopShareUnits(ctx context.Context, sh *store.Share) {
	_ = d.sh.tunnel.Close(ctx, sh.Label)
	d.run.Stop(ctx, gatewayUnit(sh.Label))
	d.shareApp(sh.Label).Stop(ctx)
}

// teardown arrête tout et efface le partage : tunnel, passerelle, version
// figée, données de test, journaux et ligne en base.
func (d *Daemon) teardown(ctx context.Context, sh *store.Share) {
	if cancel := d.sh.cancel[sh.Label]; cancel != nil {
		cancel()
		delete(d.sh.cancel, sh.Label)
	}
	d.stopShareUnits(ctx, sh)
	if err := d.shareApp(sh.Label).Remove(ctx, sh.Path); err != nil {
		log.Printf("partage %s : %v", sh.Label, err)
	}
	_ = os.RemoveAll(d.shareDir(sh.Label))
	if err := d.store.DeleteShare(sh.Label); err != nil {
		log.Printf("partage %s : %v", sh.Label, err)
	}
}

func (d *Daemon) unshare(ctx context.Context, req api.Request) api.Response {
	if d.sh == nil {
		return errResp(errors.New("partage indisponible sur ce daemon"))
	}
	d.sh.mu.Lock()
	defer d.sh.mu.Unlock()
	resp := api.Response{OK: true, Removed: []string{}}
	if req.All {
		list, err := d.store.Shares()
		if err != nil {
			return errResp(err)
		}
		for _, sh := range list {
			d.teardown(ctx, sh)
			resp.Removed = append(resp.Removed, sh.Label)
		}
		return resp
	}
	p, err := d.known(req.Path)
	if err != nil {
		return errResp(err)
	}
	sh, err := d.store.GetShare(p.Label)
	if errors.Is(err, store.ErrNotFound) {
		return resp
	}
	if err != nil {
		return errResp(err)
	}
	d.teardown(ctx, sh)
	resp.Removed = append(resp.Removed, sh.Label)
	log.Printf("partage %s fermé", sh.Label)
	return resp
}

// unshareLabel : la preview disparaît (gc, suppression), son partage aussi.
func (d *Daemon) unshareLabel(ctx context.Context, label string) {
	if d.sh == nil {
		return
	}
	d.sh.mu.Lock()
	defer d.sh.mu.Unlock()
	if sh, err := d.store.GetShare(label); err == nil {
		d.teardown(ctx, sh)
	}
}

func (d *Daemon) shareStatus(ctx context.Context, req api.Request) api.Response {
	if d.sh == nil {
		return api.Response{OK: true, Shares: []*api.Share{}}
	}
	list, err := d.store.Shares()
	if err != nil {
		return errResp(err)
	}
	resp := api.Response{OK: true, Shares: []*api.Share{}}
	for _, sh := range list {
		if req.Path != "" && sh.Path != req.Path {
			continue
		}
		v := d.shareView(sh)
		if req.Path != "" {
			resp.Share = v
		}
		resp.Shares = append(resp.Shares, v)
	}
	return resp
}

func (d *Daemon) shareView(sh *store.Share) *api.Share {
	v := &api.Share{ID: sh.Label, Path: sh.Path, State: sh.State, Step: sh.Step, URL: sh.URL, Commit: sh.Commit,
		Dirty: sh.Dirty, CreatedAt: sh.CreatedAt, Until: sh.Until, URLChanged: sh.URLChanged, Error: sh.LastError}
	if p, err := d.store.GetByLabel(sh.Label); err == nil {
		v.Project, v.Branch = p.Project, p.Branch
	}
	v.Visits, v.Pages, v.Refused = readVisits(filepath.Join(d.shareDir(sh.Label), "visits.jsonl"), 10)
	return v
}

// readVisits lit le journal de la passerelle : les n dernières visites
// (pages et connexions), le nombre de pages vues et d'essais refusés.
func readVisits(path string, n int) ([]*api.ShareVisit, int, int) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, 0
	}
	defer f.Close()
	var all []*api.ShareVisit
	pages, refused := 0, 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var v gateway.Visit
		if json.Unmarshal(sc.Bytes(), &v) != nil {
			continue
		}
		switch v.Event {
		case "page":
			pages++
		case "refus", "bloqué":
			if v.Path == "/__preview/login" {
				refused++
			}
			continue
		case "login":
		default:
			continue
		}
		all = append(all, &api.ShareVisit{At: v.At, IP: v.IP, Event: v.Event, Path: v.Path})
	}
	var out []*api.ShareVisit
	for i := len(all) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, all[i])
	}
	return out, pages, refused
}

// expireShares efface les partages expirés. systemd a déjà coupé leurs
// unités (RuntimeMaxSec) et la passerelle refuse l'accès : ceci libère le
// reste (ports, worktree, données).
func (d *Daemon) expireShares(ctx context.Context) {
	if d.sh == nil {
		return
	}
	list, err := d.store.Shares()
	if err != nil {
		return
	}
	for _, sh := range list {
		if !time.Now().Before(sh.Until) {
			d.sh.mu.Lock()
			if cur, err := d.store.GetShare(sh.Label); err == nil && !time.Now().Before(cur.Until) {
				log.Printf("partage %s expiré", sh.Label)
				d.teardown(ctx, cur)
			}
			d.sh.mu.Unlock()
		}
	}
}

// restoreShares, au démarrage : efface les partages expirés, rouvre les
// autres si leurs unités sont tombées (redémarrage du VPS). Le lien Quick
// Tunnel change alors : URLChanged le signale.
func (d *Daemon) restoreShares(ctx context.Context) {
	if d.sh == nil {
		return
	}
	d.expireShares(ctx)
	list, err := d.store.Shares()
	if err != nil {
		log.Printf("partages : %v", err)
		return
	}
	known := map[string]bool{}
	d.sh.mu.Lock()
	defer d.sh.mu.Unlock()
	for _, sh := range list {
		known[sh.Label] = true
		if sh.State == "failed" {
			continue
		}
		app := d.shareApp(sh.Label)
		gw, _ := d.run.State(ctx, gatewayUnit(sh.Label))
		if sh.State == "open" && app.Alive(ctx) && gw.Running() && d.sh.tunnel.Alive(ctx, sh.Label) {
			continue
		}
		log.Printf("partage %s : relance (lien précédent : %s)", sh.Label, orNone(sh.URL))
		d.stopShareUnits(ctx, sh)
		sh.State = "preparing"
		_ = d.store.SaveShare(sh)
		// Interrompu pendant la compilation, ou version figée disparue : on refait tout.
		d.openShare(sh, sh.Commit == "" || !app.Ready())
	}
	// Dossiers sans partage en base (daemon coupé pendant un unshare).
	entries, _ := os.ReadDir(d.sh.dir)
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), "_") && !known[e.Name()] {
			d.shareApp(e.Name()).Stop(ctx)
			_ = os.RemoveAll(filepath.Join(d.sh.dir, e.Name()))
		}
	}
}

func orNone(s string) string {
	if s == "" {
		return "aucun"
	}
	return s
}

func isExecFile(f string) bool {
	st, err := os.Stat(f)
	return err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0
}

func listenLocal(port int) (net.Listener, error) {
	return net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
}

func runnerSpec(unit, desc, dir string, argv []string, memory string, cpu float64, logPath string, timeout time.Duration) runner.Spec {
	return runner.Spec{Unit: unit, Desc: desc, Dir: dir, Argv: argv, Memory: memory, CPU: cpu,
		Slice: previewSlice, LogPath: logPath, Timeout: timeout}
}
