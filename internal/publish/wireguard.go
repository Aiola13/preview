package publish

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Proxy publie les previews sur l'IP WireGuard, par un reverse proxy HTTP
// (WebSocket compris) intégré au daemon.
//
// En adressage par nom (ByPort faux), un seul listener sur ListenIP:HTTPPort
// choisit la preview d'après l'en-tête Host : <id>.<BaseDomain>. En adressage
// par port, chaque preview a son listener sur ListenIP:<son port>.
type Proxy struct {
	ListenIP   string
	HTTPPort   int
	BaseDomain string
	ByPort     bool
	Allow      *net.IPNet
	// OnRequest est appelé à chaque requête vers une preview (dernière activité).
	OnRequest func(label string)
	// Gate décide, d'après l'IP de la connexion, si elle peut joindre ce
	// label (l'interface comprise). Rend "" pour laisser passer, sinon la
	// raison du refus. Nil : tout le réseau autorisé passe.
	Gate func(ip net.IP, label string) string

	ctx      context.Context
	mu       sync.RWMutex
	handlers map[string]http.Handler        // label -> servi dans le process (l'interface)
	routes   map[string]int                 // label -> port local
	proxies  map[int]*httputil.ReverseProxy // port local -> proxy
	byPort   map[string]*portListener       // adressage par port : label -> listener
}

type portListener struct {
	port   int
	cancel context.CancelFunc
}

func (p *Proxy) Mode() string { return "wireguard" }

func (p *Proxy) URL(r Route) (string, string) {
	if p.ByPort {
		return fmt.Sprintf("http://%s:%d", p.ListenIP, r.Port), p.ListenIP
	}
	host := r.Label + "." + p.BaseDomain
	if p.HTTPPort != 80 {
		return fmt.Sprintf("http://%s:%d", host, p.HTTPPort), host
	}
	return "http://" + host, host
}

// Start lance le listener principal. S'il ne peut pas écouter (wg0 pas encore
// monté), il réessaie toutes les 5 secondes jusqu'à l'arrêt du daemon.
func (p *Proxy) Start(ctx context.Context) {
	p.ctx = ctx
	p.mu.Lock()
	if p.routes == nil {
		p.routes = map[string]int{}
		p.proxies = map[int]*httputil.ReverseProxy{}
		p.byPort = map[string]*portListener{}
	}
	p.mu.Unlock()
	if p.ByPort {
		return
	}
	go p.serve(ctx, net.JoinHostPort(p.ListenIP, strconv.Itoa(p.HTTPPort)), http.HandlerFunc(p.serveHost))
}

func (p *Proxy) serve(ctx context.Context, addr string, h http.Handler) {
	srv := &http.Server{Handler: p.guard(h), ReadHeaderTimeout: 30 * time.Second}
	warned := false
	for {
		l, err := net.Listen("tcp", addr)
		if err == nil {
			log.Printf("proxy : écoute sur %s", addr)
			go func() {
				<-ctx.Done()
				sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_ = srv.Shutdown(sctx)
			}()
			if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("proxy %s : %v", addr, err)
			}
			return
		}
		if !warned {
			log.Printf("proxy : impossible d'écouter sur %s (%v), nouvel essai toutes les 5 s", addr, err)
			warned = true
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// SessionCookie est le cookie de session de l'interface. Le proxy ne le
// transmet jamais à une preview.
const SessionCookie = "preview_session"

type clientKey struct{}

// ClientIP rend l'IP de la connexion reçue par le proxy : celle de l'appareil
// WireGuard, que WireGuard empêche d'usurper. Nil si la requête n'est pas
// passée par le proxy (listener local de l'interface, tests).
func ClientIP(r *http.Request) net.IP {
	ip, _ := r.Context().Value(clientKey{}).(net.IP)
	return ip
}

// guard refuse toute connexion qui ne vient pas du réseau WireGuard, retient
// l'IP de la connexion et jette les en-têtes de transfert envoyés par le
// client : seule l'IP de la connexion fait foi.
func (p *Proxy) guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(host)
		if ip == nil || (p.Allow != nil && !p.Allow.Contains(ip)) {
			http.Error(w, "accès refusé", http.StatusForbidden)
			return
		}
		for _, k := range []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Forwarded"} {
			r.Header.Del(k)
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey{}, ip)))
	})
}

// ServeHTTP passe par les mêmes contrôles que les listeners du proxy (tests).
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.guard(http.HandlerFunc(p.serveHost)).ServeHTTP(w, r)
}

// Handle sert un label dans le process, sans repasser par TCP : l'interface
// garde ainsi l'IP réelle de l'appareil.
func (p *Proxy) Handle(label string, h http.Handler) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.handlers == nil {
		p.handlers = map[string]http.Handler{}
	}
	p.handlers[label] = h
}

