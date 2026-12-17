package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"preview/internal/api"
	"preview/internal/config"
	"preview/internal/daemonconf"
	"preview/internal/names"
	"preview/internal/store"
)

// Nettoyage des vieux builds, des images Podman, des caches orphelins et des
// worktrees fusionnés. Il ne touche jamais à du travail non commité : un
// worktree n'est retiré que s'il est propre, et par `git worktree remove`
// sans --force, qui refuse lui-même un worktree modifié.

const day = 24 * time.Hour

type cleanPolicy struct {
	builds, images, worktrees time.Duration
}

func policyOf(dc *daemonconf.Config) cleanPolicy {
	return cleanPolicy{
		builds:    time.Duration(dc.CleanupBuildsDays) * day,
		images:    time.Duration(dc.CleanupImagesDays) * day,
		worktrees: time.Duration(dc.CleanupWorktreesDays) * day,
	}
}

// cleanup prépare la liste et, si apply, supprime. Chaque suppression revérifie
// ses conditions juste avant d'agir.
func (d *Daemon) cleanup(ctx context.Context, pol cleanPolicy, apply bool) *api.CleanReport {
	d.cleanMu.Lock()
	defer d.cleanMu.Unlock()
	rep := &api.CleanReport{Applied: apply, Remove: []*api.CleanItem{}, Keep: []*api.CleanItem{}}
	type job struct {
		item *api.CleanItem
		do   func() error
	}
	var jobs []job
	add := func(it *api.CleanItem, do func() error) {
		rep.Remove = append(rep.Remove, it)
		jobs = append(jobs, job{it, do})
	}
	list, err := d.store.List()
	if err != nil {
		rep.Keep = append(rep.Keep, &api.CleanItem{Kind: "état", Reason: "base illisible : " + err.Error()})
		return rep
	}
	now := time.Now()

	// Builds : plus vieux que pol.builds, sauf le dernier réussi de chaque worktree.
	labels := map[string]bool{}
	for _, p := range list {
		labels[p.Label] = true
		bs, err := d.store.Builds(p.Path)
		if err != nil {
			continue
		}
		lastOK := ""
		for _, b := range bs {
			if b.Status == "ok" {
				lastOK = b.ID
				break
			}
		}
		for _, b := range bs {
			if b.ID == lastOK || now.Sub(b.StartedAt) < pol.builds {
				continue
			}
			p, b := p, b
			dir := d.buildDir(p, b.ID)
			add(&api.CleanItem{Kind: "build", Target: dir, Size: dirSize(dir),
				Reason: fmt.Sprintf("build %s de %s, du %s", statusFR(b.Status), p.Label, b.StartedAt.Format("2006-01-02"))},
				func() error {
					if err := os.RemoveAll(dir); err != nil {
						return err
					}
					return d.store.DeleteBuild(b.ID)
				})
		}
	}
	// Dossiers de builds sans preview (restes d'une version précédente).
	if ents, err := os.ReadDir(d.buildsDir); err == nil {
		for _, e := range ents {
			if e.IsDir() && !labels[e.Name()] {
				dir := filepath.Join(d.buildsDir, e.Name())
				add(&api.CleanItem{Kind: "build", Target: dir, Size: dirSize(dir), Reason: "builds d'une preview qui n'existe plus"},
					func() error { return os.RemoveAll(dir) })
			}
		}
	}

	// Caches de compilation d'un projet qui n'a plus aucune preview.
	projects := map[string]bool{}
	for _, p := range list {
		projects[names.Label(p.Project)] = true
	}
	if ents, err := os.ReadDir(d.cacheDir); err == nil {
		for _, e := range ents {
			if e.IsDir() && !projects[e.Name()] {
				dir := filepath.Join(d.cacheDir, e.Name())
				add(&api.CleanItem{Kind: "cache", Target: dir, Size: dirSize(dir), Reason: "cache d'un projet sans preview"},
					func() error { return os.RemoveAll(dir) })
			}
		}
	}

	// Captures de preview check : les checkKeep dernières par preview.
	for _, it := range d.oldChecks(labels) {
		dir := it.Target
		add(it, func() error { return os.RemoveAll(dir) })
	}

	// Images Podman.
	images, err := d.unusedImages(ctx, list, pol, now)
	if err != nil {
		rep.Keep = append(rep.Keep, &api.CleanItem{Kind: "image", Reason: "podman images : " + err.Error()})
	}
	for _, im := range images {
		im := im
		add(im.item, func() error { return d.removeImage(ctx, im) })
	}

	// Worktrees fusionnés et propres.
	removeWT, keepWT := d.mergedWorktrees(ctx, list, pol.worktrees, now)
	rep.Keep = append(rep.Keep, keepWT...)
	for _, w := range removeWT {
		w := w
		add(w.item, func() error { return d.removeWorktree(ctx, w, pol.worktrees) })
	}

	for _, it := range rep.Remove {
		rep.Size += it.Size
	}
	if !apply {
		return rep
	}
	for _, j := range jobs {
		if err := j.do(); err != nil {
			j.item.Error = err.Error()
			rep.Size -= j.item.Size
			log.Printf("nettoyage : %s %s : %v", j.item.Kind, j.item.Target, err)
		} else {
			log.Printf("nettoyage : %s %s supprimé (%s)", j.item.Kind, j.item.Target, j.item.Reason)
		}
	}
	return rep
}

