package daemon

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"preview/internal/access"
	"preview/internal/api"
	"preview/internal/config"
	"preview/internal/daemonconf"
	"preview/internal/publish"
	"preview/internal/store"
)

//go:embed web
var webFS embed.FS

const (
	tokenTTL    = 12 * time.Hour
	ticketTTL   = 60 * time.Second
	maxFailures = 10 // échecs de connexion tolérés par fenêtre
	failWindow  = 10 * time.Minute
)

// ui sert l'interface web sur 127.0.0.1:<ui_port>. Le proxy la publie sous
// http://dev.<base_domain>.
//
// Le proxy sert l'interface dans le process (l'IP réelle de l'appareil reste
// connue) ; le listener local sert la CLI et les tests.
//
// Les previews exécutent du code écrit par des agents et partagent le site de
// l'interface. D'où : Host et Origin vérifiés strictement, port compris, sur
// toute action et tout WebSocket ; seulement des actions prévues, sur des
// previews connues. Connexion par cookie lié à l'IP WireGuard (session.go)
// quand la page passe par le proxy, sinon par un jeton gardé en mémoire.
type ui struct {
	d          *Daemon
	hosts      map[string]bool // valeurs acceptées pour l'en-tête Host
	origins    map[string]bool // valeurs acceptées pour l'en-tête Origin
	publicHost string          // nom d'hôte de l'interface derrière le proxy
	byPort     bool

	mu         sync.Mutex
	tokens     map[string]time.Time // jeton -> expiration
	tickets    map[string]ticket    // téléchargement à usage unique
	fails      []time.Time
	sessions   map[string]*store.Session // cache : hash du cookie -> session
	streams    map[string]map[int]context.CancelFunc
	nextStream int

	shellTickets map[string]shellTicket // ouverture du shell, à usage unique
}

type ticket struct {
	path string
	name string
	exp  time.Time
}

func (d *Daemon) startUI(ctx context.Context) error {
	u := &ui{d: d, hosts: map[string]bool{}, origins: map[string]bool{},
		tokens: map[string]time.Time{}, tickets: map[string]ticket{},
		sessions: map[string]*store.Session{}, streams: map[string]map[int]context.CancelFunc{},
		byPort: d.conf.Addressing == daemonconf.AddrPort}
	local := []string{"127.0.0.1:" + strconv.Itoa(d.uiPort), "localhost:" + strconv.Itoa(d.uiPort)}
	pubURL, _ := d.pub.URL(publish.Route{Label: uiLabel, Port: d.uiPort})
	publicHost := strings.TrimPrefix(pubURL, "http://") // avec son port s'il n'est pas 80
	u.publicHost = strings.ToLower(publicHost)
	for _, h := range append(local, publicHost) {
		u.hosts[h] = true
		u.origins["http://"+h] = true
	}
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(d.uiPort))
	if err != nil {
		return err
	}
	handler := u.routes()
	if px, ok := d.pub.(*publish.Proxy); ok {
		px.Handle(uiLabel, handler)
		if d.stu != nil {
			px.Handle(studentLabel, d.studentHandler())
		}
	}
	if u.byPort {
		log.Printf("interface web : servie par IP et port, sans connexion persistante (un cookie partirait aussi vers les previews)")
	}
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	go func() {
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("interface web : %v", err)
		}
	}()
	go u.sweep(ctx)
	if d.acc != nil {
		go d.accessLoop(ctx, u)
	}
	log.Printf("interface web : 127.0.0.1:%d, publiée sur %s", d.uiPort, pubURL)
	return nil
}

