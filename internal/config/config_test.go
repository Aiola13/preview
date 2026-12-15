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
	for in, want := range cases {
		_, err := Parse([]byte(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q : erreur %v, attendu %q", in, err, want)
		}
	}
}
