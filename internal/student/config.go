// Package student : les previews d'étudiants. Un étudiant (un accès
// WireGuard) pousse un projet par git sur le proxy ; chaque branche devient
// une preview, construite et lancée dans un conteneur Podman au réseau
// verrouillé (voir internal/share et internal/sandbox). Son code ne tourne
// jamais hors de ce conteneur.
package student

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"preview/internal/config"
)

// File : le preview.yml d'un projet d'étudiant, à la racine du dépôt.
//
//	image: node:22                 # une des images autorisées
//	setup: npm install             # facultatif
//	build: npm run build           # facultatif
//	run: node server.js            # écoute sur 0.0.0.0:$PORT (8080)
//	health: /                      # facultatif
//	env:                           # facultatif
//	  CLE: valeur
type File struct {
	Name   string            `yaml:"name"`
	Image  string            `yaml:"image"`
	Setup  string            `yaml:"setup"`
	Build  string            `yaml:"build"`
	Run    string            `yaml:"run"`
	Health string            `yaml:"health"`
	Env    map[string]string `yaml:"env"`
}

// Limits : imposées par l'administrateur, jamais par le projet.
type Limits struct {
	Images  []string
	Memory  string
	CPU     float64
	Timeout time.Duration // setup + build
}

var (
	envKeyRe  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	projectRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
)

// ValidProject : nom de dépôt accepté (le .git en moins).
func ValidProject(s string) bool { return projectRe.MatchString(s) }

// Image rend le nom complet d'une image écrite en court (node:22 devient
// docker.io/library/node:22) et dit si elle est autorisée.
func Image(img string, allowed []string) (string, bool) {
	img = strings.TrimSpace(img)
	full := img
	if !strings.Contains(img, "/") {
		full = "docker.io/library/" + img
	} else if first, _, _ := strings.Cut(img, "/"); !strings.ContainsAny(first, ".:") {
		full = "docker.io/" + img
	}
	return full, slices.Contains(allowed, full)
}

// Load lit preview.yml dans la version figée et rend la configuration du
// conteneur, aux limites de l'administrateur.
func Load(dir string, lim Limits) (*config.Config, error) {
	data, err := os.ReadFile(filepath.Join(dir, config.FileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("pas de %s à la racine du projet : ajoute-le, commite et pousse à nouveau", config.FileName)
		}
		return nil, err
	}
	return Parse(data, lim)
}

// Parse vérifie preview.yml. Les champs inconnus sont refusés : une faute de
// frappe ne passe pas en silence.
func Parse(data []byte, lim Limits) (*config.Config, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s : %w", config.FileName, err)
	}
	var errs []string
	img, ok := Image(f.Image, lim.Images)
	switch {
	case strings.TrimSpace(f.Image) == "":
		errs = append(errs, "image est obligatoire (images autorisées : "+strings.Join(short(lim.Images), ", ")+")")
	case !ok:
		errs = append(errs, fmt.Sprintf("image %q non autorisée (images autorisées : %s)", f.Image, strings.Join(short(lim.Images), ", ")))
	}
	if strings.TrimSpace(f.Run) == "" {
		errs = append(errs, "run est obligatoire : la commande qui lance l'application, sur 0.0.0.0:$PORT")
	}
	health := strings.TrimSpace(f.Health)
	if health == "" {
		health = "/"
	}
	if !strings.HasPrefix(health, "/") || strings.HasPrefix(health, "//") {
		errs = append(errs, "health doit commencer par un seul / (exemple : /api/health)")
	}
	for k, v := range f.Env {
		switch {
		case !envKeyRe.MatchString(k):
			errs = append(errs, fmt.Sprintf("env : nom de variable invalide %q", k))
		case k == "PORT" || k == "PATH" || k == "HOME" || strings.HasPrefix(k, "PREVIEW_"):
			errs = append(errs, fmt.Sprintf("env : %s est fourni par preview", k))
		case strings.ContainsAny(v, "\n\r\x00"):
			errs = append(errs, fmt.Sprintf("env : %s, une valeur sur une seule ligne", k))
		}
	}
	if len(f.Env) > 64 {
		errs = append(errs, "env : 64 variables au plus")
	}
	for _, c := range []string{f.Setup, f.Build, f.Run} {
		if len(c) > 4096 {
			errs = append(errs, "commande trop longue (4096 caractères au plus)")
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s : %s", config.FileName, strings.Join(errs, " ; "))
	}
	return &config.Config{
		Name: f.Name, Type: config.TypeWeb, Run: f.Run, Health: health,
		HealthTimeout: config.Duration{Duration: 2 * time.Minute},
		Share: &config.Share{Image: img, Setup: f.Setup, Build: f.Build, Run: f.Run, Health: health,
			Env: f.Env, Memory: lim.Memory, CPU: lim.CPU, Timeout: config.Duration{Duration: lim.Timeout}},
	}, nil
}

// short : node:22 plutôt que docker.io/library/node:22, pour les messages.
func short(images []string) []string {
	out := make([]string, len(images))
	for i, im := range images {
		out[i] = strings.TrimPrefix(im, "docker.io/library/")
	}
	return out
}

// Short est l'écriture courte d'une image, telle qu'un étudiant la tape.
func Short(images []string) []string { return short(images) }
