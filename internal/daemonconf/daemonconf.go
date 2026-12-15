// Package daemonconf lit la configuration du daemon :
// ~/.config/preview/config.yml. Sans fichier, le mode wireguard s'applique.
package daemonconf

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	ModeLocal     = "local"     // 127.0.0.1 seulement, pour le développement
	ModeWireGuard = "wireguard" // proxy intégré sur l'IP WireGuard, sous-domaines nip.io
	ModeDomain    = "domain"    // Caddy et *.dev.TONDOMAINE.com (étape 7)

	AddrHost = "host" // http://<id>.<base_domain>
	AddrPort = "port" // http://<listen_ip>:<port>, si le réseau bloque nip.io
)

type Config struct {
	Mode       string `yaml:"mode"`
	ListenIP   string `yaml:"listen_ip"`
	HTTPPort   int    `yaml:"http_port"`
	BaseDomain string `yaml:"base_domain"`
	Addressing string `yaml:"addressing"`
	AllowNet   string `yaml:"allow_net"` // seules ces adresses peuvent joindre le proxy
	UIPort     int    `yaml:"ui_port"`   // interface web, sur 127.0.0.1

	// Limites communes à toutes les previews (tranche preview.slice) : ce qui
	// reste sert à SSH, WireGuard, au daemon et aux agents.
	CPUTotal    float64 `yaml:"cpu_total"`    // cœurs
	MemoryTotal string  `yaml:"memory_total"` // par exemple 24G
	TasksTotal  int     `yaml:"tasks_total"`  // process et threads

	// Nettoyage quotidien : report (simulation, journal seulement), on, off.
	Cleanup              string `yaml:"cleanup"`
	CleanupBuildsDays    int    `yaml:"cleanup_builds_days"`    // builds plus vieux, sauf le dernier réussi
	CleanupImagesDays    int    `yaml:"cleanup_images_days"`    // images inutilisées depuis
	CleanupWorktreesDays int    `yaml:"cleanup_worktrees_days"` // worktrees fusionnés et propres, intouchés depuis
}

const (
	CleanupReport = "report"
	CleanupOn     = "on"
	CleanupOff    = "off"
)

func Path() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "preview", "config.yml")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "preview", "config.yml")
}

// PasswordPath : empreinte bcrypt du mot de passe de l'interface, à côté de config.yml.
func PasswordPath() string { return filepath.Join(filepath.Dir(Path()), "ui-password") }

// UIURL renvoie l'adresse publique de l'interface web.
func (c *Config) UIURL() string {
	switch {
	case c.Mode == ModeLocal:
		return fmt.Sprintf("http://127.0.0.1:%d", c.UIPort)
	case c.Addressing == AddrPort:
		return fmt.Sprintf("http://%s:%d", c.ListenIP, c.UIPort)
	case c.HTTPPort != 80:
		return fmt.Sprintf("http://dev.%s:%d", c.BaseDomain, c.HTTPPort)
	}
	return "http://dev." + c.BaseDomain
}

func Load() (*Config, error) {
	c := &Config{}
	data, err := os.ReadFile(Path())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		dec := yaml.NewDecoder(bytes.NewReader(data))
		dec.KnownFields(true)
		if err := dec.Decode(c); err != nil && err.Error() != "EOF" {
			return nil, fmt.Errorf("%s : %w", Path(), err)
		}
	}
	if err := c.defaults(); err != nil {
		return nil, fmt.Errorf("%s : %w", Path(), err)
	}
	return c, nil
}

func (c *Config) defaults() error {
	if c.Mode == "" {
		c.Mode = ModeWireGuard
	}
	if c.ListenIP == "" {
		c.ListenIP = "10.77.0.1"
	}
	if c.HTTPPort == 0 {
		c.HTTPPort = 80
	}
	if c.BaseDomain == "" {
		c.BaseDomain = strings.ReplaceAll(c.ListenIP, ".", "-") + ".nip.io"
	}
	c.BaseDomain = strings.ToLower(strings.TrimSuffix(c.BaseDomain, "."))
	if c.Addressing == "" {
		c.Addressing = AddrHost
	}
	if c.UIPort == 0 {
		c.UIPort = 4000
	}
	if c.UIPort < 1024 || (c.UIPort >= 4100 && c.UIPort <= 4999) {
		return fmt.Errorf("ui_port %d : choisis un port au-dessus de 1024, hors de 4100-4999 (previews)", c.UIPort)
	}
	if c.AllowNet == "" {
		c.AllowNet = "10.77.0.0/24"
	}
	ncpu := float64(runtime.NumCPU())
	if c.CPUTotal == 0 {
		c.CPUTotal = max(1, ncpu-2)
	}
	if c.CPUTotal < 0.5 || c.CPUTotal > ncpu {
		return fmt.Errorf("cpu_total %g : entre 0.5 et %g (cœurs de la machine)", c.CPUTotal, ncpu)
	}
	if c.MemoryTotal == "" {
		c.MemoryTotal = "24G"
	}
	c.MemoryTotal = strings.ToUpper(strings.TrimSpace(c.MemoryTotal))
	if !regexp.MustCompile(`^[1-9][0-9]*[MGT]$`).MatchString(c.MemoryTotal) {
		return fmt.Errorf("memory_total invalide %q (exemple : 24G)", c.MemoryTotal)
	}
	if c.TasksTotal == 0 {
		c.TasksTotal = 8192
	}
	if c.TasksTotal < 256 {
		return fmt.Errorf("tasks_total %d : 256 au moins", c.TasksTotal)
	}
	if c.Cleanup == "" {
		c.Cleanup = CleanupReport
	}
	if c.Cleanup != CleanupReport && c.Cleanup != CleanupOn && c.Cleanup != CleanupOff {
		return fmt.Errorf("cleanup inconnu %q (report, on ou off)", c.Cleanup)
	}
	for _, d := range []struct {
		v    *int
		def  int
		name string
	}{{&c.CleanupBuildsDays, 14, "cleanup_builds_days"}, {&c.CleanupImagesDays, 30, "cleanup_images_days"}, {&c.CleanupWorktreesDays, 7, "cleanup_worktrees_days"}} {
		if *d.v == 0 {
			*d.v = d.def
		}
		if *d.v < 1 {
			return fmt.Errorf("%s %d : 1 jour au moins", d.name, *d.v)
		}
	}
	switch c.Mode {
	case ModeLocal, ModeWireGuard:
	case ModeDomain:
		return errors.New("le mode domain arrive à l'étape 7")
	default:
		return fmt.Errorf("mode inconnu %q (local, wireguard ou domain)", c.Mode)
	}
	if ip := net.ParseIP(c.ListenIP); ip == nil || ip.IsUnspecified() {
		return fmt.Errorf("listen_ip invalide %q : donne une adresse précise, jamais 0.0.0.0", c.ListenIP)
	}
	if c.Addressing != AddrHost && c.Addressing != AddrPort {
		return fmt.Errorf("addressing inconnu %q (host ou port)", c.Addressing)
	}
	if _, _, err := net.ParseCIDR(c.AllowNet); err != nil {
		return fmt.Errorf("allow_net invalide : %w", err)
	}
	return nil
}
