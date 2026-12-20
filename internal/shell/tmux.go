package shell

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxTabs borne le nombre d'onglets (sessions tmux) ouverts en même temps.
const MaxTabs = 12

var (
	ErrNoTab   = errors.New("onglet introuvable : il a été fermé")
	ErrTooMany = fmt.Errorf("%d onglets au plus : ferme-en un", MaxTabs)
	tabRe      = regexp.MustCompile(`^s[1-9][0-9]{0,3}$`)
	titleRe    = regexp.MustCompile(`^[\p{L}\p{N} ._/-]{1,60}$`)
)

// ValidID dit si id a la forme d'un onglet (s1, s2…).
func ValidID(id string) bool { return tabRe.MatchString(id) }

// Tab est un onglet du shell : une session tmux.
type Tab struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Dir     string    `json:"dir"`
	Created time.Time `json:"created"`
	Clients int       `json:"clients"` // navigateurs (ou terminaux) attachés
}

// Tmux pilote le serveur tmux du shell.
//
// Le serveur tourne hors du daemon, dans sa propre unité systemd de dev
// (StartServer) : il survit au redémarrage du daemon et à la fermeture du
// navigateur, et ses shells n'héritent ni du bac à sable du daemon (/tmp
// privé) ni de son environnement. Aucune commande de tmux qui démarrerait un
// serveur dans le daemon n'est lancée avant que ce serveur réponde.
type Tmux struct {
	Bin  string // tmux
	Sock string // socket du serveur, dans un dossier 0700
	Conf string // configuration, écrite par Ensure
	Home string // dossier de départ d'un onglet sans dossier

	// StartServer lance `tmux -S Sock -f Conf -D` hors du daemon.
	StartServer func(ctx context.Context, argv []string) error

	mu sync.Mutex // une création d'onglet à la fois
}

// Config est la configuration du serveur. Pas de barre d'état : les onglets
// sont dans l'interface. Maj+PgPréc remonte dans l'historique (aussi depuis
// les touches du mobile). Rien n'est journalisé ni copié dans le presse-papiers.
const Config = `# Écrit par le daemon preview : configuration du shell de l'interface.
set -g exit-empty off
set -g destroy-unattached off
set -g status off
set -g mouse on
set -g history-limit 20000
set -s escape-time 10
set -g default-terminal "tmux-256color"
set -g update-environment ""
set -g window-size latest
set -g set-titles off
set -g allow-rename off
set -g allow-passthrough off
set -s set-clipboard off
set -s focus-events on
set -g bell-action none
bind -n S-PageUp copy-mode -eu
bind -T copy-mode S-PageUp send -X page-up
bind -T copy-mode S-PageDown send -X page-down
bind -T copy-mode-vi S-PageUp send -X page-up
bind -T copy-mode-vi S-PageDown send -X page-down
`

// env est l'environnement des commandes tmux lancées par le daemon : le
// strict nécessaire, rien du daemon.
func (t *Tmux) env(term string) []string {
	return []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + t.Home, "LANG=C.UTF-8", "TERM=" + term}
}

func (t *Tmux) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, t.Bin, append([]string{"-S", t.Sock}, args...)...)
	cmd.Env = t.env("xterm-256color")
	cmd.Dir = t.Home
	return cmd
}

