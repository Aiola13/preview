// Package gateway : la porte d'entrée publique d'un partage. Le tunnel
// n'atteint qu'elle. Elle ne connaît qu'une cible, la version partagée sur
// 127.0.0.1, demande le mot de passe, limite les essais, coupe l'accès à
// l'expiration et note les visites.
package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Config : écrit par le daemon (fichier 0600), lu par `preview gateway`.
type Config struct {
	Listen       string    `json:"listen"` // 127.0.0.1:<port>
	Target       string    `json:"target"` // http://127.0.0.1:<port>
	PasswordHash string    `json:"password_hash"`
	Secret       string    `json:"secret"` // clé des cookies, base64, 32 octets
	Until        time.Time `json:"until"`
	Visits       string    `json:"visits"` // journal JSON lines
}

const (
	CookieName  = "__Host-preview_share"
	prefix      = "/__preview/"
	ipFails     = 5                // essais ratés par IP…
	ipWindow    = 15 * time.Minute // …dans cette fenêtre, puis blocage pour la même durée
	globalFails = 50               // essais ratés, toutes IP confondues…
	globalWin   = time.Hour        // …dans cette fenêtre, puis plus aucun essai
	maxVisitLog = 1 << 20
)

// Load lit et valide la configuration.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s : %w", path, err)
	}
	return &c, c.Validate()
}

// Validate : écoute et cible sur 127.0.0.1 seulement, un mot de passe, une clé.
func (c *Config) Validate() error {
	h, p, err := net.SplitHostPort(c.Listen)
	if err != nil || h != "127.0.0.1" || p == "" || p == "0" {
		return fmt.Errorf("listen %q : 127.0.0.1:<port> seulement", c.Listen)
	}
	u, err := url.Parse(c.Target)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "" || u.User != nil || u.RawQuery != "" {
		return fmt.Errorf("target %q : http://127.0.0.1:<port> seulement", c.Target)
	}
	if u.Host == c.Listen {
		return errors.New("target ne peut pas être la passerelle elle-même")
	}
	if _, err := bcrypt.Cost([]byte(c.PasswordHash)); err != nil {
		return errors.New("password_hash : empreinte bcrypt attendue")
	}
	if k, err := base64.StdEncoding.DecodeString(c.Secret); err != nil || len(k) < 32 {
		return errors.New("secret : 32 octets en base64 attendus")
	}
	if c.Until.IsZero() {
		return errors.New("until manquant")
	}
	return nil
}

// Password génère un mot de passe lisible, du genre k7m4-x9qp-2hrt
// (environ 59 bits : sans 0, o, 1, l ni i).
func Password() string {
	const alphabet = "23456789abcdefghjkmnpqrstuvwxyz"
	var b strings.Builder
	for i := 0; i < 12; i++ {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			panic(err)
		}
		b.WriteByte(alphabet[n.Int64()])
	}
	return b.String()
}

// Secret : une clé de cookie neuve.
func Secret() string {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(k)
}

// Hash : l'empreinte bcrypt d'un mot de passe.
func Hash(password string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(h), err
}

// Visit : une ligne du journal des visites.
type Visit struct {
	At     time.Time `json:"at"`
	IP     string    `json:"ip"`
	Event  string    `json:"event"` // page, login, refus, bloqué, expiré
	Method string    `json:"method,omitempty"`
	Path   string    `json:"path"`
	Status int       `json:"status,omitempty"`
}

// Gateway : le handler HTTP. Now est remplaçable pour les tests.
type Gateway struct {
	cfg   *Config
	key   []byte
	proxy *httputil.ReverseProxy
	Now   func() time.Time

	mu     sync.Mutex
	ips    map[string]*fails
	global []time.Time
	bcrypt chan struct{} // vérifications bcrypt simultanées

	logMu sync.Mutex
}

type fails struct {
	times []time.Time
	until time.Time
}