func (u *ui) routes() http.Handler {
	static, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", u.index)
	// xterm.js : dossier versionné, le navigateur peut le garder en cache.
	mux.Handle("GET /vendor/", cacheable(http.FileServerFS(static)))
	mux.Handle("GET /shell.js", http.FileServerFS(static))
	mux.Handle("GET /app.js", http.FileServerFS(static))
	mux.Handle("GET /app.css", http.FileServerFS(static))
	mux.Handle("GET /qr.js", http.FileServerFS(static))
	mux.HandleFunc("POST /api/login", u.login)
	mux.HandleFunc("POST /api/logout", u.auth(u.logout))
	mux.HandleFunc("GET /api/session", u.auth(u.me))
	mux.HandleFunc("GET /api/sessions", u.auth(u.listSessions))
	mux.HandleFunc("POST /api/sessions/{sid}/revoke", u.auth(u.revokeSession))
	mux.HandleFunc("POST /api/sessions/revoke-others", u.auth(u.revokeOthers))
	mux.HandleFunc("GET /api/access", u.auth(u.accessList))
	mux.HandleFunc("POST /api/access", u.auth(u.accessCreate))
	mux.HandleFunc("POST /api/access/{id}/{action}", u.auth(u.accessAction))
	mux.HandleFunc("POST /api/access/firewall/{action}", u.auth(u.accessFirewall))
	mux.HandleFunc("GET /api/students", u.auth(u.studentList))
	mux.HandleFunc("GET /api/students/{label}/{action}", u.auth(u.studentAdmin))
	mux.HandleFunc("POST /api/students/{label}/{action}", u.auth(u.studentAdmin))
	mux.HandleFunc("GET /api/shell", u.auth(u.shellList))
	mux.HandleFunc("POST /api/shell", u.auth(u.shellNew))
	mux.HandleFunc("POST /api/shell/{tab}/close", u.auth(u.shellClose))
	mux.HandleFunc("POST /api/shell/{tab}/ticket", u.auth(u.shellTicket))
	mux.HandleFunc("GET /api/shell/{tab}/ws", u.shellWS) // ticket, cookie de la même session, Origin exact
	mux.HandleFunc("GET /api/previews", u.auth(u.list))
	mux.HandleFunc("GET /api/previews/{id}", u.auth(u.get))
	mux.HandleFunc("POST /api/previews/{id}/reload", u.auth(u.reload))
	mux.HandleFunc("POST /api/previews/{id}/stop", u.auth(u.stop))
	mux.HandleFunc("GET /api/previews/{id}/logs", u.auth(u.logs))
	mux.HandleFunc("POST /api/previews/{id}/check", u.auth(u.check))
	mux.HandleFunc("GET /api/previews/{id}/checks/{check}/{page}", u.auth(u.shot))
	mux.HandleFunc("POST /api/previews/{id}/delete", u.auth(u.remove))
	mux.HandleFunc("GET /api/shares", u.auth(u.shares))
	mux.HandleFunc("POST /api/shares/stop-all", u.auth(u.stopAllShares))
	mux.HandleFunc("POST /api/previews/{id}/share", u.auth(u.shareOne))
	mux.HandleFunc("POST /api/previews/{id}/unshare", u.auth(u.unshareOne))
	mux.HandleFunc("POST /api/previews/{id}/builds/{build}/{file}", u.auth(u.ticket))
	mux.HandleFunc("GET /dl/{ticket}", u.download)
	return u.guard(mux)
}