func statusFR(s string) string {
	if s == "ok" {
		return "réussi"
	}
	return "en échec"
}

// dirSize additionne les fichiers réguliers, sans suivre les liens.
func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			if info, err := e.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// ---- images ----

type podImage struct {
	ID       string   `json:"Id"`
	Names    []string `json:"Names"`
	Size     int64    `json:"Size"`
	Created  int64    `json:"Created"`
	Dangling bool     `json:"Dangling"`
}

type imageJob struct {
	item *api.CleanItem
	ref  string // nom, ou identifiant pour une image sans étiquette
	name string // nom suivi en base, vide pour une image sans étiquette
}

func (d *Daemon) podman(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "podman", args...)
	cmd.Dir = d.cacheDir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%v : %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// unusedImages : images sans étiquette, et images qu'aucun preview.yml connu
// ne cite et qu'aucun build n'a utilisées depuis pol.images.
func (d *Daemon) unusedImages(ctx context.Context, list []*store.Preview, pol cleanPolicy, now time.Time) ([]imageJob, error) {
	out, err := d.podman(ctx, "images", "--format", "json")
	if err != nil {
		return nil, err
	}
	var imgs []podImage
	if err := json.Unmarshal(out, &imgs); err != nil {
		return nil, err
	}
	wanted := map[string]bool{}
	for _, p := range list {
		cfg, err := config.Load(p.Path)
		if err != nil {
			continue
		}
		if p.Type == config.TypeArtifact {
			wanted[cfg.Image] = true
		}
		if cfg.Share != nil {
			wanted[cfg.Share.Image] = true // image de preview share
		}
	}
	// Partages en cours : leur image vient du commit figé, qui peut différer du worktree.
	if shares, err := d.store.Shares(); err == nil && d.sh != nil {
		for _, sh := range shares {
			if cfg, err := d.shareApp(sh.Label).Config(); err == nil {
				wanted[cfg.Share.Image] = true
			}
		}
	}
	used, _ := d.store.ImagesUsed()
	var jobs []imageJob
	for _, im := range imgs {
		if im.Dangling || len(im.Names) == 0 {
			id := im.ID
			if len(id) > 12 {
				id = id[:12]
			}
			jobs = append(jobs, imageJob{ref: im.ID, item: &api.CleanItem{Kind: "image", Target: "<sans étiquette> " + id,
				Size: im.Size, Reason: "ancienne version d'une image, plus étiquetée"}})
			continue
		}
		// Une image peut porter plusieurs noms : on la garde si l'un d'eux sert.
		keep, seen := false, false
		last := time.Unix(im.Created, 0)
		for _, n := range im.Names {
			if wanted[n] {
				keep = true
			}
			if t, ok := used[n]; ok {
				if !seen || t.After(last) {
					last = t
				}
				seen = true
			}
		}
		if keep || now.Sub(last) < pol.images {
			continue
		}
		why := fmt.Sprintf("citée par aucun preview.yml, dernier build le %s", last.Format("2006-01-02"))
		if !seen {
			why = fmt.Sprintf("citée par aucun preview.yml, jamais utilisée par un build, créée le %s", last.Format("2006-01-02"))
		}
		for _, n := range im.Names {
			jobs = append(jobs, imageJob{ref: n, name: n, item: &api.CleanItem{Kind: "image", Target: n, Size: im.Size, Reason: why}})
			im.Size = 0 // la taille n'est comptée qu'une fois
		}
	}
	return jobs, nil
}

