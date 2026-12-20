package daemon

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"preview/internal/publish"
	"preview/internal/shell"
)

// Shell de l'interface, réservé aux administrateurs.
//
// Un onglet est une session tmux de dev (sans sudo), dans un serveur tmux qui
// tourne dans sa propre unité systemd : il survit à la fermeture du navigateur
// et au redémarrage du daemon. Le navigateur s'y attache par un WebSocket.
//
// Ouvrir le WebSocket demande un ticket à usage unique, valable 30 s, obtenu
// par l'API (cookie de session et en-tête X-Preview-UI, ou jeton) et lié à
// l'onglet, à l'IP de l'appareil et à sa session. Une page de preview ne peut
// pas l'obtenir : elle ne peut pas appeler l'API. Le WebSocket vérifie en plus
// l'Origin exact (guard) et le cookie de la même session.
//
// Rien de ce qui passe dans le terminal n'est écrit dans un journal.
const (
	shellTicketTTL = 30 * time.Second
	shellUnit      = "preview-shell.service"
	shellReadLimit = 1 << 20 // un collage de 1 Mio au plus
	shellPing      = 25 * time.Second
)

type shellTicket struct {
	tab   string
	ip    string // IP de l'appareil, vide sur le listener local
	sess  string // session par cookie, ou
	token string // jeton en mémoire
	exp   time.Time
}

// initShell prépare le shell et démarre son serveur tmux si tmux est installé.
func (d *Daemon) initShell(ctx context.Context) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	run := os.Getenv("XDG_RUNTIME_DIR")
	if run == "" {
		run = filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	dir := filepath.Join(run, "preview-shell")
	d.term = &shell.Tmux{Bin: "tmux", Sock: filepath.Join(dir, "tmux.sock"), Conf: filepath.Join(dir, "tmux.conf"), Home: home,
		StartServer: startShellUnit(home)}
	if !d.term.Available() {
		log.Printf("shell : tmux absent, shell de l'interface indisponible (sudo deploy/install.sh shell)")
		return
	}
	if err := d.term.Ensure(ctx); err != nil {
		log.Printf("shell : %v", err)
	}
}