func (t *Tmux) run(ctx context.Context, args ...string) (string, error) {
	var out bytes.Buffer
	cmd := t.command(ctx, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	s := strings.TrimSpace(out.String())
	if err != nil {
		if s == "" {
			s = err.Error()
		}
		return s, errors.New(s)
	}
	return s, nil
}

// Available dit si tmux est installé.
func (t *Tmux) Available() bool {
	_, err := exec.LookPath(t.Bin)
	return err == nil
}

// Running dit si le serveur répond.
func (t *Tmux) Running(ctx context.Context) bool {
	if _, err := os.Stat(t.Sock); err != nil {
		return false
	}
	_, err := t.run(ctx, "list-sessions", "-F", "#{session_name}")
	return err == nil || strings.Contains(err.Error(), "no sessions")
}

// Ensure démarre le serveur s'il ne répond pas.
func (t *Tmux) Ensure(ctx context.Context) error {
	if !t.Available() {
		return errors.New("tmux n'est pas installé : lance `sudo deploy/install.sh shell` sur le VPS")
	}
	if t.Running(ctx) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(t.Sock), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(t.Sock), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(t.Conf, []byte(Config), 0o600); err != nil {
		return err
	}
	_ = os.Remove(t.Sock) // socket d'un serveur arrêté
	if err := t.StartServer(ctx, []string{t.Bin, "-S", t.Sock, "-f", t.Conf, "-D"}); err != nil {
		return fmt.Errorf("serveur tmux : %v", err)
	}
	for i := 0; i < 50; i++ {
		if t.Running(ctx) {
			return nil
		}
		time.Sleep(60 * time.Millisecond)
	}
	return errors.New("serveur tmux : ne répond pas")
}

// List rend les onglets ouverts, dans l'ordre de leur numéro.
func (t *Tmux) List(ctx context.Context) ([]Tab, error) {
	if !t.Running(ctx) {
		return []Tab{}, nil
	}
	out, err := t.run(ctx, "list-sessions", "-F", "#{session_name}\t#{@title}\t#{session_created}\t#{session_attached}\t#{pane_current_path}")
	if err != nil {
		if strings.Contains(err.Error(), "no sessions") || strings.Contains(err.Error(), "no server") {
			return []Tab{}, nil
		}
		return nil, err
	}
	tabs := []Tab{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.SplitN(sc.Text(), "\t", 5)
		if len(f) < 5 || !ValidID(f[0]) {
			continue // une session ouverte à la main sur ce socket
		}
		// Le titre (vide par défaut) n'est pas en fin de ligne : la sortie est
		// rognée de ses blancs.
		sec, _ := strconv.ParseInt(f[2], 10, 64)
		n, _ := strconv.Atoi(f[3])
		title := f[1]
		if title == "" {
			title = "shell " + f[0][1:]
		}
		tabs = append(tabs, Tab{ID: f[0], Created: time.Unix(sec, 0), Clients: n, Dir: f[4], Title: title})
	}
	sort.Slice(tabs, func(i, j int) bool { return num(tabs[i].ID) < num(tabs[j].ID) })
	return tabs, nil
}

func num(id string) int { n, _ := strconv.Atoi(id[1:]); return n }

// New ouvre un onglet dans dir (le dossier personnel si vide), nommé title.
func (t *Tmux) New(ctx context.Context, title, dir string) (Tab, error) {
	if dir == "" {
		dir = t.Home
	}
	if !filepath.IsAbs(dir) {
		return Tab{}, errors.New("dossier invalide")
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return Tab{}, fmt.Errorf("dossier introuvable : %s", dir)
	}
	if title != "" && !titleRe.MatchString(title) {
		return Tab{}, errors.New("nom d'onglet invalide")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.Ensure(ctx); err != nil {
		return Tab{}, err
	}
	tabs, err := t.List(ctx)
	if err != nil {
		return Tab{}, err
	}
	if len(tabs) >= MaxTabs {
		return Tab{}, ErrTooMany
	}
	used := map[string]bool{}
	for _, x := range tabs {
		used[x.ID] = true
	}
	id := ""
	for i := 1; i <= 9999; i++ {
		if c := "s" + strconv.Itoa(i); !used[c] {
			id = c
			break
		}
	}
	if _, err := t.run(ctx, "new-session", "-d", "-s", id, "-c", dir, "-x", "120", "-y", "32"); err != nil {
		return Tab{}, fmt.Errorf("nouvel onglet : %v", err)
	}
	if title != "" {
		if _, err := t.run(ctx, "set-option", "-t", "="+id+":", "@title", title); err != nil {
			return Tab{}, err
		}
	} else {
		title = "shell " + id[1:]
	}
	return Tab{ID: id, Title: title, Dir: dir, Created: time.Now()}, nil
}

// Has dit si l'onglet existe.
func (t *Tmux) Has(ctx context.Context, id string) bool {
	if !ValidID(id) || !t.Running(ctx) {
		return false
	}
	_, err := t.run(ctx, "has-session", "-t", "="+id)
	return err == nil
}

// Close ferme l'onglet et tout ce qui y tourne.
func (t *Tmux) Close(ctx context.Context, id string) error {
	if !t.Has(ctx, id) {
		return ErrNoTab
	}
	_, err := t.run(ctx, "kill-session", "-t", "="+id)
	return err
}

// Attach lance un client tmux attaché à l'onglet, dans un pseudo-terminal.
// Le fermer détache ce client ; la session continue.
func (t *Tmux) Attach(id string, cols, rows int) (*PTY, error) {
	if !t.Has(context.Background(), id) {
		return nil, ErrNoTab
	}
	cmd := exec.Command(t.Bin, "-u", "-S", t.Sock, "attach-session", "-t", "="+id)
	cmd.Env = t.env("xterm-256color")
	cmd.Dir = t.Home
	return Start(cmd, cols, rows)
}