// guard vérifie Host (contre le DNS rebinding) et Origin, et ajoute les
// en-têtes de sécurité. Toute requête autre que GET doit porter un Origin
// autorisé ; un Origin présent sur un GET doit aussi l'être.
func (u *ui) guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		hd.Set("X-Frame-Options", "DENY")
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "no-referrer")
		hd.Set("Cache-Control", "no-store")
		hd.Set("Cross-Origin-Resource-Policy", "same-origin")
		// Un invité ne joint pas l'interface : le proxy le refuse déjà, ceci
		// en double. Seule l'IP de la connexion compte.
		if access.RoleOfIP(publish.ClientIP(r)) == access.RoleGuest {
			http.Error(w, "interface réservée aux administrateurs", http.StatusForbidden)
			return
		}
		if !u.hosts[strings.ToLower(r.Host)] {
			http.Error(w, "hôte refusé", http.StatusMisdirectedRequest)
			return
		}
		origin := r.Header.Get("Origin")
		if origin != "" && !u.origins[origin] {
			http.Error(w, "origine refusée", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && origin == "" {
			http.Error(w, "origine absente", http.StatusForbidden)
			return
		}
		// Un navigateur envoie toujours Origin à l'ouverture d'un WebSocket.
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && origin == "" {
			http.Error(w, "origine absente", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// index sert la page avec un nonce tiré à chaque requête : xterm.js crée ses
// propres balises <style>, que la CSP n'accepte que si elles portent ce nonce.
// Il pose aussi des couleurs par l'attribut style (couleurs 24 bits), d'où
// style-src-attr : un attribut style n'exécute rien. Les scripts restent
// limités à 'self'.
func (u *ui) index(w http.ResponseWriter, r *http.Request) {
	b, err := webFS.ReadFile("web/index.html")
	if err != nil {
		http.Error(w, "page absente", http.StatusInternalServerError)
		return
	}
	nonce := randomHex(16)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'nonce-"+nonce+"'; style-src-attr 'unsafe-inline'; connect-src 'self'; img-src 'self' blob:; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(strings.Replace(string(b), "{{NONCE}}", nonce, 1)))
}

func cacheable(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400, immutable")
		h.ServeHTTP(w, r)
	})
}

func jsonOut(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func jsonErr(w http.ResponseWriter, code int, msg string) {
	jsonOut(w, code, map[string]string{"error": msg})
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- authentification ----

func (u *ui) login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		jsonErr(w, http.StatusBadRequest, "requête invalide")
		return
	}
	u.mu.Lock()
	now := time.Now()
	recent := u.fails[:0]
	for _, t := range u.fails {
		if now.Sub(t) < failWindow {
			recent = append(recent, t)
		}
	}
	u.fails = recent
	blocked := len(u.fails) >= maxFailures
	u.mu.Unlock()
	if blocked {
		jsonErr(w, http.StatusTooManyRequests, "trop d'essais : réessaie dans quelques minutes")
		return
	}
	hash, err := os.ReadFile(daemonconf.PasswordPath())
	if err != nil {
		jsonErr(w, http.StatusServiceUnavailable, "aucun mot de passe défini : lance `preview password` sur le VPS")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(strings.TrimSpace(string(hash))), []byte(req.Password)) != nil {
		u.mu.Lock()
		u.fails = append(u.fails, time.Now())
		u.mu.Unlock()
		time.Sleep(time.Second)
		jsonErr(w, http.StatusUnauthorized, "mot de passe incorrect")
		return
	}
	if ok, _ := u.cookieAllowed(r); ok {
		if err := u.openSession(w, r); err != nil {
			jsonErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		jsonOut(w, http.StatusOK, map[string]any{"session": true, "expires_at": time.Now().Add(sessionTTL)})
		return
	}
	tok := randomHex(32)
	u.mu.Lock()
	u.tokens[tok] = time.Now().Add(tokenTTL)
	u.mu.Unlock()
	out := map[string]string{"token": tok}
	if _, why := u.cookieAllowed(r); publish.ClientIP(r) != nil {
		out["notice"] = why
	}
	jsonOut(w, http.StatusOK, out)
}

func bearer(r *http.Request) string {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	return tok
}

// auth accepte un jeton (en-tête Authorization) ou le cookie de session.
func (u *ui) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if tok := bearer(r); tok != "" {
			u.mu.Lock()
			ok := false
			for t, exp := range u.tokens {
				if subtle.ConstantTimeCompare([]byte(t), []byte(tok)) == 1 && time.Now().Before(exp) {
					ok = true
				}
			}
			u.mu.Unlock()
			if !ok {
				jsonErr(w, http.StatusUnauthorized, "connexion requise")
				return
			}
			h(w, r)
			return
		}
		s, err := u.cookieSession(w, r)
		if err != nil {
			jsonErr(w, http.StatusUnauthorized, err.Error())
			return
		}
		ctx, cancel := context.WithCancel(context.WithValue(r.Context(), sessKey{}, s))
		defer cancel()
		defer u.track(s.ID, cancel)()
		h(w, r.WithContext(ctx))
	}
}

