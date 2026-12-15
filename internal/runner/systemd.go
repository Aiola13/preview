// Package runner lance les commandes des previews dans des unités systemd
// utilisateur temporaires (systemd-run --user). Les unités survivent au daemon
// et leur arrêt tue tous les process enfants.
package runner

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Spec struct {
	Unit    string // nom complet, finit par .service
	Desc    string
	Dir     string   // dossier de travail
	Command string   // passée à /bin/sh -c, sauf si Argv est donné
	Argv    []string // commande exacte, sans shell
	Env     map[string]string
	EnvFile string        // chemin absolu, déjà vérifié
	Memory  string        // MemoryMax, par exemple 2G
	CPU     float64       // CPUQuota en cœurs, 0 pour aucun
	Slice   string        // tranche systemd commune (limites globales)
	LogPath string        // stdout et stderr y sont ajoutés
	Timeout time.Duration // RuntimeMaxSec, 0 pour aucun
}

func (s Spec) args(wait bool) []string {
	a := []string{"--user", "--quiet", "--unit=" + s.Unit, "--description=" + s.Desc,
		"--working-directory=" + s.Dir,
		"--property=MemoryMax=" + s.Memory,
		"--property=MemorySwapMax=0",
		"--property=OOMPolicy=stop",
		// Les previews passent après le reste du compte dev (agents, shell).
		"--property=CPUWeight=50",
		"--property=TimeoutStopSec=10",
		"--property=StandardOutput=append:" + s.LogPath,
		"--property=StandardError=append:" + s.LogPath,
	}
	if s.Slice != "" {
		a = append(a, "--slice="+s.Slice)
	}
	if s.CPU > 0 {
		a = append(a, fmt.Sprintf("--property=CPUQuota=%d%%", int(s.CPU*100+0.5)))
	}
	if s.EnvFile != "" {
		a = append(a, "--property=EnvironmentFile="+s.EnvFile)
	}
	if s.Timeout > 0 {
		a = append(a, fmt.Sprintf("--property=RuntimeMaxSec=%d", int(s.Timeout.Seconds())))
	}
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a = append(a, "--setenv="+k+"="+s.Env[k])
	}
	if wait {
		a = append(a, "--wait")
	}
	if len(s.Argv) > 0 {
		return append(append(a, "--"), s.Argv...)
	}
	return append(a, "--", "/bin/sh", "-c", s.Command)
}

type Runner struct{}

