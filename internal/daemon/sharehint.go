package daemon

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"preview/internal/config"
)

// Ce que l'interface doit savoir avant d'ouvrir le dialogue Partager : le
// projet est-il partageable, et sinon, que faut-il ajouter à preview.yml.
type shareReadiness struct {
	State   string // ok, missing, uncommitted, invalid
	Hint    string
	Example string // section share à copier, quand elle manque
}

type readyCache struct {
	mu sync.Mutex
	m  map[string]readyEntry
}

type readyEntry struct {
	key string
	at  time.Time
	r   shareReadiness
}

var readiness = readyCache{m: map[string]readyEntry{}}

// shareReady lit preview.yml dans le worktree et dans le dernier commit (le
// partage part du commit). Gardé 15 s, ou jusqu'à ce que preview.yml change.
func shareReady(path string) shareReadiness {
	key := ""
	if st, err := os.Stat(filepath.Join(path, config.FileName)); err == nil {
		key = st.ModTime().String()
	}
	readiness.mu.Lock()
	e, ok := readiness.m[path]
	readiness.mu.Unlock()
	if ok && e.key == key && time.Since(e.at) < 15*time.Second {
		return e.r
	}
	r := computeReady(path)
	readiness.mu.Lock()
	readiness.m[path] = readyEntry{key: key, at: time.Now(), r: r}
	readiness.mu.Unlock()
	return r
}

func computeReady(path string) shareReadiness {
	cfg, err := config.Load(path)
	if err != nil {
		return shareReadiness{State: "invalid", Hint: err.Error()}
	}
	if cfg.Share == nil {
		return shareReadiness{State: "missing",
			Hint:    "Ce projet n'a pas encore de version à partager. Un partage ne montre jamais le serveur de dev : il compile le dernier commit avec la section share de preview.yml. Ajoute-la, adapte-la si besoin, commite, puis reviens.",
			Example: shareExample(cfg)}
	}
	out, err := exec.Command("git", "-C", path, "show", "HEAD:"+config.FileName).Output()
	if err != nil {
		return shareReadiness{State: "uncommitted", Hint: "preview.yml n'est pas dans le dernier commit : commite-le, le partage part du commit."}
	}
	committed, err := config.Parse(out)
	switch {
	case err != nil:
		return shareReadiness{State: "invalid", Hint: "preview.yml du dernier commit : " + err.Error()}
	case committed.Share == nil:
		return shareReadiness{State: "uncommitted", Hint: "La section share est dans preview.yml mais pas encore dans le dernier commit : commite-la, le partage part du commit."}
	}
	return shareReadiness{State: "ok"}
}

// shareExample propose une section share d'après la commande de dev.
func shareExample(cfg *config.Config) string {
	run := cfg.Run
	setup := strings.TrimSpace(cfg.Setup)
	node := func(def string) string {
		if setup == "" || setup == "npm install" {
			return def
		}
		return setup
	}
	var image, s, build, prod, comment string
	switch {
	case strings.Contains(run, "vite"):
		image, s, build = "docker.io/library/node:22", node("npm ci"), "npx vite build"
		prod = "npx vite preview --host 0.0.0.0 --port $PORT --strictPort"
	case strings.Contains(run, "next"):
		image, s, build = "docker.io/library/node:22", node("npm ci"), "npx next build"
		prod = "npx next start -H 0.0.0.0 -p $PORT"
	case strings.Contains(run, "nuxt") || strings.Contains(run, "nuxi"):
		image, s, build = "docker.io/library/node:22", node("npm ci"), "npx nuxi build"
		prod = "HOST=0.0.0.0 node .output/server/index.mjs"
	case strings.Contains(run, "http.server"):
		image = "docker.io/library/python:3-slim"
		prod = "python3 -m http.server --bind 0.0.0.0 $PORT"
	case strings.Contains(run, "manage.py") || strings.Contains(run, "flask") || strings.Contains(run, "uvicorn"):
		image, s = "docker.io/library/python:3-slim", "pip install -r requirements.txt"
		prod = "gunicorn --bind 0.0.0.0:$PORT app:app"
		comment = "  # à adapter : le module WSGI de ton application\n"
	case strings.Contains(run, "npm") || strings.Contains(run, "pnpm") || strings.Contains(run, "node"):
		image, s, build, prod = "docker.io/library/node:22", node("npm ci"), "npm run build", "npm start"
		comment = "  # à adapter : la commande de production, qui écoute sur 0.0.0.0:$PORT\n"
	default:
		image, prod = "docker.io/library/debian:13-slim", "./mon-serveur --listen 0.0.0.0:$PORT"
		comment = "  # à adapter : image, compilation et commande de production\n"
	}
	var b strings.Builder
	b.WriteString("share:\n" + comment)
	fmt.Fprintf(&b, "  image: %s\n", image)
	if s != "" {
		fmt.Fprintf(&b, "  setup: %s\n", s)
	}
	if build != "" {
		fmt.Fprintf(&b, "  build: %s\n", build)
	}
	fmt.Fprintf(&b, "  run: %s\n", prod)
	b.WriteString("  # env:                       # variables propres au partage, jamais le .env habituel\n")
	b.WriteString("  #   DATABASE_URL: file:$PREVIEW_DATA_DIR/test.db\n")
	return b.String()
}
