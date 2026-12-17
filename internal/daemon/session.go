package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"preview/internal/publish"
	"preview/internal/store"
)

// Connexion persistante : un cookie de 30 jours, lié à l'IP WireGuard de
// l'appareil. Le daemon ne garde que le SHA-256 du cookie.
//
// Les previews sont sur le même site que l'interface (dev.<domaine> et
// <id>.<domaine>) : SameSite ne les sépare pas. D'où, en plus de SameSite=Strict
// et de l'absence d'attribut Domain : Origin exact sur toute action et tout
// WebSocket (guard), Sec-Fetch-Site vérifié sur toute requête qui s'appuie sur
// le cookie, et le proxy qui retire ce cookie de toute requête vers une preview.
const (
	sessionTTL   = 30 * 24 * time.Hour
	touchEvery   = time.Minute
	cookieName   = publish.SessionCookie
	sessionCache = 512
	uiHeader     = "X-Preview-UI" // posé par le script de l'interface sur chaque appel
)

type sessKey struct{}

// sessionOf rend la session de la requête, si elle s'appuie sur le cookie.
func sessionOf(r *http.Request) *store.Session {
	s, _ := r.Context().Value(sessKey{}).(*store.Session)
	return s
}

func hashCookie(v string) string {
	h := sha256.Sum256([]byte(v))
	return hex.EncodeToString(h[:])
}

// cookieAllowed dit si la requête peut ouvrir une session par cookie : elle
// arrive par le proxy (IP réelle connue), sur le nom d'hôte de l'interface.
// Servie par IP et port, l'interface ne pose pas de cookie : un cookie ne
// distingue pas les ports, il partirait aussi vers les previews.
func (u *ui) cookieAllowed(r *http.Request) (bool, string) {
	if publish.ClientIP(r) == nil {
		return false, "connexion locale"
	}
	if u.byPort {
		return false, "interface servie par IP et port : donne-lui son propre nom d'hôte (addressing: name) pour rester connecté"
	}
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if net.ParseIP(host) != nil || strings.ToLower(r.Host) != u.publicHost {
		return false, "nom d'hôte inattendu"
	}
	return true, ""
}

// openSession crée la session et pose le cookie.
func (u *ui) openSession(w http.ResponseWriter, r *http.Request) error {
	val := randomHex(32)
	now := time.Now()
	s := &store.Session{ID: randomHex(9), Hash: hashCookie(val), IP: publish.ClientIP(r).String(),
		Agent: describeAgent(r.UserAgent()), CreatedAt: now, LastSeen: now, ExpiresAt: now.Add(sessionTTL)}
	if u.d.acc != nil {
		if p, found, fresh := u.d.acc.byIP(s.IP); found && fresh {
			s.Access = p.ID
		}
	}
	if err := u.d.store.SaveSession(s); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: val, Path: "/", MaxAge: int(sessionTTL / time.Second),
		HttpOnly: true, SameSite: http.SameSiteStrictMode})
	log.Printf("interface : session %s ouverte depuis %s (%s)", s.ID, s.IP, s.Agent)
	return nil
}

func clearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
}

var errNoSession = errors.New("connexion requise")

// cookieSession retrouve la session du cookie et vérifie qu'il est présenté
// depuis l'IP qui l'a obtenu, par une requête de la page de l'interface.
func (u *ui) cookieSession(w http.ResponseWriter, r *http.Request) (*store.Session, error) {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return nil, errNoSession
	}
	if ok, _ := u.cookieAllowed(r); !ok {
		return nil, errNoSession
	}
	// Une page de preview peut faire partir une requête vers l'interface avec
	// le cookie (même site), sans Origin pour un GET : <img>, <script>, lien.
	// Le script de l'interface ajoute un en-tête que ni une balise, ni un
	// formulaire, ni un fetch no-cors ne peuvent poser ; un fetch d'une autre
	// origine qui le pose demande d'abord la permission (CORS), jamais donnée.
	// Sec-Fetch-Site en plus, quand le navigateur l'envoie (pas en http).
	if r.Header.Get(uiHeader) != "1" {
		return nil, errors.New("requête sans l'en-tête de l'interface")
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return nil, errors.New("requête venue d'un autre site")
	}
	h := hashCookie(c.Value)
	u.mu.Lock()
	s := u.sessions[h]
	u.mu.Unlock()
	if s == nil {
		s, err = u.d.store.SessionByHash(h)
		if err != nil {
			clearCookie(w)
			return nil, errors.New("session expirée : reconnecte-toi")
		}
		u.mu.Lock()
		if len(u.sessions) >= sessionCache {
			u.sessions = map[string]*store.Session{}
		}
		u.sessions[h] = s
		u.mu.Unlock()
	}
	now := time.Now()
	if now.After(s.ExpiresAt) {
		u.closeSession(s.ID, "expirée")
		clearCookie(w)
		return nil, errors.New("session expirée : reconnecte-toi")
	}
	if ip := publish.ClientIP(r).String(); ip != s.IP {
		// Cookie copié vers un autre appareil : la session est fermée.
		u.closeSession(s.ID, "présentée depuis "+ip+" au lieu de "+s.IP)
		clearCookie(w)
		return nil, errors.New("session fermée : elle a été utilisée depuis un autre appareil")
	}
	if ok, why := u.sessionAccess(s); !ok {
		u.closeSession(s.ID, why)
		clearCookie(w)
		return nil, errors.New("session fermée : " + why)
	}
	if now.Sub(s.LastSeen) > touchEvery {
		s.LastSeen = now
		_ = u.d.store.TouchSession(s.ID, now)
	}
	return s, nil
}

