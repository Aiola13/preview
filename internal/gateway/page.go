package gateway

import (
	"html/template"
	"net/http"
	"time"
	_ "time/tzdata" // heure de Paris même sans /usr/share/zoneinfo
)

const css = `:root{color-scheme:light dark;--bg:#f6f6f4;--fg:#1b1b19;--mute:#5d5d58;--card:#fff;--line:#d6d6d0;--acc:#2f5bd3;--accfg:#fff;--err:#a3261c}
@media (prefers-color-scheme:dark){:root{--bg:#141413;--fg:#ececea;--mute:#a6a6a0;--card:#1e1e1c;--line:#3a3a36;--acc:#8aa8ff;--accfg:#0d1430;--err:#ff8f84}}
*{box-sizing:border-box}body{margin:0;min-height:100vh;display:grid;place-items:center;background:var(--bg);color:var(--fg);font:16px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif;padding:24px}
main{width:100%;max-width:360px;background:var(--card);border:1px solid var(--line);border-radius:12px;padding:28px}
h1{font-size:1.25rem;margin:0 0 6px}p{margin:0 0 18px;color:var(--mute)}label{display:block;font-weight:600;margin-bottom:6px}
input{width:100%;min-height:44px;font:inherit;padding:8px 12px;border:1px solid var(--line);border-radius:8px;background:var(--bg);color:var(--fg)}
input:focus-visible,button:focus-visible{outline:3px solid var(--acc);outline-offset:2px}
button{margin-top:14px;width:100%;min-height:44px;font:inherit;font-weight:600;border:0;border-radius:8px;background:var(--acc);color:var(--accfg);cursor:pointer}
.err{color:var(--err);font-weight:600;margin:12px 0 0}small{display:block;margin-top:18px;color:var(--mute)}`

var tpl = template.Must(template.New("p").Parse(`<!doctype html>
<html lang="fr"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow"><title>{{.Title}}</title><style>` + css + `</style></head>
<body><main><h1>{{.Title}}</h1><p>{{.Text}}</p>
{{if .Form}}<form method="post" action="/__preview/login">
<input type="hidden" name="next" value="{{.Next}}">
<label for="pw">Mot de passe</label>
<input id="pw" name="password" type="password" autocomplete="current-password" autocapitalize="none" spellcheck="false" required autofocus{{if .Err}} aria-invalid="true" aria-describedby="err"{{end}}>
{{if .Err}}<p class="err" id="err" role="alert">{{.Err}}</p>{{end}}
<button type="submit">Ouvrir</button></form>
<small>Accès ouvert jusqu'au {{.Until}}.</small>{{end}}
</main></body></html>`))

type pageData struct {
	Title, Text, Next, Err, Until string
	Form                          bool
}

func headers(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Robots-Tag", "noindex, nofollow")
}

func page(w http.ResponseWriter, code int, title, text, _ string) {
	headers(w)
	w.WriteHeader(code)
	_ = tpl.Execute(w, pageData{Title: title, Text: text})
}

func (g *Gateway) loginPage(w http.ResponseWriter, code int, next, msg string) {
	headers(w)
	w.WriteHeader(code)
	paris, err := time.LoadLocation("Europe/Paris")
	if err != nil {
		paris = time.UTC
	}
	_ = tpl.Execute(w, pageData{Title: "Accès protégé", Form: true, Next: safeNext(next), Err: msg,
		Text:  "Cette version de test est privée. Entre le mot de passe qu'on t'a donné.",
		Until: g.cfg.Until.In(paris).Format("02/01/2006 à 15:04")})
}
