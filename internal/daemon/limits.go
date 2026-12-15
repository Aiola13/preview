package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"preview/internal/daemonconf"
)

// previewSlice regroupe toutes les unités des previews (setup, run, build,
// check) sous des limites communes. SSH, WireGuard, le daemon et les agents
// restent en dehors : ils gardent toujours de quoi répondre.
const previewSlice = "preview.slice"

// setupSlice écrit ~/.config/systemd/user/preview.slice et applique les
// limites tout de suite, sans root.
func (d *Daemon) setupSlice(ctx context.Context, dc *daemonconf.Config) error {
	cpu := fmt.Sprintf("CPUQuota=%d%%", int(dc.CPUTotal*100+0.5))
	mem := "MemoryMax=" + dc.MemoryTotal
	tasks := fmt.Sprintf("TasksMax=%d", dc.TasksTotal)
	cfg, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(cfg, "systemd", "user")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	unit := fmt.Sprintf("# Écrit par preview daemon d'après %s : ne pas modifier ici.\n"+
		"[Unit]\nDescription=previews (limites communes)\n\n[Slice]\n%s\n%s\nMemorySwapMax=0\n%s\nCPUWeight=50\n",
		daemonconf.Path(), cpu, mem, tasks)
	if err := os.WriteFile(filepath.Join(dir, previewSlice), []byte(unit), 0o644); err != nil {
		return err
	}
	return d.run.SliceLimits(ctx, previewSlice, cpu, mem, "MemorySwapMax=0", tasks, "CPUWeight=50")
}

// cpuSample : dernier relevé du temps CPU d'une unité, pour en tirer un pourcentage.
type cpuSample struct {
	nsec int64
	at   time.Time
}

type cpuMeter struct {
	mu   sync.Mutex
	last map[string]cpuSample
}

// percent renvoie l'usage CPU (100 = un cœur) depuis le relevé précédent, si
// celui-ci date de 2 s à 5 min ; sinon -1. Le relevé courant est gardé.
func (m *cpuMeter) percent(unit string, nsec int64, now time.Time) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last == nil {
		m.last = map[string]cpuSample{}
	}
	prev, ok := m.last[unit]
	dt := now.Sub(prev.at)
	if ok && dt < 2*time.Second && nsec >= prev.nsec {
		// Trop proche : on garde l'ancien relevé pour mesurer sur un intervalle utile.
		return float64(nsec-prev.nsec) / float64(dt.Nanoseconds()) * 100
	}
	m.last[unit] = cpuSample{nsec, now}
	if !ok || dt > 5*time.Minute || nsec < prev.nsec {
		return -1
	}
	return float64(nsec-prev.nsec) / float64(dt.Nanoseconds()) * 100
}