func New(cfg *Config) (*Gateway, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	key, _ := base64.StdEncoding.DecodeString(cfg.Secret)
	target, _ := url.Parse(cfg.Target)
	g := &Gateway{cfg: cfg, key: key, Now: time.Now, ips: map[string]*fails{}, bcrypt: make(chan struct{}, 2)}
	g.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			// Une seule cible, quel que soit le Host demandé.
			r.SetURL(target)
			r.Out.Host = r.In.Host
			stripCookie(r.Out)
			r.Out.Header.Del("X-Forwarded-For")
			r.Out.Header.Set("X-Forwarded-For", clientIP(r.In))
			r.Out.Header.Set("X-Forwarded-Proto", "https")
			r.Out.Header.Set("X-Forwarded-Host", r.In.Host)
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Set("X-Robots-Tag", "noindex, nofollow")
			// L'application ne peut pas écraser le cookie de la passerelle.
			var keep []string
			for _, c := range resp.Header.Values("Set-Cookie") {
				if !strings.HasPrefix(strings.TrimSpace(c), CookieName+"=") {
					keep = append(keep, c)
				}
			}
			resp.Header.Del("Set-Cookie")
			for _, c := range keep {
				resp.Header.Add("Set-Cookie", c)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			page(w, http.StatusBadGateway, "Indisponible", "La version partagée ne répond pas pour le moment. Réessaie dans un instant.", "")
		},
	}
	return g, nil
}

// Serve écoute jusqu'à l'annulation de ctx.
func Serve(ctx context.Context, cfg *Config) error {
	g, err := New(cfg)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.Listen, Handler: g,
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := g.Now()
	ip := clientIP(r)
	if !now.Before(g.cfg.Until) {
		g.log(Visit{At: now, IP: ip, Event: "expiré", Method: r.Method, Path: r.URL.Path, Status: http.StatusGone})
		page(w, http.StatusGone, "Lien expiré", "Ce partage est terminé. Demande un nouveau lien à la personne qui te l'a envoyé.", "")
		return
	}
	switch r.URL.Path {
	case prefix + "health":
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return
	case prefix + "login":
		g.login(w, r, now, ip)
		return
	}
	if strings.HasPrefix(r.URL.Path, prefix) {
		http.NotFound(w, r)
		return
	}
	if !g.authorized(r, now) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			g.log(Visit{At: now, IP: ip, Event: "refus", Method: r.Method, Path: r.URL.Path, Status: http.StatusUnauthorized})
			g.loginPage(w, http.StatusUnauthorized, r.URL.RequestURI(), "")
			return
		}
		http.Error(w, "mot de passe requis", http.StatusUnauthorized)
		return
	}
	if isPage(r) {
		g.log(Visit{At: now, IP: ip, Event: "page", Method: r.Method, Path: r.URL.Path})
	}
	g.proxy.ServeHTTP(w, r)
}

func (g *Gateway) login(w http.ResponseWriter, r *http.Request, now time.Time, ip string) {
	if r.Method == http.MethodGet {
		g.loginPage(w, http.StatusOK, safeNext(r.URL.Query().Get("next")), "")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "méthode non permise", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "formulaire illisible", http.StatusBadRequest)
		return
	}
	next := safeNext(r.PostForm.Get("next"))
	if wait := g.blocked(ip, now); wait > 0 {
		g.log(Visit{At: now, IP: ip, Event: "bloqué", Path: prefix + "login", Status: http.StatusTooManyRequests})
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		g.loginPage(w, http.StatusTooManyRequests, next, fmt.Sprintf("Trop d'essais. Réessaie dans %d min.", int(wait.Minutes())+1))
		return
	}
	g.bcrypt <- struct{}{}
	err := bcrypt.CompareHashAndPassword([]byte(g.cfg.PasswordHash), []byte(strings.TrimSpace(r.PostForm.Get("password"))))
	<-g.bcrypt
	if err != nil {
		left := g.fail(ip, now)
		g.log(Visit{At: now, IP: ip, Event: "refus", Path: prefix + "login", Status: http.StatusUnauthorized})
		msg := "Mot de passe incorrect."
		if left > 0 && left <= 3 {
			msg = fmt.Sprintf("Mot de passe incorrect. Encore %d essai(s) avant un blocage de %d min.", left, int(ipWindow.Minutes()))
		} else if left <= 0 {
			msg = fmt.Sprintf("Mot de passe incorrect. Trop d'essais : réessaie dans %d min.", int(ipWindow.Minutes()))
		}
		g.loginPage(w, http.StatusUnauthorized, next, msg)
		return
	}
	g.log(Visit{At: now, IP: ip, Event: "login", Path: prefix + "login", Status: http.StatusSeeOther})
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: g.token(g.cfg.Until), Path: "/",
		Expires: g.cfg.Until, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// ---- jeton ----