// track rattache une requête en cours (journal en direct) à sa session, pour
// la couper quand la session est fermée.
func (u *ui) track(id string, cancel context.CancelFunc) func() {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := u.nextStream
	u.nextStream++
	if u.streams[id] == nil {
		u.streams[id] = map[int]context.CancelFunc{}
	}
	u.streams[id][n] = cancel
	return func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		delete(u.streams[id], n)
		if len(u.streams[id]) == 0 {
			delete(u.streams, id)
		}
	}
}

// closeSession efface la session et coupe ses requêtes en cours.
func (u *ui) closeSession(id, why string) {
	_ = u.d.store.DeleteSession(id)
	u.mu.Lock()
	for h, s := range u.sessions {
		if s.ID == id {
			delete(u.sessions, h)
		}
	}
	cancels := u.streams[id]
	delete(u.streams, id)
	u.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	log.Printf("interface : session %s fermée (%s)", id, why)
}

func (u *ui) sweepSessions() {
	ids, err := u.d.store.DeleteExpiredSessions(time.Now())
	if err != nil {
		return
	}
	for _, id := range ids {
		u.closeSession(id, "expirée")
	}
}

// ---- routes ----

type sessionView struct {
	ID        string    `json:"id"`
	IP        string    `json:"ip"`
	Agent     string    `json:"agent"`
	CreatedAt time.Time `json:"created_at"`
	LastSeen  time.Time `json:"last_seen"`
	ExpiresAt time.Time `json:"expires_at"`
	Current   bool      `json:"current"`
}

// me dit comment la page est connectée : elle s'en sert au chargement pour
// retrouver une session par cookie sans redemander le mot de passe.
func (u *ui) me(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"via": "token"}
	if s := sessionOf(r); s != nil {
		out = map[string]any{"via": "cookie", "id": s.ID, "ip": s.IP, "expires_at": s.ExpiresAt}
	}
	jsonOut(w, http.StatusOK, out)
}

func (u *ui) listSessions(w http.ResponseWriter, r *http.Request) {
	all, err := u.d.store.Sessions()
	if err != nil {
		jsonErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cur := sessionOf(r)
	out := []sessionView{}
	for _, s := range all {
		if time.Now().After(s.ExpiresAt) {
			continue
		}
		out = append(out, sessionView{ID: s.ID, IP: s.IP, Agent: s.Agent, CreatedAt: s.CreatedAt, LastSeen: s.LastSeen,
			ExpiresAt: s.ExpiresAt, Current: cur != nil && cur.ID == s.ID})
	}
	jsonOut(w, http.StatusOK, out)
}

func (u *ui) revokeSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("sid")
	all, _ := u.d.store.Sessions()
	for _, s := range all {
		if s.ID == id {
			u.closeSession(id, "déconnectée depuis l'interface")
			if cur := sessionOf(r); cur != nil && cur.ID == id {
				clearCookie(w)
			}
			jsonOut(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
	}
	jsonErr(w, http.StatusNotFound, "session inconnue")
}

func (u *ui) revokeOthers(w http.ResponseWriter, r *http.Request) {
	cur := sessionOf(r)
	all, _ := u.d.store.Sessions()
	n := 0
	for _, s := range all {
		if cur == nil || s.ID != cur.ID {
			u.closeSession(s.ID, "déconnectée depuis l'interface (toutes les autres)")
			n++
		}
	}
	jsonOut(w, http.StatusOK, map[string]int{"closed": n})
}

// describeAgent résume le User-Agent : navigateur et système, rien d'autre.
func describeAgent(ua string) string {
	browser := "Navigateur"
	switch {
	case strings.Contains(ua, "Firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "Chrome/") || strings.Contains(ua, "CriOS/"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari/"):
		browser = "Safari"
	}
	system := ""
	switch {
	case strings.Contains(ua, "Android"):
		system = "Android"
	case strings.Contains(ua, "iPhone"):
		system = "iPhone"
	case strings.Contains(ua, "iPad"):
		system = "iPad"
	case strings.Contains(ua, "Windows"):
		system = "Windows"
	case strings.Contains(ua, "Mac OS X"):
		system = "Mac"
	case strings.Contains(ua, "Linux"):
		system = "Linux"
	}
	if system == "" {
		return browser
	}
	return browser + " · " + system
}