// removeImage : sans --force, Podman refuse une image utilisée par un conteneur.
func (d *Daemon) removeImage(ctx context.Context, j imageJob) error {
	if _, err := d.podman(ctx, "rmi", j.ref); err != nil {
		return err
	}
	if j.name != "" {
		_ = d.store.ForgetImage(j.name)
	}
	return nil
}

// ---- worktrees ----

type worktree struct {
	repo, path, branch string
	item               *api.CleanItem
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s : %v : %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// repos : dépôts (dossier .git commun) qui ont au moins une preview.
func repos(ctx context.Context, list []*store.Preview) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range list {
		c, err := git(ctx, p.Path, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// defaultBranches : la branche par défaut locale et celle du serveur, si connues.
func defaultBranches(ctx context.Context, repo string) []string {
	var out []string
	if r, err := git(ctx, repo, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
		out = append(out, r)
		out = append(out, "refs/heads/"+strings.TrimPrefix(r, "refs/remotes/origin/"))
	} else {
		for _, b := range []string{"main", "master"} {
			if _, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+b); err == nil {
				out = append(out, "refs/heads/"+b)
				break
			}
		}
	}
	var ok []string
	for _, r := range out {
		if _, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", r); err == nil {
			ok = append(ok, r)
		}
	}
	return ok
}

type wtEntry struct {
	path, branch     string
	detached, locked bool
	prunable, main   bool
}

func listWorktrees(ctx context.Context, repo string) ([]wtEntry, error) {
	out, err := git(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []wtEntry
	for i, block := range strings.Split(strings.TrimSpace(out), "\n\n") {
		var e wtEntry
		e.main = i == 0
		for _, l := range strings.Split(block, "\n") {
			k, v, _ := strings.Cut(l, " ")
			switch k {
			case "worktree":
				e.path = v
			case "branch":
				e.branch = v
			case "detached":
				e.detached = true
			case "locked":
				e.locked = true
			case "prunable":
				e.prunable = true
			case "bare":
				e.main = true
			}
		}
		list = append(list, e)
	}
	return list, nil
}

// lastTouch : dernière modification du HEAD, de l'index ou du reflog du
// worktree, ou dernière activité de sa preview.
func lastTouch(ctx context.Context, path string, p *store.Preview) time.Time {
	var t time.Time
	if gd, err := git(ctx, path, "rev-parse", "--absolute-git-dir"); err == nil {
		for _, f := range []string{"HEAD", "index", "logs/HEAD"} {
			if info, err := os.Stat(filepath.Join(gd, f)); err == nil && info.ModTime().After(t) {
				t = info.ModTime()
			}
		}
	}
	if p != nil {
		for _, pt := range []time.Time{p.LastActivity, p.UpdatedAt} {
			if pt.After(t) {
				t = pt
			}
		}
	}
	return t
}

// worktreeVerdict dit pourquoi garder un worktree, ou "" s'il peut partir.
func worktreeVerdict(ctx context.Context, repo string, e wtEntry, p *store.Preview, grace time.Duration, now time.Time) (string, string) {
	branch := strings.TrimPrefix(e.branch, "refs/heads/")
	switch {
	case e.main:
		return "", "worktree principal du dépôt"
	case e.prunable:
		return "", "dossier déjà supprimé"
	case e.locked:
		return "", "verrouillé (git worktree lock)"
	case e.detached || e.branch == "":
		return "", "HEAD détaché"
	}
	defs := defaultBranches(ctx, repo)
	if len(defs) == 0 {
		return "", "branche par défaut introuvable (ni origin/HEAD, ni main, ni master)"
	}
	for _, r := range defs {
		if r == e.branch {
			return "", "c'est la branche par défaut"
		}
	}
	merged := ""
	for _, r := range defs {
		if _, err := git(ctx, repo, "merge-base", "--is-ancestor", e.branch, r); err == nil {
			merged = strings.TrimPrefix(strings.TrimPrefix(r, "refs/heads/"), "refs/remotes/")
			break
		}
	}
	if merged == "" {
		return "", fmt.Sprintf("%s n'est pas fusionnée dans %s", branch, shortRefs(defs))
	}
	st, err := git(ctx, e.path, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return "", "état git illisible : " + err.Error()
	}
	if st != "" {
		return "", fmt.Sprintf("modifications non commitées (%d fichier(s))", len(strings.Split(st, "\n")))
	}
	if stash, err := git(ctx, repo, "stash", "list", "--format=%gs"); err == nil {
		for _, l := range strings.Split(stash, "\n") {
			if strings.HasPrefix(l, "WIP on "+branch+":") || strings.HasPrefix(l, "On "+branch+":") {
				return "", "un stash existe pour " + branch
			}
		}
	}
	if t := lastTouch(ctx, e.path, p); grace > 0 && now.Sub(t) < grace {
		return "", fmt.Sprintf("fusionnée et propre, mais touchée il y a %s (délai : %s)", ageFR(now.Sub(t)), ageFR(grace))
	}
	return fmt.Sprintf("%s fusionnée dans %s, aucune modification", branch, merged), ""
}

func shortRefs(refs []string) string {
	var s []string
	for _, r := range refs {
		s = append(s, strings.TrimPrefix(strings.TrimPrefix(r, "refs/heads/"), "refs/remotes/"))
	}
	return strings.Join(s, " ni ")
}

func ageFR(d time.Duration) string {
	switch {
	case d >= day:
		return fmt.Sprintf("%d j", int(d/day))
	case d >= time.Hour:
		return fmt.Sprintf("%d h", int(d/time.Hour))
	}
	return fmt.Sprintf("%d min", int(d/time.Minute))
}

func (d *Daemon) mergedWorktrees(ctx context.Context, list []*store.Preview, grace time.Duration, now time.Time) ([]worktree, []*api.CleanItem) {
	byPath := map[string]*store.Preview{}
	for _, p := range list {
		byPath[p.Path] = p
	}
	var remove []worktree
	var keep []*api.CleanItem
	for _, repo := range repos(ctx, list) {
		wts, err := listWorktrees(ctx, repo)
		if err != nil {
			keep = append(keep, &api.CleanItem{Kind: "worktree", Target: repo, Reason: err.Error()})
			continue
		}
		for _, e := range wts {
			if e.main || e.prunable {
				continue // ni l'un ni l'autre ne sont des worktrees à retirer : inutile de les lister
			}
			why, keepWhy := worktreeVerdict(ctx, repo, e, byPath[e.path], grace, now)
			if keepWhy != "" {
				keep = append(keep, &api.CleanItem{Kind: "worktree", Target: e.path, Reason: keepWhy})
				continue
			}
			remove = append(remove, worktree{repo: repo, path: e.path, branch: e.branch,
				item: &api.CleanItem{Kind: "worktree", Target: e.path, Reason: why, Size: dirSize(e.path)}})
		}
	}
	return remove, keep
}

// removeWorktree revérifie tout sous verrou, retire le worktree sans --force,
// puis la preview qui l'utilisait. La branche est gardée.
func (d *Daemon) removeWorktree(ctx context.Context, w worktree, grace time.Duration) error {
	unlock := d.lock(w.path)
	defer unlock()
	p, err := d.store.Get(w.path)
	if err != nil {
		p = nil
	}
	wts, err := listWorktrees(ctx, w.repo)
	if err != nil {
		return err
	}
	var cur *wtEntry
	for i := range wts {
		if wts[i].path == w.path {
			cur = &wts[i]
		}
	}
	if cur == nil {
		return errors.New("worktree introuvable")
	}
	if _, keep := worktreeVerdict(ctx, w.repo, *cur, p, grace, time.Now()); keep != "" {
		return errors.New("gardé finalement : " + keep)
	}
	if _, err := git(ctx, w.repo, "worktree", "remove", w.path); err != nil {
		return err
	}
	if p != nil {
		if err := d.remove(ctx, p); err != nil {
			return fmt.Errorf("worktree retiré, mais preview : %w", err)
		}
	}
	return nil
}

// ---- HTTP et tâche quotidienne ----

func (d *Daemon) clean(ctx context.Context, req api.Request) api.Response {
	pol := policyOf(d.conf)
	if req.GraceDays != nil {
		if *req.GraceDays < 0 {
			return errResp(errors.New("--grace : nombre de jours positif ou nul"))
		}
		pol.worktrees = time.Duration(*req.GraceDays) * day
	}
	// Le nettoyage peut durer : on ne le lie pas à la connexion du client.
	rep := d.cleanup(context.WithoutCancel(ctx), pol, req.Apply)
	ok := true
	for _, it := range rep.Remove {
		if it.Error != "" {
			ok = false
		}
	}
	return api.Response{OK: ok, Clean: rep}
}

// cleanLoop : 10 minutes après le démarrage, puis chaque jour.
func (d *Daemon) cleanLoop(ctx context.Context) {
	if d.conf.Cleanup == daemonconf.CleanupOff {
		return
	}
	wait := 10 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = day
		apply := d.conf.Cleanup == daemonconf.CleanupOn
		rep := d.cleanup(ctx, policyOf(d.conf), apply)
		if apply {
			log.Printf("nettoyage quotidien : %d élément(s), %s libérés", len(rep.Remove), humanSize(rep.Size))
			continue
		}
		log.Printf("simulation du nettoyage (cleanup: report) : %d élément(s), %s ; rien n'est supprimé", len(rep.Remove), humanSize(rep.Size))
		for _, it := range rep.Remove {
			log.Printf("  serait supprimé : %s %s (%s)", it.Kind, it.Target, it.Reason)
		}
	}
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f Go", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%d Mo", n>>20)
	case n >= 1<<10:
		return fmt.Sprintf("%d ko", n>>10)
	}
	return fmt.Sprintf("%d o", n)
}

// ---- captures de preview check ----

const checkKeep = 5

// oldChecks : au-delà des checkKeep dernières vérifications d'une preview, ou
// celles d'une preview qui n'existe plus.
func (d *Daemon) oldChecks(labels map[string]bool) []*api.CleanItem {
	var out []*api.CleanItem
	ents, err := os.ReadDir(d.checksDir)
	if err != nil {
		return nil
	}
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(d.checksDir, e.Name())
		if !labels[e.Name()] {
			out = append(out, &api.CleanItem{Kind: "check", Target: dir, Size: dirSize(dir), Reason: "captures d'une preview qui n'existe plus"})
			continue
		}
		runs, _ := os.ReadDir(dir)
		var ids []string
		for _, r := range runs {
			if r.IsDir() {
				ids = append(ids, r.Name())
			}
		}
		sort.Sort(sort.Reverse(sort.StringSlice(ids))) // identifiants horodatés : le plus récent d'abord
		for i, id := range ids {
			if i >= checkKeep {
				p := filepath.Join(dir, id)
				out = append(out, &api.CleanItem{Kind: "check", Target: p, Size: dirSize(p),
					Reason: fmt.Sprintf("au-delà des %d dernières vérifications", checkKeep)})
			}
		}
	}
	return out
}
