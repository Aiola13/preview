package daemon

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"time"

	"preview/internal/config"
	"preview/internal/store"
)

const (
	janitorEvery = time.Minute
	pruneEvery   = 24 * time.Hour
)

// janitor tourne en fond : il supprime les previews dont le worktree a
// disparu, arrête les previews web inactives depuis idle_stop, et retire une
// fois par jour les images Podman qui ne servent plus.
func (d *Daemon) janitor(ctx context.Context) {
	t := time.NewTicker(janitorEvery)
	defer t.Stop()
	lastPrune := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		d.collectGone(ctx)
		d.stopIdle(ctx)
		d.sampleCPU(ctx)
		if time.Since(lastPrune) > pruneEvery {
			lastPrune = time.Now()
			d.pruneImages()
		}
	}
}

// collectGone supprime les previews dont le dossier n'existe plus : port,
// route, process, journaux et builds sont libérés. Contrairement à
// `preview gc`, il ne touche pas aux unités inconnues, pour ne pas gêner un
// `preview up` en cours.
func (d *Daemon) collectGone(ctx context.Context) {
	list, err := d.store.List()
	if err != nil {
		return
	}
	for _, p := range list {
		if _, err := os.Stat(p.Path); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		unlock := d.lock(p.Path)
		// Relire sous verrou : la preview a pu changer entre-temps.
		if cur, err := d.store.Get(p.Path); err == nil {
			if _, err := os.Stat(cur.Path); errors.Is(err, os.ErrNotExist) {
				if err := d.remove(ctx, cur); err != nil {
					log.Printf("nettoyage de %s : %v", cur.Label, err)
				} else {
					log.Printf("nettoyage : %s supprimée, son worktree %s a disparu", cur.Label, cur.Path)
				}
			}
		}
		unlock()
	}
}

// lastActivity tient compte des requêtes pas encore écrites en base.
func (d *Daemon) lastActivity(p *store.Preview) time.Time {
	t := p.LastActivity
	if v, ok := d.activity.Load(p.Label); ok {
		if mt := v.(time.Time); mt.After(t) {
			t = mt
		}
	}
	return t
}

// stopIdle arrête les previews web sans requête ni relance depuis idle_stop.
// Elles gardent leur port et leur adresse : `preview up` ou le bouton
// Démarrer de l'interface les relancent.
func (d *Daemon) stopIdle(ctx context.Context) {
	list, err := d.store.List()
	if err != nil {
		return
	}
	for _, p := range list {
		if p.Type != config.TypeWeb || p.Desired != "running" || p.State != "running" {
			continue
		}
		cfg, err := config.Load(p.Path)
		if err != nil || cfg.IdleStop.Duration <= 0 {
			continue
		}
		idle := time.Since(d.lastActivity(p))
		if idle < cfg.IdleStop.Duration {
			continue
		}
		unlock := d.lock(p.Path)
		if cur, err := d.store.Get(p.Path); err == nil && cur.State == "running" && time.Since(d.lastActivity(cur)) >= cfg.IdleStop.Duration {
			d.stopPreview(ctx, cur, "arrêtée après "+cfg.IdleStop.Duration.String()+" sans activité")
			log.Printf("inactivité : %s arrêtée", cur.Label)
		}
		unlock()
	}
}

// stopPreview arrête les process sans oublier la preview. L'appelant tient le verrou.
func (d *Daemon) stopPreview(ctx context.Context, p *store.Preview, reason string) error {
	d.run.Stop(ctx, runUnit(p))
	d.run.Stop(ctx, setupUnit(p))
	d.run.Stop(ctx, buildUnit(p))
	if p.Type == config.TypeArtifact {
		d.removeContainer(p)
	}
	if p.State != "built" {
		p.State = "stopped"
	}
	p.Desired = "stopped"
	p.LastError = ""
	d.logLine(p, "%s", reason)
	return d.store.Save(p)
}

// pruneImages retire les images Podman sans étiquette (anciennes versions).
func (d *Daemon) pruneImages() {
	cmd := exec.Command("podman", "image", "prune", "--force")
	cmd.Dir = d.cacheDir
	if out, err := cmd.CombinedOutput(); err != nil {
		log.Printf("podman image prune : %v : %s", err, out)
	}
}

// sampleCPU relève le temps CPU des previews web en marche, pour que
// `preview ls` affiche un pourcentage même au premier appel.
func (d *Daemon) sampleCPU(ctx context.Context) {
	list, err := d.store.List()
	if err != nil {
		return
	}
	for _, p := range list {
		if p.Type == config.TypeWeb && p.State == "running" {
			d.view(ctx, p)
		}
	}
}
