package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"preview/internal/api"
	"preview/internal/config"
	"preview/internal/names"
	"preview/internal/pathutil"
	"preview/internal/runner"
	"preview/internal/store"
)

const (
	buildPrefix = "preview_build-" // preview_build-<label>.service
	keepBuilds  = 5                // builds réussis gardés par worktree
)

func buildUnit(p *store.Preview) string     { return buildPrefix + p.Label + ".service" }
func containerName(p *store.Preview) string { return "preview-build-" + p.Label }

func buildID(t time.Time) string {
	return fmt.Sprintf("%s-%03d", t.Format("20060102-150405"), t.Nanosecond()/1e6)
}

func (d *Daemon) buildDir(p *store.Preview, id string) string {
	return filepath.Join(d.buildsDir, p.Label, id)
}

// commitOf renvoie le commit court du worktree, suivi de -dirty s'il a des modifications.
func commitOf(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return "-"
	}
	c := strings.TrimSpace(string(out))
	if st, err := exec.Command("git", "-C", dir, "status", "--porcelain", "--untracked-files=no").Output(); err == nil && len(strings.TrimSpace(string(st))) > 0 {
		c += "-dirty"
	}
	return c
}

// gitCommonDir renvoie le dossier .git partagé quand il est hors du worktree
// (cas d'un git worktree), pour le monter en lecture seule dans le conteneur.
func gitCommonDir(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return ""
	}
	common := filepath.Clean(strings.TrimSpace(string(out)))
	if rel, err := filepath.Rel(dir, common); err == nil && !strings.HasPrefix(rel, "..") {
		return "" // déjà dans le worktree
	}
	return common
}

// podmanArgv construit la commande du build. Le worktree est monté à son
// propre chemin : les messages d'erreur ont les mêmes chemins que sur le VPS,
// et les liens git d'un worktree restent valides.
func (d *Daemon) podmanArgv(p *store.Preview, cfg *config.Config, envFile string) ([]string, error) {
	cache := filepath.Join(d.cacheDir, names.Label(p.Project))
	mounts := map[string]string{
		"cargo-registry": "/usr/local/cargo/registry",
		"go-mod":         "/go/pkg/mod",
		"root-cache":     "/root/.cache",
	}
	argv := []string{"podman", "run", "--rm", "--replace", "--name", containerName(p),
		// Le conteneur reste dans le cgroup de l'unité : MemoryMax s'applique
		// et l'arrêt de l'unité tue le conteneur.
		"--cgroups=split",
		"--pull=missing", "--init",
		"--security-opt=no-new-privileges",
		"--volume", p.Path + ":" + p.Path, "--workdir", p.Path,
	}
	if common := gitCommonDir(p.Path); common != "" {
		argv = append(argv, "--volume", common+":"+common+":ro")
	}
	for _, name := range []string{"cargo-registry", "go-mod", "root-cache"} {
		host := filepath.Join(cache, name)
		if err := os.MkdirAll(host, 0o700); err != nil {
			return nil, err
		}
		argv = append(argv, "--volume", host+":"+mounts[name])
	}
	for k, v := range d.env(p) {
		if k != "PATH" {
			argv = append(argv, "--env", k+"="+v)
		}
	}
	if envFile != "" {
		argv = append(argv, "--env-file", envFile)
	}
	return append(argv, cfg.Image, "/bin/sh", "-c", cfg.Build), nil
}