// stripCookie retire un cookie de l'en-tête Cookie, en gardant les autres.
func stripCookie(hd http.Header, name string) {
	var keep []string
	for _, line := range hd.Values("Cookie") {
		for _, part := range strings.Split(line, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if n, _, _ := strings.Cut(part, "="); strings.TrimSpace(n) == name {
				continue
			}
			keep = append(keep, part)
		}
	}
	hd.Del("Cookie")
	if len(keep) > 0 {
		hd.Set("Cookie", strings.Join(keep, "; "))
	}
}

// labelOf extrait l'identifiant de la preview du nom d'hôte demandé.
func (p *Proxy) labelOf(hostport string) string {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	label, ok := strings.CutSuffix(host, "."+p.BaseDomain)
	if !ok || strings.Contains(label, ".") {
		return ""
	}
	return label
}

// denied applique Gate avant toute autre réponse : un invité n'apprend même
// pas quelles previews existent.
func (p *Proxy) denied(w http.ResponseWriter, r *http.Request, label string) bool {
	if p.Gate == nil {
		return false
	}
	why := p.Gate(ClientIP(r), label)
	if why == "" {
		return false
	}
	page(w, http.StatusForbidden, "Accès refusé", html.EscapeString(why))
	return true
}

func (p *Proxy) serveHost(w http.ResponseWriter, r *http.Request) {
	label := p.labelOf(r.Host)
	if p.denied(w, r, label) {
		return
	}
	p.mu.RLock()
	port, ok := p.routes[label]
	_, local := p.handlers[label]
	p.mu.RUnlock()
	ok = ok || local
	if !ok {
		page(w, http.StatusNotFound, "Aucune preview ici",
			fmt.Sprintf("Aucune preview ne s'appelle « %s ». Lance <code>preview ls</code> pour voir les adresses.", html.EscapeString(label)))
		return
	}
	p.forward(w, r, label, port)
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, label string, port int) {
	p.mu.RLock()
	h := p.handlers[label]
	p.mu.RUnlock()
	if h != nil {
		h.ServeHTTP(w, r)
		return
	}
	if p.OnRequest != nil {
		p.OnRequest(label)
	}
	p.proxyFor(label, port).ServeHTTP(w, r)
}

func (p *Proxy) proxyFor(label string, port int) *httputil.ReverseProxy {
	p.mu.RLock()
	rp := p.proxies[port]
	p.mu.RUnlock()
	if rp != nil {
		return rp
	}
	target, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
	rp = &httputil.ReverseProxy{
		// Le nom d'hôte d'origine est conservé : le serveur de dev doit
		// l'autoriser (PREVIEW_HOST). WebSocket : géré par ReverseProxy.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			stripCookie(pr.Out.Header, SessionCookie)
		},
		FlushInterval: -1, // pas de tampon : SSE et réponses en flux
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			page(w, http.StatusBadGateway, "La preview ne répond pas",
				fmt.Sprintf("La preview « %s » ne répond pas sur le port %d. Lance <code>preview status</code> ou <code>preview logs</code>.", html.EscapeString(label), port))
		},
	}
	p.mu.Lock()
	p.proxies[port] = rp
	p.mu.Unlock()
	return rp
}

func (p *Proxy) Publish(_ context.Context, r Route) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.routes[r.Label] = r.Port
	if !p.ByPort {
		return nil
	}
	if pl, ok := p.byPort[r.Label]; ok {
		if pl.port == r.Port {
			return nil
		}
		pl.cancel()
	}
	ctx, cancel := context.WithCancel(p.ctx)
	p.byPort[r.Label] = &portListener{port: r.Port, cancel: cancel}
	label, port := r.Label, r.Port
	go p.serve(ctx, net.JoinHostPort(p.ListenIP, strconv.Itoa(port)), http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if p.denied(w, req, label) {
			return
		}
		p.forward(w, req, label, port)
	}))
	return nil
}

func (p *Proxy) Unpublish(_ context.Context, label string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if port, ok := p.routes[label]; ok {
		delete(p.proxies, port)
	}
	delete(p.routes, label)
	if pl, ok := p.byPort[label]; ok {
		pl.cancel()
		delete(p.byPort, label)
	}
	return nil
}

func (p *Proxy) Sync(ctx context.Context, routes []Route) error {
	want := map[string]bool{}
	for _, r := range routes {
		want[r.Label] = true
		if err := p.Publish(ctx, r); err != nil {
			return err
		}
	}
	p.mu.RLock()
	var stale []string
	for l := range p.routes {
		if !want[l] {
			stale = append(stale, l)
		}
	}
	p.mu.RUnlock()
	for _, l := range stale {
		_ = p.Unpublish(ctx, l)
	}
	return nil
}

func page(w http.ResponseWriter, code int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>%s</title><body style="font:16px system-ui;max-width:40em;margin:3em auto;padding:0 1em">
<h1 style="font-size:1.3em">%s</h1><p>%s</p></body>`, html.EscapeString(title), html.EscapeString(title), body)
}