// startShellUnit lance le serveur tmux dans une unité systemd de dev, hors du
// daemon : ni son bac à sable (/tmp privé), ni son environnement, ni son
// arrêt. Sa sortie n'est écrite nulle part.
func startShellUnit(home string) func(context.Context, []string) error {
	return func(ctx context.Context, argv []string) error {
		_ = exec.CommandContext(ctx, "systemctl", "--user", "stop", shellUnit).Run()
		_ = exec.CommandContext(ctx, "systemctl", "--user", "reset-failed", shellUnit).Run()
		args := append([]string{"--user", "--quiet", "--collect", "--unit=" + shellUnit,
			"--description=preview : shell de l'interface (tmux)",
			"--working-directory=" + home,
			"--property=StandardOutput=null", "--property=StandardError=null",
			"--property=TimeoutStopSec=5", "--"}, argv...)
		out, err := exec.CommandContext(ctx, "systemd-run", args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v : %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
}

func (u *ui) shellReady(w http.ResponseWriter) bool {
	if u.d.term == nil || !u.d.term.Available() {
		jsonErr(w, http.StatusServiceUnavailable, "shell indisponible : tmux n'est pas installé (sudo deploy/install.sh shell)")
		return false
	}
	return true
}

func (u *ui) shellList(w http.ResponseWriter, r *http.Request) {
	if u.d.term == nil || !u.d.term.Available() {
		jsonOut(w, http.StatusOK, map[string]any{"available": false, "error": "tmux n'est pas installé : lance `sudo deploy/install.sh shell` sur le VPS", "tabs": []shell.Tab{}})
		return
	}
	tabs, err := u.d.term.List(r.Context())
	if err != nil {
		jsonOut(w, http.StatusOK, map[string]any{"available": false, "error": err.Error(), "tabs": []shell.Tab{}})
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"available": true, "tabs": tabs, "max": shell.MaxTabs})
}

// shellNew ouvre un onglet, dans le worktree d'une preview connue ou dans le
// dossier personnel. Aucun autre chemin n'est accepté.
func (u *ui) shellNew(w http.ResponseWriter, r *http.Request) {
	if !u.shellReady(w) {
		return
	}
	var req struct {
		Preview string `json:"preview"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "requête invalide")
		return
	}
	title, dir := "", ""
	if req.Preview != "" {
		p, err := u.d.store.GetByLabel(req.Preview)
		if err != nil {
			jsonErr(w, http.StatusNotFound, "preview inconnue")
			return
		}
		title, dir = p.Label, p.Path
	}
	tab, err := u.d.term.New(r.Context(), title, dir)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, shell.ErrTooMany) {
			code = http.StatusConflict
		} else if strings.HasPrefix(err.Error(), "dossier") {
			code = http.StatusBadRequest
		}
		jsonErr(w, code, err.Error())
		return
	}
	log.Printf("shell : onglet %s ouvert (%s)", tab.ID, tab.Dir)
	jsonOut(w, http.StatusOK, tab)
}

func (u *ui) shellClose(w http.ResponseWriter, r *http.Request) {
	if !u.shellReady(w) {
		return
	}
	id := r.PathValue("tab")
	if err := u.d.term.Close(r.Context(), id); err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, shell.ErrNoTab) {
			code = http.StatusNotFound
		}
		jsonErr(w, code, err.Error())
		return
	}
	log.Printf("shell : onglet %s fermé", id)
	jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
}

func ipString(r *http.Request) string {
	if ip := publish.ClientIP(r); ip != nil {
		return ip.String()
	}
	return ""
}

func (u *ui) shellTicket(w http.ResponseWriter, r *http.Request) {
	if !u.shellReady(w) {
		return
	}
	id := r.PathValue("tab")
	if !u.d.term.Has(r.Context(), id) {
		jsonErr(w, http.StatusNotFound, shell.ErrNoTab.Error())
		return
	}
	t := shellTicket{tab: id, ip: ipString(r), exp: time.Now().Add(shellTicketTTL)}
	if s := sessionOf(r); s != nil {
		t.sess = s.ID
	} else {
		t.token = bearer(r)
	}
	v := randomHex(32)
	u.mu.Lock()
	if u.shellTickets == nil {
		u.shellTickets = map[string]shellTicket{}
	}
	now := time.Now()
	for k, x := range u.shellTickets {
		if now.After(x.exp) {
			delete(u.shellTickets, k)
		}
	}
	u.shellTickets[v] = t
	u.mu.Unlock()
	jsonOut(w, http.StatusOK, map[string]string{"ticket": v})
}

// shellAuth consomme le ticket et revérifie ce à quoi il est lié.
func (u *ui) shellAuth(r *http.Request, tab string) (shellTicket, error) {
	v := r.URL.Query().Get("ticket")
	u.mu.Lock()
	t, ok := u.shellTickets[v]
	delete(u.shellTickets, v)
	u.mu.Unlock()
	if v == "" || !ok || time.Now().After(t.exp) {
		return t, errors.New("ticket absent ou expiré")
	}
	if t.tab != tab {
		return t, errors.New("ticket d'un autre onglet")
	}
	if ipString(r) != t.ip {
		return t, errors.New("ticket présenté depuis un autre appareil")
	}
	if t.sess != "" {
		c, err := r.Cookie(cookieName)
		if err != nil {
			return t, errNoSession
		}
		s, err := u.d.store.SessionByHash(hashCookie(c.Value))
		if err != nil || s.ID != t.sess || time.Now().After(s.ExpiresAt) || s.IP != t.ip {
			return t, errNoSession
		}
		if ok, why := u.sessionAccess(s); !ok {
			return t, errors.New(why)
		}
		return t, nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for k, exp := range u.tokens {
		if subtle.ConstantTimeCompare([]byte(k), []byte(t.token)) == 1 && time.Now().Before(exp) {
			return t, nil
		}
	}
	return t, errNoSession
}

// shellWS relie le navigateur à un onglet. Messages binaires : les octets du
// terminal, dans les deux sens. Messages texte : {"cols":…,"rows":…}.
func (u *ui) shellWS(w http.ResponseWriter, r *http.Request) {
	if !u.shellReady(w) {
		return
	}
	id := r.PathValue("tab")
	if !shell.ValidID(id) {
		jsonErr(w, http.StatusNotFound, shell.ErrNoTab.Error())
		return
	}
	t, err := u.shellAuth(r, id)
	if err != nil {
		jsonErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	if cols == 0 || rows == 0 {
		cols, rows = 80, 24
	}
	// Origin exact déjà vérifié par guard ; Accept le revérifie contre Host.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	conn.SetReadLimit(shellReadLimit)
	// Les lectures et écritures n'ont pas de contexte annulable : annuler le
	// contexte d'une lecture couperait la connexion sans message de fermeture.
	// La fin vient d'un canal ; fermer conn arrête les deux boucles.
	bg := context.Background()
	revoked := make(chan struct{})
	var once sync.Once
	if t.sess != "" {
		// Session fermée ou accès révoqué : coupé tout de suite.
		defer u.track(t.sess, func() { once.Do(func() { close(revoked) }) })()
	}
	pty, err := u.d.term.Attach(id, cols, rows)
	if err != nil {
		conn.Close(4404, "onglet fermé")
		return
	}
	defer pty.Close()

	// Terminal -> navigateur.
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		buf := make([]byte, 32<<10)
		for {
			n, err := pty.Read(buf)
			if n > 0 {
				if werr := conn.Write(bg, websocket.MessageBinary, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return // client tmux terminé : détaché, ou session fermée
			}
		}
	}()
	// Navigateur -> terminal.
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for {
			typ, data, err := conn.Read(bg)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary {
				if _, err := pty.Write(data); err != nil {
					return
				}
				continue
			}
			var sz struct {
				Cols int `json:"cols"`
				Rows int `json:"rows"`
			}
			if json.Unmarshal(data, &sz) == nil && sz.Cols > 0 && sz.Rows > 0 {
				_ = pty.Resize(sz.Cols, sz.Rows)
			}
		}
	}()
	ping := time.NewTicker(shellPing)
	defer ping.Stop()
	for {
		select {
		case <-ended:
			if !u.d.term.Has(bg, id) {
				conn.Close(4404, "onglet fermé")
			} else {
				conn.Close(websocket.StatusNormalClosure, "détaché")
			}
			return
		case <-revoked:
			conn.Close(4401, "session fermée")
			return
		case <-gone:
			conn.CloseNow()
			return
		case <-ping.C:
			pctx, pcancel := context.WithTimeout(bg, 10*time.Second)
			err := conn.Ping(pctx)
			pcancel()
			if err != nil {
				conn.CloseNow()
				return
			}
		}
	}
}
