// Package publish rend les previews joignables. Tout le code qui publie une
// adresse passe par l'interface Publisher : changer de mode (local, wireguard,
// domain) ne touche pas au reste du daemon.
package publish

import (
	"context"
	"fmt"
)

// Route relie un label DNS à un port local.
type Route struct {
	Label string
	Port  int
}

type Publisher interface {
	// Mode renvoie le nom du mode : local, wireguard ou domain.
	Mode() string
	// URL renvoie l'adresse complète d'une preview (PREVIEW_URL) et son nom d'hôte (PREVIEW_HOST).
	URL(r Route) (url, host string)
	// Publish ajoute ou met à jour la route d'une preview.
	Publish(ctx context.Context, r Route) error
	// Unpublish retire la route.
	Unpublish(ctx context.Context, label string) error
	// Sync remplace toutes les routes, au démarrage du daemon.
	Sync(ctx context.Context, routes []Route) error
}

// Local publie seulement sur 127.0.0.1 : étape 1, aucun accès depuis l'extérieur.
type Local struct{}

func (Local) Mode() string { return "local" }

func (Local) URL(r Route) (string, string) {
	return fmt.Sprintf("http://127.0.0.1:%d", r.Port), "127.0.0.1"
}

func (Local) Publish(context.Context, Route) error    { return nil }
func (Local) Unpublish(context.Context, string) error { return nil }
func (Local) Sync(context.Context, []Route) error     { return nil }
