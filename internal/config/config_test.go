package config

import (
	"strings"
	"testing"
	"time"
)

func TestParseWeb(t *testing.T) {
	c, err := Parse([]byte(Template("monapp", TypeWeb)))
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "monapp" || c.Type != TypeWeb || c.Memory != "2G" || c.IdleStop.Duration != 2*time.Hour || c.Health != "/" {
		t.Errorf("config inattendue : %+v", c)
	}
	if c.HealthTimeout.Duration != 2*time.Minute {
		t.Errorf("health_timeout par défaut : %v", c.HealthTimeout)
	}
}

func TestParseArtifact(t *testing.T) {
	c, err := Parse([]byte(Template("moncli", TypeArtifact)))
	if err != nil {
		t.Fatal(err)
	}
	if c.Timeout.Duration != 20*time.Minute || len(c.Output) != 1 {
		t.Errorf("config inattendue : %+v", c)
	}
}

func TestErrors(t *testing.T) {
	cases := map[string]string{
		"name: a\ntype: web\n":                          "run est obligatoire",
		"name: a\ntype: job\n":                          "type inconnu",
		"name: a\ntype: web\nrun: x\nmemory: lots\n":    "memory invalide",
		"name: a\ntype: web\nrun: x\nhealth: api\n":     "health doit commencer",
		"name: a\ntype: web\nrun: x\nidle_stop: 2j\n":   "durée invalide",
		"name: a\ntype: web\nrun: x\nport: 3000\n":      "field port not found",
		"name: a\ntype: web\nrun: x\nenv_file: /e\n":    "env_file doit être",
		"name: a\ntype: artifact\nimage: i\nbuild: b\n": "output doit lister",
	}
	cases["name: a\ntype: artifact\nimage: rust:1\nbuild: b\noutput: [x]\n"] = "nom complet"
	cases["name: a\ntype: artifact\nimage: --privileged.x/y\nbuild: b\noutput: [x]\n"] = "nom complet"
	for in, want := range cases {
		_, err := Parse([]byte(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q : erreur %v, attendu %q", in, err, want)
		}
	}
}

func TestQualifiedImage(t *testing.T) {
	ok := []string{"docker.io/library/rust:1", "ghcr.io/a/b:v1.2", "localhost/img", "registry:5000/x", "docker.io/library/golang@sha256:" + strings.Repeat("a", 64)}
	bad := []string{"rust:1", "library/rust", "-x.io/y", "docker.io/Library/rust", "docker.io/a b", ""}
	for _, i := range ok {
		if !QualifiedImage(i) {
			t.Errorf("%s refusée", i)
		}
	}
	for _, i := range bad {
		if QualifiedImage(i) {
			t.Errorf("%s acceptée", i)
		}
	}
}

func TestCPU(t *testing.T) {
	c, err := Parse([]byte("name: a\ntype: web\nrun: x\n"))
	if err != nil || c.CPU != 2 {
		t.Fatalf("web par défaut : %v %v", c, err)
	}
	c, err = Parse([]byte("name: a\ntype: artifact\nimage: docker.io/library/rust:1\nbuild: x\noutput: [a]\n"))
	if err != nil || c.CPU != 4 {
		t.Fatalf("artifact par défaut : %v %v", c, err)
	}
	if c, err := Parse([]byte("name: a\ntype: web\nrun: x\ncpu: 0.5\n")); err != nil || c.CPU != 0.5 {
		t.Fatalf("0.5 : %v %v", c, err)
	}
	for _, bad := range []string{"cpu: -1", "cpu: 0.01", "cpu: 100", "cpu: deux"} {
		if _, err := Parse([]byte("name: a\ntype: web\nrun: x\n" + bad + "\n")); err == nil {
			t.Errorf("%s accepté", bad)
		}
	}
}