func systemctl(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// Start lance une unité de longue durée et rend la main tout de suite.
func (Runner) Start(ctx context.Context, s Spec) error {
	_, _ = systemctl(ctx, "reset-failed", s.Unit)
	out, err := exec.CommandContext(ctx, "systemd-run", s.args(false)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemd-run : %v : %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// RunWait lance une unité et attend sa fin. Si ctx est annulé, l'unité est arrêtée.
func (r Runner) RunWait(ctx context.Context, s Spec) error {
	_, _ = systemctl(ctx, "reset-failed", s.Unit)
	cmd := exec.Command("systemd-run", s.args(true)...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return nil
		}
		// L'unité en échec reste chargée : on lit la cause (code, mémoire, délai).
		st, serr := r.State(context.Background(), s.Unit)
		_, _ = systemctl(context.Background(), "reset-failed", s.Unit)
		if serr == nil && st.Result != "" && st.Result != "success" {
			return fmt.Errorf("%s", st.Describe())
		}
		if msg := strings.TrimSpace(out.String()); msg != "" {
			return fmt.Errorf("%v : %s", err, msg)
		}
		return err
	case <-ctx.Done():
		r.Stop(context.Background(), s.Unit)
		<-done
		return ctx.Err()
	}
}

// Stop arrête l'unité si elle existe et oublie son échec éventuel.
func (Runner) Stop(ctx context.Context, unit string) {
	_, _ = systemctl(ctx, "stop", unit)
	_, _ = systemctl(ctx, "reset-failed", unit)
}

type State struct {
	Load      string // loaded, not-found
	Active    string // active, activating, inactive, failed…
	Sub       string // running, exited, dead…
	Result    string // success, exit-code, oom-kill, timeout…
	ExitCode  int
	Memory    int64   // octets, -1 si inconnu
	MemoryMax int64   // octets, -1 si illimité
	CPUNSec   int64   // temps CPU consommé, -1 si inconnu
	CPUQuota  float64 // cœurs, 0 si illimité
	Since     time.Time
}

func (s State) Running() bool {
	return s.Active == "active" || s.Active == "activating" || s.Active == "reloading"
}

func (Runner) State(ctx context.Context, unit string) (State, error) {
	out, err := systemctl(ctx, "show", unit, "--property=LoadState,ActiveState,SubState,Result,ExecMainStatus,MemoryCurrent,MemoryMax,CPUUsageNSec,CPUQuotaPerSecUSec,ActiveEnterTimestampMonotonic,ActiveEnterTimestamp")
	st := State{Memory: -1, MemoryMax: -1, CPUNSec: -1}
	if err != nil {
		return st, fmt.Errorf("systemctl show %s : %v : %s", unit, err, out)
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), "=")
		switch k {
		case "LoadState":
			st.Load = v
		case "ActiveState":
			st.Active = v
		case "SubState":
			st.Sub = v
		case "Result":
			st.Result = v
		case "ExecMainStatus":
			st.ExitCode, _ = strconv.Atoi(v)
		case "MemoryCurrent":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				st.Memory = n
			}
		case "MemoryMax":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				st.MemoryMax = n
			}
		case "CPUUsageNSec":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				st.CPUNSec = n
			}
		case "CPUQuotaPerSecUSec":
			// « 2s » pour 2 cœurs, « 500ms » pour un demi, « infinity » sinon.
			if dur, err := time.ParseDuration(v); err == nil {
				st.CPUQuota = dur.Seconds()
			}
		case "ActiveEnterTimestamp":
			if t, err := time.Parse("Mon 2006-01-02 15:04:05 MST", v); err == nil {
				st.Since = t
			}
		}
	}
	return st, nil
}

// List renvoie les unités dont le nom commence par prefix, actives ou en échec.
func (Runner) List(ctx context.Context, prefix string) ([]string, error) {
	out, err := systemctl(ctx, "list-units", "--all", "--plain", "--no-legend", "--type=service", prefix+"*")
	if err != nil {
		return nil, fmt.Errorf("systemctl list-units : %v : %s", err, out)
	}
	var units []string
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 0 && strings.HasPrefix(f[0], prefix) {
			units = append(units, f[0])
		}
	}
	return units, nil
}

// Describe donne une phrase lisible sur la fin d'une unité.
func (s State) Describe() string {
	switch s.Result {
	case "oom-kill":
		return "arrêtée : limite de mémoire dépassée"
	case "timeout":
		return "arrêtée : délai dépassé"
	case "exit-code":
		return fmt.Sprintf("le process s'est arrêté avec le code %d", s.ExitCode)
	case "resources":
		return "systemd n'a pas pu lancer la commande (ressources)"
	case "signal", "core-dump":
		return "le process a été tué par un signal"
	}
	if s.Active == "inactive" {
		return "le process s'est arrêté"
	}
	return s.Active + "/" + s.Sub
}

// SliceLimits fixe les limites d'une tranche utilisateur, tout de suite et
// pour la suite (fichier écrit par l'appelant).
func (Runner) SliceLimits(ctx context.Context, slice string, props ...string) error {
	if out, err := systemctl(ctx, "daemon-reload"); err != nil {
		return fmt.Errorf("daemon-reload : %v : %s", err, out)
	}
	if out, err := systemctl(ctx, "start", slice); err != nil {
		return fmt.Errorf("start %s : %v : %s", slice, err, out)
	}
	args := append([]string{"set-property", "--runtime", slice}, props...)
	if out, err := systemctl(ctx, args...); err != nil {
		return fmt.Errorf("set-property %s : %v : %s", slice, err, out)
	}
	return nil
}
