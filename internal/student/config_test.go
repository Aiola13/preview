package student

import (
	"strings"
	"testing"
	"time"
)

var lim = Limits{Images: []string{"docker.io/library/node:22", "docker.io/library/python:3.13"}, Memory: "1G", CPU: 1, Timeout: 20 * time.Minute}

func TestParse(t *testing.T) {
	c, err := Parse([]byte("image: node:22\nsetup: npm install\nrun: node server.js\nenv:\n  A: b\n"), lim)
	if err != nil {
		t.Fatal(err)
	}
	sh := c.Share
	if sh.Image != "docker.io/library/node:22" || sh.Memory != "1G" || sh.CPU != 1 || sh.Health != "/" || sh.Env["A"] != "b" {
		t.Fatalf("%+v", sh)
	}
	// Les limites ne viennent jamais du projet.
	if _, err := Parse([]byte("image: node:22\nrun: x\nmemory: 30G\n"), lim); err == nil {
		t.Fatal("memory accepté dans le projet")
	}
	for in, want := range map[string]string{
		"run: x\n":                                    "image est obligatoire",
		"image: alpine:3\nrun: x\n":                   "non autorisée",
		"image: docker.io/library/node:22\n":          "run est obligatoire",
		"image: evil.io/library/node:22\nrun: x\n":    "non autorisée",
		"image: node:22\nrun: x\nhealth: x\n":         "health",
		"image: node:22\nrun: x\nenv:\n  PORT: '1'\n": "fourni par preview",
		"image: node:22\nrun: x\nenv:\n  'a b': c\n":  "invalide",
		"image: node:22\nrun: x\nimgae: y\n":          "imgae",
	} {
		_, err := Parse([]byte(in), lim)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q : %v (attendu %q)", in, err, want)
		}
	}
}

func TestImage(t *testing.T) {
	for in, want := range map[string]string{
		"node:22":                   "docker.io/library/node:22",
		"library/node:22":           "docker.io/library/node:22",
		"docker.io/library/node:22": "docker.io/library/node:22",
	} {
		if got, ok := Image(in, lim.Images); got != want || !ok {
			t.Errorf("%s : %s %v", in, got, ok)
		}
	}
	if _, ok := Image("node:latest", lim.Images); ok {
		t.Error("node:latest accepté")
	}
}

func TestValidProject(t *testing.T) {
	for _, s := range []string{"site", "tp-1", "a"} {
		if !ValidProject(s) {
			t.Errorf("%s refusé", s)
		}
	}
	for _, s := range []string{"", "..", "../x", "Site", "-a", "a/b", "a.git", strings.Repeat("a", 41)} {
		if ValidProject(s) {
			t.Errorf("%q accepté", s)
		}
	}
}
