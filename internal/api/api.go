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
	LastActivity time.Time `json:"last_activity"`
	LastError    string    `json:"last_error,omitempty"`
}

type Response struct {
	OK       bool       `json:"ok"`
	Error    string     `json:"error,omitempty"`
	LogTail  []string   `json:"log_tail,omitempty"`
	Preview  *Preview   `json:"preview,omitempty"`
	Previews []*Preview `json:"previews,omitempty"`
	Removed  []string   `json:"removed,omitempty"`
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
