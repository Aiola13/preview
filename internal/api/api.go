// Package api définit les messages échangés entre la CLI et le daemon
// (HTTP sur socket Unix) et l'emplacement des fichiers.
package api

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type Request struct {
	Path    string `json:"path"`            // racine du worktree, chemin absolu
	Setup   bool   `json:"setup,omitempty"` // reload --setup
	PathEnv string `json:"path_env,omitempty"`

	Paths     []string `json:"paths,omitempty"`      // check : pages à ouvrir
	Apply     bool     `json:"apply,omitempty"`      // clean : supprimer vraiment
	GraceDays *int     `json:"grace_days,omitempty"` // clean : délai des worktrees, en jours

	For      string `json:"for,omitempty"`      // share : durée, 24h par défaut
	Password string `json:"password,omitempty"` // share : mot de passe choisi (sinon généré)
	All      bool   `json:"all,omitempty"`      // unshare : tous les partages
}

// Share : le partage public d'une preview.
type Share struct {
	ID         string        `json:"id"` // celui de la preview
	Project    string        `json:"project"`
	Branch     string        `json:"branch"`
	Path       string        `json:"path"`
	State      string        `json:"state"` // preparing, open, failed
	Step       string        `json:"step,omitempty"`
	URL        string        `json:"url,omitempty"`
	Password   string        `json:"password,omitempty"` // seulement dans la réponse qui le crée
	Commit     string        `json:"commit,omitempty"`
	Dirty      bool          `json:"dirty,omitempty"` // modifications non commitées, non partagées
	CreatedAt  time.Time     `json:"created_at"`
	Until      time.Time     `json:"until"`
	URLChanged bool          `json:"url_changed,omitempty"` // nouveau lien après un redémarrage du VPS
	Error      string        `json:"error,omitempty"`
	Visits     []*ShareVisit `json:"visits,omitempty"` // les dernières, la plus récente d'abord
	Pages      int           `json:"pages"`            // pages vues
	Refused    int           `json:"refused"`          // essais refusés
	Existing   bool          `json:"existing,omitempty"`
}

type ShareVisit struct {
	At    time.Time `json:"at"`
	IP    string    `json:"ip"`
	Event string    `json:"event"` // page, login, refus, bloqué, expiré
	Path  string    `json:"path"`
}

// CleanItem : une chose que le nettoyage supprime, ou garde et pourquoi.
type CleanItem struct {
	Kind   string `json:"kind"`   // build, image, cache, worktree, check
	Target string `json:"target"` // chemin ou nom d'image
	Reason string `json:"reason"`
	Size   int64  `json:"size"`
	Error  string `json:"error,omitempty"` // échec de la suppression
}

// CheckMsg : une erreur ou un avertissement relevé par preview check.
type CheckMsg struct {
	Kind string `json:"kind"` // console, exception, réseau, http, navigation
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
}

type CheckPage struct {
	Path       string      `json:"path"`
	Viewport   string      `json:"viewport"` // ordinateur ou mobile
	Width      int         `json:"width"`
	Height     int         `json:"height"`
	Status     int         `json:"status"` // code HTTP de la page
	Title      string      `json:"title"`
	Screenshot string      `json:"screenshot"` // chemin du PNG sur le VPS
	Errors     []*CheckMsg `json:"errors"`
	Warnings   []*CheckMsg `json:"warnings"`
}

type CheckReport struct {
	ID       string       `json:"id"`
	URL      string       `json:"url"`
	Dir      string       `json:"dir"`
	Errors   int          `json:"errors"`
	Warnings int          `json:"warnings"`
	Pages    []*CheckPage `json:"pages"`
}

type CleanReport struct {
	Applied bool         `json:"applied"` // false : simulation
	Remove  []*CleanItem `json:"remove"`
	Keep    []*CleanItem `json:"keep"` // worktrees gardés, avec la raison
	Size    int64        `json:"size"` // total de Remove, en octets
}

type Preview struct {
	ID           string    `json:"id"`
	Project      string    `json:"project"`
	Branch       string    `json:"branch"`
	Type         string    `json:"type"`
	Path         string    `json:"path"`
	Port         int       `json:"port,omitempty"`
	URL          string    `json:"url,omitempty"`
	Host         string    `json:"host,omitempty"`
	State        string    `json:"state"`
	Desired      string    `json:"desired"`
	Unit         string    `json:"unit"`
	MemoryBytes  int64     `json:"memory_bytes,omitempty"`
	MemoryMax    int64     `json:"memory_max,omitempty"`
	CPUPercent   float64   `json:"cpu_percent,omitempty"` // 100 = un cœur, sur la dernière minute au plus
	CPULimit     float64   `json:"cpu_limit,omitempty"`   // cœurs
	LastActivity time.Time `json:"last_activity"`
	LastError    string    `json:"last_error,omitempty"`
	Builds       []*Build  `json:"builds,omitempty"`

	LastCheck *CheckSummary `json:"last_check,omitempty"` // interface : dernière vérification

	// Interface : le projet peut-il être partagé (preview share) ?
	ShareReady   string `json:"share_ready,omitempty"` // ok, missing, uncommitted, invalid
	ShareHint    string `json:"share_hint,omitempty"`
	ShareExample string `json:"share_example,omitempty"`
}

// CheckSummary résume la dernière vérification d'une preview pour l'interface.
type CheckSummary struct {
	ID       string       `json:"id"`
	At       time.Time    `json:"at"`
	Errors   int          `json:"errors"`
	Warnings int          `json:"warnings"`
	Items    []*CheckItem `json:"items"` // les premières erreurs
	Shots    []*CheckShot `json:"shots"`
}

type CheckItem struct {
	Kind     string `json:"kind"`
	Text     string `json:"text"`
	URL      string `json:"url,omitempty"`
	Path     string `json:"path"`
	Viewport string `json:"viewport"`
}

// CheckShot : une capture, servie par /api/previews/{id}/checks/{check}/{page}.
type CheckShot struct {
	Page     int    `json:"page"`
	Path     string `json:"path"`
	Viewport string `json:"viewport"`
}

type BuildFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Local  string `json:"local"` // chemin sur le VPS
}

type Build struct {
	ID         string       `json:"id"`
	Commit     string       `json:"commit"`
	Status     string       `json:"status"`
	StartedAt  time.Time    `json:"started_at"`
	DurationMS int64        `json:"duration_ms"`
	Size       int64        `json:"size"`
	Files      []*BuildFile `json:"files,omitempty"`
	Error      string       `json:"error,omitempty"`
}

type Response struct {
	OK       bool         `json:"ok"`
	Error    string       `json:"error,omitempty"`
	LogTail  []string     `json:"log_tail,omitempty"`
	Preview  *Preview     `json:"preview,omitempty"`
	Previews []*Preview   `json:"previews,omitempty"`
	Removed  []string     `json:"removed,omitempty"`
	Clean    *CleanReport `json:"clean,omitempty"`
	Check    *CheckReport `json:"check,omitempty"`
	Share    *Share       `json:"share,omitempty"`
	Shares   []*Share     `json:"shares,omitempty"`
}

func runtimeDir() string {
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return d
	}
	return fmt.Sprintf("/run/user/%d", os.Getuid())
}

// SocketPath : $PREVIEW_SOCKET, sinon $XDG_RUNTIME_DIR/preview.sock.
func SocketPath() string {
	if s := os.Getenv("PREVIEW_SOCKET"); s != "" {
		return s
	}
	return filepath.Join(runtimeDir(), "preview.sock")
}

// StateDir : $XDG_STATE_HOME/preview, sinon ~/.local/state/preview.
func StateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "preview")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "preview")
}
