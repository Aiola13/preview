// Package tunnel ouvre un accès public vers une adresse locale, pour le
// partage d'une preview. Tout passe par l'interface Tunnel : passer des Quick
// Tunnels cloudflared à un domaine à soi ne touche pas au reste du daemon.
//
// Un tunnel ne vise jamais qu'une adresse 127.0.0.1 : celle de la passerelle
// du partage, qui vérifie le mot de passe. Aucun port public n'est ouvert sur
// le VPS : le tunnel se connecte vers l'extérieur.
package tunnel

import (
	"context"
	"fmt"
	"net/url"
	"time"
)

type Tunnel interface {
	// Kind renvoie le nom de l'implémentation, par exemple quick.
	Kind() string
	// Open ouvre l'accès public vers local (http://127.0.0.1:port) jusqu'à
	// until, au plus tard, et renvoie l'URL publique une fois joignable.
	Open(ctx context.Context, id, local string, until time.Time) (public string, err error)
	// Close coupe l'accès. Sans effet si le tunnel n'existe plus.
	Close(ctx context.Context, id string) error
	// Alive dit si le tunnel tourne encore.
	Alive(ctx context.Context, id string) bool
}

// checkLocal refuse toute cible qui ne soit pas http://127.0.0.1:<port>.
func checkLocal(local string) error {
	u, err := url.Parse(local)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return fmt.Errorf("cible de tunnel refusée : %q (seulement http://127.0.0.1:<port>)", local)
	}
	return nil
}
