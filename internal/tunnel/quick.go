package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"preview/internal/runner"
)

// Units : ce que Quick utilise du runner systemd.
type Units interface {
	Start(ctx context.Context, s runner.Spec) error
	Stop(ctx context.Context, unit string)
	State(ctx context.Context, unit string) (runner.State, error)
}

// Quick ouvre un Quick Tunnel cloudflared par partage : une adresse
// https://<mots>.trycloudflare.com, sans compte ni domaine, qui change à
// chaque lancement. Chaque tunnel tourne dans sa propre unité systemd, tuée
// par systemd à l'expiration même si le daemon est arrêté.
type Quick struct {
	Units  Units
	Binary string // chemin de cloudflared
	Dir    string // un sous-dossier par tunnel : journal et HOME isolé
	Slice  string
	Wait   time.Duration // attente du lien joignable, 4 min par défaut
	// Probe vérifie qu'une adresse publique répond chez Cloudflare. Par défaut,
	// une requête envoyée à une IP de Cloudflare, sans passer par le DNS.
	Probe func(ctx context.Context, public string) bool
}

func (q *Quick) Kind() string { return "quick" }

const unitPrefix = "preview_tunnel-"

func (q *Quick) unit(id string) string { return unitPrefix + id + ".service" }
func (q *Quick) dir(id string) string  { return filepath.Join(q.Dir, id) }

// LogPath : journal de cloudflared pour ce tunnel.
func (q *Quick) LogPath(id string) string { return filepath.Join(q.dir(id), "cloudflared.log") }

var (
	idRe        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)
	quickURLRe  = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)
	connectedRe = regexp.MustCompile(`Registered tunnel connection`)
)

func (q *Quick) Open(ctx context.Context, id, local string, until time.Time) (string, error) {
	if !idRe.MatchString(id) {
		return "", fmt.Errorf("identifiant de tunnel invalide : %q", id)
	}
	if err := checkLocal(local); err != nil {
		return "", err
	}
	left := time.Until(until)
	if left < time.Minute {
		return "", errors.New("le partage expire dans moins d'une minute")
	}
	if !isExec(q.Binary) {
		return "", errors.New("cloudflared absent : lance `sudo deploy/install.sh cloudflared`")
	}
	dir := q.dir(id)
	// Un HOME vide : cloudflared refuse un Quick Tunnel s'il trouve ~/.cloudflared/config.yml.
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	log := q.LogPath(id)
	_ = os.Remove(log)
	q.Units.Stop(ctx, q.unit(id))
	err := q.Units.Start(ctx, runner.Spec{
		Unit: q.unit(id), Desc: "preview " + id + " : tunnel public", Dir: dir,
		Argv: []string{q.Binary, "tunnel", "--no-autoupdate", "--metrics", "127.0.0.1:0", "--url", local},
		Env:  map[string]string{"HOME": home}, Memory: "256M", CPU: 0.5, Slice: q.Slice,
		LogPath: log, Timeout: left,
	})
	if err != nil {
		return "", err
	}
	wait := q.Wait
	if wait == 0 {
		wait = 4 * time.Minute
	}
	probe := q.Probe
	if probe == nil {
		probe = edgeProbe
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		// Cloudflare met une à deux minutes à publier un nouveau nom. Le lien
		// n'est rendu qu'une fois joignable : demandé trop tôt, un DNS (celui
		// d'un visiteur ou du VPS) garderait en cache « nom inconnu ».
		if pub, ok := parseQuick(log); ok && probe(ctx, pub) {
			return pub, nil
		}
		if !q.Alive(ctx, id) {
			break
		}
		select {
		case <-ctx.Done():
			q.Units.Stop(context.Background(), q.unit(id))
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	tail := lastLines(log, 5)
	q.Units.Stop(context.Background(), q.unit(id))
	return "", fmt.Errorf("le tunnel ne s'est pas ouvert en %s : %s", wait, tail)
}

// parseQuick lit l'adresse publique, et attend que cloudflared ait enregistré
// au moins une connexion : avant, l'adresse répond 530.
func parseQuick(log string) (string, bool) {
	data, err := os.ReadFile(log)
	if err != nil {
		return "", false
	}
	pub := quickURLRe.Find(data)
	if pub == nil || !connectedRe.Match(data) {
		return "", false
	}
	return string(pub), true
}

// edgeProbe envoie une requête au nom public directement à une IP de
// Cloudflare (celle de api.trycloudflare.com), sans résoudre ce nom. Tant que
// Cloudflare ne connaît pas le nom, il répond 530 (erreur 1016). Toute autre
// réponse vient de la passerelle : le lien marche.
func edgeProbe(ctx context.Context, public string) bool {
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip4", "api.trycloudflare.com")
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		addr := net.JoinHostPort(ip.String(), "443")
		c := &http.Client{Timeout: 8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp4", addr)
			}}}
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, public+"/", nil)
		if err != nil {
			return false
		}
		r, err := c.Do(req)
		if err != nil {
			continue
		}
		r.Body.Close()
		return r.StatusCode != 530
	}
	return false
}

func (q *Quick) Close(ctx context.Context, id string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("identifiant de tunnel invalide : %q", id)
	}
	q.Units.Stop(ctx, q.unit(id))
	return os.RemoveAll(q.dir(id))
}

func (q *Quick) Alive(ctx context.Context, id string) bool {
	st, err := q.Units.State(ctx, q.unit(id))
	return err == nil && st.Running()
}

func isExec(f string) bool {
	info, err := os.Stat(f)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

func lastLines(f string, n int) string {
	data, _ := os.ReadFile(f)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " | ")
}