func (g *Gateway) token(exp time.Time) string {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(exp.Unix()))
	m := hmac.New(sha256.New, g.key)
	m.Write([]byte("preview-share-v1"))
	m.Write(b)
	return "v1." + base64.RawURLEncoding.EncodeToString(append(b, m.Sum(nil)...))
}

func (g *Gateway) authorized(r *http.Request, now time.Time) bool {
	for _, c := range r.Cookies() {
		if c.Name != CookieName || !strings.HasPrefix(c.Value, "v1.") {
			continue
		}
		raw, err := base64.RawURLEncoding.DecodeString(c.Value[3:])
		if err != nil || len(raw) != 8+sha256.Size {
			continue
		}
		exp := time.Unix(int64(binary.BigEndian.Uint64(raw[:8])), 0)
		if hmac.Equal([]byte(g.token(exp)), []byte(c.Value)) && now.Before(exp) && !exp.After(g.cfg.Until) {
			return true
		}
	}
	return false
}

// stripCookie retire le cookie de la passerelle avant de transmettre.
func stripCookie(r *http.Request) {
	var keep []string
	for _, c := range r.Cookies() {
		if c.Name != CookieName {
			keep = append(keep, c.Name+"="+c.Value)
		}
	}
	r.Header.Del("Cookie")
	if len(keep) > 0 {
		r.Header.Set("Cookie", strings.Join(keep, "; "))
	}
}

// ---- limite d'essais ----

func (g *Gateway) blocked(ip string, now time.Time) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.prune(now)
	if len(g.global) >= globalFails {
		return g.global[0].Add(globalWin).Sub(now)
	}
	if f := g.ips[ip]; f != nil && now.Before(f.until) {
		return f.until.Sub(now)
	}
	return 0
}

// fail note un essai raté et renvoie les essais restants pour cette IP.
func (g *Gateway) fail(ip string, now time.Time) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.global = append(g.global, now)
	f := g.ips[ip]
	if f == nil {
		f = &fails{}
		g.ips[ip] = f
	}
	f.times = append(f.times, now)
	if len(f.times) >= ipFails {
		f.until = now.Add(ipWindow)
		f.times = nil
		return 0
	}
	return ipFails - len(f.times)
}

func (g *Gateway) prune(now time.Time) {
	i := 0
	for i < len(g.global) && now.Sub(g.global[i]) >= globalWin {
		i++
	}
	g.global = g.global[i:]
	for ip, f := range g.ips {
		j := 0
		for j < len(f.times) && now.Sub(f.times[j]) >= ipWindow {
			j++
		}
		f.times = f.times[j:]
		if len(f.times) == 0 && !now.Before(f.until) {
			delete(g.ips, ip)
		}
	}
}

// ---- journal ----

func (g *Gateway) log(v Visit) {
	if g.cfg.Visits == "" {
		return
	}
	g.logMu.Lock()
	defer g.logMu.Unlock()
	if st, err := os.Stat(g.cfg.Visits); err == nil && st.Size() > maxVisitLog {
		_ = os.Rename(g.cfg.Visits, g.cfg.Visits+".1")
	}
	f, err := os.OpenFile(g.cfg.Visits, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	if len(v.Path) > 300 {
		v.Path = v.Path[:300]
	}
	b, _ := json.Marshal(v)
	f.Write(append(b, '\n'))
}

// clientIP : l'IP du visiteur donnée par Cloudflare. Seul cloudflared joint
// la passerelle (127.0.0.1) ; à défaut, l'adresse de la connexion.
func clientIP(r *http.Request) string {
	if ip := net.ParseIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); ip != nil {
		return ip.String()
	}
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return h
	}
	return r.RemoteAddr
}

// isPage : une navigation, pas une image ou un script.
func isPage(r *http.Request) bool {
	if d := r.Header.Get("Sec-Fetch-Dest"); d != "" {
		return d == "document"
	}
	return r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html")
}

// safeNext : un chemin local seulement, jamais une autre adresse.
func safeNext(n string) string {
	if n == "" || !strings.HasPrefix(n, "/") || strings.HasPrefix(n, "//") || strings.HasPrefix(n, "/\\") ||
		strings.HasPrefix(n, prefix) || strings.ContainsAny(n, "\r\n\\") {
		return "/"
	}
	return n
}