// build compile dans un conteneur, puis copie les fichiers output hors du
// worktree, dans le dossier des builds.
func (d *Daemon) build(ctx context.Context, p *store.Preview, cfg *config.Config, title string) (*store.Build, error) {
	d.run.Stop(ctx, buildUnit(p))
	d.newLog(p, title)
	p.Desired, p.State, p.LastError, p.LastActivity = "stopped", "building", "", time.Now()
	if err := d.store.Save(p); err != nil {
		return nil, err
	}
	b := &store.Build{
		ID: buildID(time.Now()), Path: p.Path, Label: p.Label,
		Commit: commitOf(p.Path), StartedAt: time.Now(),
	}
	finish := func(err error) (*store.Build, error) {
		b.Duration = time.Since(b.StartedAt).Round(time.Millisecond)
		if err != nil {
			b.Status, b.Error = "failed", err.Error()
			_ = os.RemoveAll(d.buildDir(p, b.ID))
			_ = d.store.AddBuild(b)
			d.prune(p)
			return b, d.fail(p, err)
		}
		b.Status = "ok"
		if err := d.store.AddBuild(b); err != nil {
			return b, d.fail(p, err)
		}
		d.prune(p)
		p.State = "built"
		d.logLine(p, "build réussi en %s : %d fichier(s), %d octets", b.Duration, len(b.Files), b.Size)
		return b, d.store.Save(p)
	}

	envFile := ""
	if cfg.EnvFile != "" {
		f, err := pathutil.Within(p.Path, cfg.EnvFile)
		if err != nil {
			return finish(fmt.Errorf("env_file : %w", err))
		}
		envFile = f
	}
	argv, err := d.podmanArgv(p, cfg, envFile)
	if err != nil {
		return finish(err)
	}
	d.logLine(p, "build : %s (image %s, commit %s)", cfg.Build, cfg.Image, b.Commit)
	_ = d.store.UseImage(cfg.Image, time.Now())
	err = d.run.RunWait(ctx, runner.Spec{
		Unit: buildUnit(p), Desc: "preview " + p.Label + " : build", Dir: p.Path, Argv: argv,
		Memory: cfg.Memory, CPU: cfg.CPU, Slice: previewSlice, LogPath: d.logPath(p), Timeout: cfg.Timeout.Duration,
	})
	if err != nil {
		d.removeContainer(p)
		if errors.Is(err, context.Canceled) {
			return finish(errors.New("build annulé"))
		}
		return finish(fmt.Errorf("build a échoué : %v", err))
	}
	files, size, err := d.collect(p, cfg, d.buildDir(p, b.ID))
	if err != nil {
		return finish(err)
	}
	b.Files, b.Size = files, size
	return finish(nil)
}

// removeContainer retire le conteneur d'un build tué (délai, mémoire,
// annulation) : le nettoyage de Podman meurt avec l'unité. Le premier rm
// marque le conteneur comme arrêté, le second le retire.
func (d *Daemon) removeContainer(p *store.Preview) {
	for i := 0; i < 2; i++ {
		cmd := exec.Command("podman", "rm", "--force", "--ignore", "--time", "0", containerName(p))
		cmd.Dir = d.cacheDir
		if cmd.Run() == nil {
			return
		}
	}
}

// collect copie les fichiers output. Chaque chemin doit rester dans le
// worktree, liens symboliques compris, et désigner un fichier ordinaire.
func (d *Daemon) collect(p *store.Preview, cfg *config.Config, dest string) ([]store.BuildFile, int64, error) {
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return nil, 0, err
	}
	var files []store.BuildFile
	var total int64
	seen := map[string]bool{}
	for _, o := range cfg.Output {
		real, err := pathutil.Within(p.Path, o)
		if err != nil {
			return nil, 0, fmt.Errorf("output : %w", err)
		}
		name := filepath.Base(real)
		if seen[name] {
			name = strings.ReplaceAll(filepath.ToSlash(filepath.Clean(o)), "/", "_")
		}
		seen[name] = true
		f, err := copyRegular(real, filepath.Join(dest, name))
		if err != nil {
			return nil, 0, fmt.Errorf("output %s : %w", o, err)
		}
		f.Name = name
		files = append(files, f)
		total += f.Size
	}
	return files, total, nil
}

func copyRegular(src, dst string) (store.BuildFile, error) {
	var bf store.BuildFile
	in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return bf, err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return bf, err
	}
	if !fi.Mode().IsRegular() {
		return bf, errors.New("ce n'est pas un fichier ordinaire")
	}
	mode := os.FileMode(0o644)
	if fi.Mode()&0o111 != 0 {
		mode = 0o755
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
	if err != nil {
		return bf, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return bf, err
	}
	return store.BuildFile{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// prune garde les keepBuilds derniers builds réussis et le dernier échec.
func (d *Daemon) prune(p *store.Preview) {
	bs, err := d.store.Builds(p.Path)
	if err != nil {
		return
	}
	ok, failed := 0, 0
	for _, b := range bs {
		keep := false
		if b.Status == "ok" {
			ok++
			keep = ok <= keepBuilds
		} else {
			failed++
			keep = failed == 1
		}
		if !keep {
			_ = os.RemoveAll(d.buildDir(p, b.ID))
			_ = d.store.DeleteBuild(b.ID)
		}
	}
}

func (d *Daemon) buildViews(p *store.Preview) []*api.Build {
	bs, err := d.store.Builds(p.Path)
	if err != nil {
		return nil
	}
	out := []*api.Build{}
	for _, b := range bs {
		v := &api.Build{ID: b.ID, Commit: b.Commit, Status: b.Status, StartedAt: b.StartedAt,
			DurationMS: b.Duration.Milliseconds(), Size: b.Size, Error: b.Error}
		for _, f := range b.Files {
			v.Files = append(v.Files, &api.BuildFile{Name: f.Name, Size: f.Size, SHA256: f.SHA256,
				Local: filepath.Join(d.buildDir(p, b.ID), f.Name)})
		}
		out = append(out, v)
	}
	return out
}