func (u *ui) logout(w http.ResponseWriter, r *http.Request) {
	if s := sessionOf(r); s != nil {
		u.closeSession(s.ID, "déconnexion")
		clearCookie(w)
	} else {
		u.mu.Lock()
		delete(u.tokens, bearer(r))
		u.mu.Unlock()
	}
	jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
}

func (u *ui) sweep(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		u.sweepSessions()
		now := time.Now()
		u.mu.Lock()
		for k, exp := range u.tokens {
			if now.After(exp) {
				delete(u.tokens, k)
			}
		}
		for k, tk := range u.tickets {
			if now.After(tk.exp) {
				delete(u.tickets, k)
			}
		}
		u.mu.Unlock()
	}
}

// ---- previews ----

// preview retrouve une preview connue par son identifiant ; rien d'autre n'est accepté.
func (u *ui) preview(w http.ResponseWriter, r *http.Request) *store.Preview {
	p, err := u.d.store.GetByLabel(r.PathValue("id"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, "preview inconnue")
		return nil
	}
	return p
}

func (u *ui) list(w http.ResponseWriter, r *http.Request) {
	list, err := u.d.store.List()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := []*api.Preview{}
	for _, p := range list {
		out = append(out, u.d.view(r.Context(), p))
	}
	jsonOut(w, http.StatusOK, out)
}

func (u *ui) get(w http.ResponseWriter, r *http.Request) {
	if p := u.preview(w, r); p != nil {
		jsonOut(w, http.StatusOK, u.d.view(r.Context(), p))
	}
}

// reload relance une preview web (sans setup) ou recompile un artifact, en
// arrière-plan. La page suit l'état par la liste et les logs.
func (u *ui) reload(w http.ResponseWriter, r *http.Request) {
	p := u.preview(w, r)
	if p == nil {
		return
	}
	go func(path string) {
		unlock := u.d.lock(path)
		defer unlock()
		p, err := u.d.store.Get(path)
		if err != nil {
			return
		}
		cfg, err := config.Load(path)
		if err != nil {
			_ = u.d.fail(p, err)
			return
		}
		ctx := context.Background()
		if cfg.Type == config.TypeArtifact {
			_, err = u.d.build(ctx, p, cfg, "reload (interface)")
		} else {
			err = u.d.start(ctx, p, cfg, false, "reload (interface)")
		}
		if err != nil {
			log.Printf("interface : reload de %s : %v", p.Label, err)
		}
	}(p.Path)
	jsonOut(w, http.StatusAccepted, map[string]bool{"ok": true})
}

// stop arrête les process sans oublier la preview : port et adresse restent réservés.
func (u *ui) stop(w http.ResponseWriter, r *http.Request) {
	p := u.preview(w, r)
	if p == nil {
		return
	}
	unlock := u.d.lock(p.Path)
	defer unlock()
	ctx := r.Context()
	if err := u.d.stopPreview(ctx, p, "arrêtée depuis l'interface"); err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, u.d.view(ctx, p))
}

func (u *ui) logs(w http.ResponseWriter, r *http.Request) {
	if p := u.preview(w, r); p != nil {
		u.d.streamLogs(w, r, p, 200, r.URL.Query().Get("follow") == "1")
	}
}

// ---- téléchargements ----

// ticket crée une URL de téléchargement à usage unique, valable 60 s : un lien
// ordinaire ne peut pas porter l'en-tête Authorization, et un téléphone
// télécharge mieux par une vraie navigation que par un blob.
func (u *ui) ticket(w http.ResponseWriter, r *http.Request) {
	p := u.preview(w, r)
	if p == nil {
		return
	}
	bs, err := u.d.store.Builds(p.Path)
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	buildID, file := r.PathValue("build"), r.PathValue("file")
	for _, b := range bs {
		if b.ID != buildID || b.Status != "ok" {
			continue
		}
		for _, f := range b.Files {
			if f.Name != file {
				continue
			}
			t := randomHex(24)
			u.mu.Lock()
			u.tickets[t] = ticket{path: filepath.Join(u.d.buildDir(p, b.ID), f.Name), name: f.Name, exp: time.Now().Add(ticketTTL)}
			u.mu.Unlock()
			jsonOut(w, http.StatusOK, map[string]string{"url": "/dl/" + t})
			return
		}
	}
	jsonErr(w, http.StatusNotFound, "fichier inconnu")
}

