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
	Share         *Share   `yaml:"share"`
}

// Share : la version figée ouverte au public par preview share. Elle tourne
// dans un conteneur, sans le env_file habituel, avec un dossier de données
// vide qui n'existe que pour ce partage.
type Share struct {
	Image   string            `yaml:"image"`
	Setup   string            `yaml:"setup"` // dépendances, données de test dans $PREVIEW_DATA_DIR
	Build   string            `yaml:"build"`
	Run     string            `yaml:"run"` // doit écouter sur 0.0.0.0:$PORT dans le conteneur
	Health  string            `yaml:"health"`
	Env     map[string]string `yaml:"env"`
	EnvFile string            `yaml:"env_file"`
	Memory  string            `yaml:"memory"`
	CPU     float64           `yaml:"cpu"`
	Timeout Duration          `yaml:"timeout"` // setup + build
}

// Check : réglages de preview check.
type Check struct {
	Paths  []string `yaml:"paths"`  // pages à ouvrir, "/" par défaut
	Ignore []string `yaml:"ignore"` // erreurs à ignorer : texte contenu dans le message ou l'URL
}

var (
	envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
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
	if sh := c.Share; sh != nil {
		sh.Memory = strings.ToUpper(strings.TrimSpace(sh.Memory))
		if sh.Memory == "" {
			sh.Memory = "1G"
		}
		if sh.CPU == 0 {
			sh.CPU = 1
		}
		if sh.Health == "" {
			sh.Health = c.Health
		}
		if sh.Timeout.Duration == 0 {
			sh.Timeout.Duration = 20 * time.Minute
		}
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
	if c.Share != nil {
		errs = append(errs, c.validateShare()...)
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, " ; "))
	}
	return nil
}

func (c *Config) validateShare() []string {
	sh := c.Share
	var errs []string
	if c.Type != TypeWeb {
		return []string{"share ne s'applique qu'aux projets web"}
	}
	if sh.Image == "" {
		errs = append(errs, "share.image est obligatoire (exemple : docker.io/library/node:22)")
	} else if !QualifiedImage(sh.Image) {
		errs = append(errs, fmt.Sprintf("share.image %q : donne le nom complet avec le registre", sh.Image))
	}
	run := strings.TrimSpace(sh.Run)
	switch {
	case run == "":
		errs = append(errs, "share.run est obligatoire")
	case strings.Join(strings.Fields(run), " ") == strings.Join(strings.Fields(c.Run), " "):
		errs = append(errs, "share.run est la commande de dev (run) : donne la commande de production")
	default:
		if why := DevServer(run); why != "" {
			errs = append(errs, fmt.Sprintf("share.run lance un serveur de dev (%s) : donne la commande de production", why))
		}
	}
	if !strings.HasPrefix(sh.Health, "/") {
		errs = append(errs, "share.health doit commencer par /")
	}
	if !memoryRe.MatchString(sh.Memory) {
		errs = append(errs, fmt.Sprintf("share.memory invalide %q (exemples : 512M, 2G)", sh.Memory))
	}
	if sh.CPU < 0.1 || sh.CPU > 64 {
		errs = append(errs, fmt.Sprintf("share.cpu invalide %g", sh.CPU))
	}
	if sh.EnvFile != "" {
		f := filepath.Clean(sh.EnvFile)
		switch {
		case filepath.IsAbs(sh.EnvFile):
			errs = append(errs, "share.env_file doit être un chemin relatif au projet")
		case isUsualEnv(f) || (c.EnvFile != "" && f == filepath.Clean(c.EnvFile)):
			errs = append(errs, fmt.Sprintf("share.env_file %q : jamais le .env habituel, crée un fichier propre au partage (exemple : .env.share)", sh.EnvFile))
		}
	}
	for k, v := range sh.Env {
		switch {
		case !envKeyRe.MatchString(k):
			errs = append(errs, fmt.Sprintf("share.env : nom invalide %q", k))
		case k == "PORT" || k == "PATH" || k == "HOME" || strings.HasPrefix(k, "PREVIEW_"):
			errs = append(errs, fmt.Sprintf("share.env : %s est fourni par preview", k))
		case k == "NODE_ENV" && v != "production":
			errs = append(errs, "share.env : NODE_ENV vaut production pour un partage")
		}
	}
	return errs
}

// isUsualEnv : les fichiers d'environnement de dev usuels, jamais utilisés
// pour un partage.
func isUsualEnv(f string) bool {
	switch filepath.ToSlash(f) {
	case ".env", ".env.local", ".env.development", ".env.development.local", ".env.dev":
		return true
	}
	return false
}

var devRes = []struct {
	re  *regexp.Regexp
	why string
}{
	{regexp.MustCompile(`(^|[\s;&|/])(next|nuxt|nuxi|astro|remix|svelte-kit|vinxi|wrangler)\s+dev\b`), "dev"},
	{regexp.MustCompile(`(^|[\s;&|])(npm|pnpm|yarn|bun)\s+(run\s+)?(dev|start:dev|serve|develop)\b`), "script dev"},
	{regexp.MustCompile(`(^|[\s;&|/])(nodemon|webpack-dev-server|ts-node-dev|tsx\s+watch)\b`), "rechargement"},
	{regexp.MustCompile(`(^|\s)--(watch|reload|hot|dev)\b`), "option de dev"},
	{regexp.MustCompile(`\bmanage\.py\s+runserver\b`), "runserver"},
	{regexp.MustCompile(`\bflask\s+(--debug\b|run\b.*--debug\b)|\bFLASK_DEBUG=1\b`), "flask debug"},
	{regexp.MustCompile(`(^|[\s;&|/])(ng|vue-cli-service|hugo|jekyll|gatsby)\s+(serve|server|develop)\b`), "serveur de dev"},
	{regexp.MustCompile(`\b(webpack|rspack)\s+serve\b`), "serveur de dev"},
	{regexp.MustCompile(`\bNODE_ENV=development\b`), "NODE_ENV=development"},
}

// DevServer dit si une commande lance un serveur de dev, et pourquoi.
// vite et parcel ne sont acceptés que suivis de build ou preview.
func DevServer(cmd string) string {
	for _, d := range devRes {
		if m := d.re.FindString(cmd); m != "" {
			return strings.TrimSpace(strings.TrimLeft(m, ";&|/ "))
		}
	}
	f := strings.FieldsFunc(cmd, func(r rune) bool { return r == ' ' || r == '\t' || r == ';' || r == '&' || r == '|' })
	for i, w := range f {
		base := w[strings.LastIndex(w, "/")+1:]
		if base != "vite" && base != "parcel" {
			continue
		}
		next := ""
		if i+1 < len(f) {
			next = f[i+1]
		}
		if next != "build" && next != "preview" {
			return strings.TrimSpace(base + " " + next)
		}
	}
	return ""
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
