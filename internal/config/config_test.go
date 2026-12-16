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

func TestShare(t *testing.T) {
	base := "name: app\ntype: web\nrun: pnpm dev --port $PORT\nenv_file: .env.preview\n"
	ok := base + "share:\n  image: docker.io/library/node:22\n  setup: pnpm install\n  build: pnpm build\n  run: node build/index.js\n  env:\n    DATABASE_URL: file:$PREVIEW_DATA_DIR/test.db\n  env_file: .env.share\n"
	c, err := Parse([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if c.Share.Memory != "1G" || c.Share.CPU != 1 || c.Share.Health != "/" || c.Share.Timeout.Duration == 0 {
		t.Fatalf("défauts : %+v", c.Share)
	}
	for name, tc := range map[string]struct{ yml, want string }{
		"sans run":        {base + "share:\n  image: docker.io/library/node:22\n", "share.run est obligatoire"},
		"sans image":      {base + "share:\n  run: node server.js\n", "share.image est obligatoire"},
		"image courte":    {base + "share:\n  image: node:22\n  run: node server.js\n", "nom complet"},
		"même run":        {base + "share:\n  image: docker.io/library/node:22\n  run: pnpm  dev --port $PORT\n", "commande de dev (run)"},
		"vite":            {base + "share:\n  image: docker.io/library/node:22\n  run: npx vite --host 0.0.0.0\n", "serveur de dev (vite --host)"},
		"next dev":        {base + "share:\n  image: docker.io/library/node:22\n  run: next dev -p $PORT\n", "serveur de dev (next dev)"},
		"npm run dev":     {base + "share:\n  image: docker.io/library/node:22\n  run: npm run dev\n", "serveur de dev"},
		"reload":          {base + "share:\n  image: docker.io/library/python:3\n  run: uvicorn app:app --reload\n", "serveur de dev (--reload)"},
		"runserver":       {base + "share:\n  image: docker.io/library/python:3\n  run: python manage.py runserver 0.0.0.0:$PORT\n", "runserver"},
		".env":            {base + "share:\n  image: docker.io/library/node:22\n  run: node s.js\n  env_file: ./.env\n", "jamais le .env habituel"},
		"env_file du dev": {base + "share:\n  image: docker.io/library/node:22\n  run: node s.js\n  env_file: .env.preview\n", "jamais le .env habituel"},
		"PORT":            {base + "share:\n  image: docker.io/library/node:22\n  run: node s.js\n  env:\n    PORT: \"80\"\n", "PORT est fourni"},
		"NODE_ENV":        {base + "share:\n  image: docker.io/library/node:22\n  run: node s.js\n  env:\n    NODE_ENV: development\n", "NODE_ENV vaut production"},
		"artifact":        {"name: a\ntype: artifact\nimage: docker.io/library/golang:1\nbuild: go build\noutput: [a]\nshare:\n  run: ./a\n", "projets web"},
	} {
		_, err := Parse([]byte(tc.yml))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s : attendu %q, obtenu %v", name, tc.want, err)
		}
	}
	for _, cmd := range []string{"node build/index.js", "vite preview --host 0.0.0.0 --port $PORT", "npx vite build && npx vite preview", "pnpm start", "gunicorn app:app -b 0.0.0.0:$PORT", "./server --listen :$PORT", "devserver-free"} {
		if why := DevServer(cmd); why != "" {
			t.Errorf("%q refusé à tort : %s", cmd, why)
		}
	}
}
