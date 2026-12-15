// Package config lit et valide le fichier preview.yml d'un projet.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

const FileName = "preview.yml"

const (
	TypeWeb      = "web"
	TypeArtifact = "artifact"
)

// Duration accepte les écritures de Go : "90s", "20m", "2h".
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Value == "" || n.Value == "0" {
		d.Duration = 0
		return nil
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("ligne %d : durée invalide %q (exemples : 90s, 20m, 2h)", n.Line, n.Value)
	}
	d.Duration = v
	return nil
}

type Config struct {
	Name          string   `yaml:"name"`
	Type          string   `yaml:"type"`
	Setup         string   `yaml:"setup"`
	Run           string   `yaml:"run"`
	Health        string   `yaml:"health"`
	HealthTimeout Duration `yaml:"health_timeout"`
	EnvFile       string   `yaml:"env_file"`
	Memory        string   `yaml:"memory"`
	CPU           float64  `yaml:"cpu"` // cœurs, par exemple 2 ou 0.5
	IdleStop      Duration `yaml:"idle_stop"`
	Image         string   `yaml:"image"`
	Build         string   `yaml:"build"`
	Output        []string `yaml:"output"`
	Timeout       Duration `yaml:"timeout"`
	Check         Check    `yaml:"check"`
}

// Check : réglages de preview check.
type Check struct {
	Paths  []string `yaml:"paths"`  // pages à ouvrir, "/" par défaut
	Ignore []string `yaml:"ignore"` // erreurs à ignorer : texte contenu dans le message ou l'URL
}

var (
	memoryRe = regexp.MustCompile(`^[1-9][0-9]*[KMGT]?$`)
	imageRe  = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]*)(:[0-9]+)?/[a-z0-9][a-z0-9._/-]*(:[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?(@sha256:[a-f0-9]{64})?$`)
)

// DefaultCPU : 2 cœurs pour un serveur web, 4 pour une compilation.
func DefaultCPU(typ string) float64 {
	if typ == TypeArtifact {
		return 4
	}
	return 2
}

// QualifiedImage exige un registre explicite : Podman ne doit pas avoir à
// deviner où chercher une image au nom court.
func QualifiedImage(img string) bool {
	m := imageRe.FindStringSubmatch(img)
	if m == nil {
		return false
	}
	return m[1] == "localhost" || m[2] != "" || strings.Contains(m[1], ".")
}

// Load lit dir/preview.yml, applique les valeurs par défaut et valide.
func Load(dir string) (*Config, error) {
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("pas de %s dans %s : lance `preview init`", FileName, dir)
		}
		return nil, err
	}
	return Parse(data)
}

func Parse(data []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s : %w", FileName, err)
	}
	c.defaults()
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s : %w", FileName, err)
	}
	return &c, nil
}

func (c *Config) defaults() {
	c.Name = strings.TrimSpace(c.Name)
	c.Type = strings.TrimSpace(c.Type)
	c.Memory = strings.ToUpper(strings.TrimSpace(c.Memory))
	if c.Memory == "" {
		c.Memory = "1G"
	}
	if c.CPU == 0 {
		c.CPU = DefaultCPU(c.Type)
	}
	if c.Health == "" {
		c.Health = "/"
	}
	if c.HealthTimeout.Duration == 0 {
		c.HealthTimeout.Duration = 2 * time.Minute
	}
	if c.Timeout.Duration == 0 {
		c.Timeout.Duration = 20 * time.Minute
	}
}

func (c *Config) validate() error {
	var errs []string
	if c.Name == "" {
		errs = append(errs, "name est obligatoire")
	}
	switch c.Type {
	case TypeWeb:
		if strings.TrimSpace(c.Run) == "" {
			errs = append(errs, "run est obligatoire pour un projet web")
		}
		if !strings.HasPrefix(c.Health, "/") {
			errs = append(errs, "health doit commencer par / (exemple : /api/health)")
		}
	case TypeArtifact:
		if c.Image == "" {
			errs = append(errs, "image est obligatoire pour un projet artifact")
		} else if !QualifiedImage(c.Image) {
			errs = append(errs, fmt.Sprintf("image %q : donne le nom complet avec le registre (exemple : docker.io/library/rust:1)", c.Image))
		}
		if strings.TrimSpace(c.Build) == "" {
			errs = append(errs, "build est obligatoire pour un projet artifact")
		}
		if len(c.Output) == 0 {
			errs = append(errs, "output doit lister au moins un fichier")
		}
	case "":
		errs = append(errs, "type est obligatoire (web ou artifact)")
	default:
		errs = append(errs, fmt.Sprintf("type inconnu %q (web ou artifact)", c.Type))
	}
	if !memoryRe.MatchString(c.Memory) {
		errs = append(errs, fmt.Sprintf("memory invalide %q (exemples : 512M, 2G)", c.Memory))
	}
	for _, s := range c.Check.Paths {
		if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") {
			errs = append(errs, fmt.Sprintf("check.paths %q doit commencer par un seul /", s))
		}
	}
	if c.CPU < 0.1 || c.CPU > 64 {
		errs = append(errs, fmt.Sprintf("cpu invalide %g : nombre de cœurs entre 0.1 et 64 (exemples : 0.5, 2)", c.CPU))
	}
	if c.EnvFile != "" && filepath.IsAbs(c.EnvFile) {
		errs = append(errs, "env_file doit être un chemin relatif au projet")
	}
	for _, o := range c.Output {
		if o == "" || filepath.IsAbs(o) {
			errs = append(errs, fmt.Sprintf("output %q doit être un chemin relatif au projet", o))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, " ; "))
	}
	return nil
}

// Template renvoie un preview.yml à compléter.
func Template(name, typ string) string {
	if typ == TypeArtifact {
		return fmt.Sprintf(`# Projet compilé : la compilation tourne dans un conteneur Podman.
name: %s
type: artifact
image: docker.io/library/golang:1
build: go build -o bin/%s .
output:
  - bin/%s
memory: 4G
cpu: 4                # cœurs pour la compilation
timeout: 20m
`, name, name, name)
	}
	return fmt.Sprintf(`# Projet web. Variables fournies : PORT, PREVIEW_URL, PREVIEW_HOST, PREVIEW_ID.
# Le serveur doit écouter sur 127.0.0.1:$PORT.
name: %s
type: web
setup: pnpm install
run: pnpm dev --host 127.0.0.1 --port $PORT
health: /
# env_file: .env
memory: 2G
cpu: 2                # cœurs
idle_stop: 2h
`, name)
}