func (u *ui) download(w http.ResponseWriter, r *http.Request) {
	t := r.PathValue("ticket")
	u.mu.Lock()
	tk, ok := u.tickets[t]
	delete(u.tickets, t)
	u.mu.Unlock()
	if !ok || time.Now().After(tk.exp) {
		http.Error(w, "lien expiré : relance le téléchargement depuis l'interface", http.StatusNotFound)
		return
	}
	f, err := os.Open(tk.path)
	if err != nil {
		http.Error(w, "fichier introuvable", http.StatusNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", tk.name))
	http.ServeContent(w, r, tk.name, fi.ModTime(), f)
}

// check lance preview check depuis l'interface et attend le résultat (2 min au plus).
func (u *ui) check(w http.ResponseWriter, r *http.Request) {
	p := u.preview(w, r)
	if p == nil {
		return
	}
	resp := u.d.check(r.Context(), api.Request{Path: p.Path})
	if resp.Check == nil {
		jsonErr(w, http.StatusConflict, resp.Error)
		return
	}
	jsonOut(w, http.StatusOK, u.d.view(r.Context(), p))
}

// shot sert une capture de la dernière vérification. Une balise <img> ne peut
// pas porter l'en-tête Authorization : la page la charge par fetch.
func (u *ui) shot(w http.ResponseWriter, r *http.Request) {
	p := u.preview(w, r)
	if p == nil {
		return
	}
	page, err := strconv.Atoi(r.PathValue("page"))
	if err != nil {
		jsonErr(w, http.StatusNotFound, "capture inconnue")
		return
	}
	f, err := u.d.checkShot(p, r.PathValue("check"), page)
	if err != nil {
		jsonErr(w, http.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/png")
	http.ServeFile(w, r, f)
}

// remove supprime la preview comme preview down : port, adresse, logs, builds
// et captures. Le worktree n'est pas touché.
func (u *ui) remove(w http.ResponseWriter, r *http.Request) {
	p := u.preview(w, r)
	if p == nil {
		return
	}
	unlock := u.d.lock(p.Path)
	defer unlock()
	if err := u.d.remove(r.Context(), p); err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- partages ----

func (u *ui) shares(w http.ResponseWriter, r *http.Request) {
	resp := u.d.shareStatus(r.Context(), api.Request{})
	if !resp.OK {
		jsonErr(w, http.StatusInternalServerError, resp.Error)
		return
	}
	jsonOut(w, http.StatusOK, resp.Shares)
}

// shareOne ouvre le partage d'une preview connue. Seuls la durée et le mot
// de passe viennent de la page ; le chemin vient de la base.
func (u *ui) shareOne(w http.ResponseWriter, r *http.Request) {
	p := u.preview(w, r)
	if p == nil {
		return
	}
	var body struct {
		For      string `json:"for"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		jsonErr(w, http.StatusBadRequest, "requête invalide")
		return
	}
	resp := u.d.share(r.Context(), api.Request{Path: p.Path, For: body.For, Password: body.Password, PathEnv: p.PathEnv})
	if !resp.OK {
		jsonErr(w, http.StatusBadRequest, resp.Error)
		return
	}
	jsonOut(w, http.StatusOK, resp.Share)
}

func (u *ui) unshareOne(w http.ResponseWriter, r *http.Request) {
	p := u.preview(w, r)
	if p == nil {
		return
	}
	resp := u.d.unshare(r.Context(), api.Request{Path: p.Path})
	if !resp.OK {
		jsonErr(w, http.StatusInternalServerError, resp.Error)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "removed": resp.Removed})
}

// stopAllShares : le bouton « Tout arrêter » du bandeau.
func (u *ui) stopAllShares(w http.ResponseWriter, r *http.Request) {
	resp := u.d.unshare(r.Context(), api.Request{All: true})
	if !resp.OK {
		jsonErr(w, http.StatusInternalServerError, resp.Error)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"ok": true, "removed": resp.Removed})
}
