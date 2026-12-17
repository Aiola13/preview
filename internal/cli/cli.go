// Package cli est la commande `preview`. Elle parle au daemon par socket Unix.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"

	"preview/internal/api"
	"preview/internal/config"
	"preview/internal/daemon"
	"preview/internal/daemonconf"
	"preview/internal/gateway"
	"preview/internal/names"
	"preview/internal/sandbox"
)

const usage = `preview : environnements de test pour agents IA

  preview init [--type web|artifact]  crée un preview.yml à compléter
  preview up                          installe, lance ou compile, puis affiche l'URL
  preview reload [--setup]            relance ou recompile, sans refaire setup sauf avec --setup
  preview status                      état de la preview du dossier courant
  preview logs [-f] [-n 100]          journal de la preview du dossier courant
  preview check [--path /x]           ouvre la preview (ordinateur et mobile) : captures, erreurs console et réseau
  preview ls                          toutes les previews
  preview down                        arrête, libère le port et la route
  preview gc                          nettoie les previews dont le worktree a disparu
  preview clean [--apply] [--grace 7] vieux builds, images, worktrees fusionnés : simulation sans --apply
  preview share [--for 24h] [--password x] [--status]
                                      partage public de la version figée (dernier commit, section share
                                      de preview.yml), derrière un mot de passe, 7 jours au plus
  preview unshare [--all]             coupe le partage de cette preview (ou tous)
  preview password [--stdin]          choisit le mot de passe de l'interface web
  preview daemon                      lance le daemon (service systemd)

--json est disponible partout. Le code de sortie est non nul en cas d'échec,
avec les dernières lignes du journal sur stderr.
`

type cmd struct {
	fs     *flag.FlagSet
	json   bool
	stdout io.Writer
	stderr io.Writer
}

func Main(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Print(usage)
		return 0
	}
	name, rest := args[0], args[1:]
	if name == "sandbox" {
		// Commande interne, lancée par le daemon dans le conteneur d'un partage :
		// verrouille le réseau, abandonne les capacités, puis exécute le reste.
		if len(rest) > 0 && rest[0] == "--" {
			rest = rest[1:]
		}
		err := sandbox.Exec(rest)
		fmt.Fprintln(os.Stderr, "preview sandbox :", err)
		return 126
	}
	c := &cmd{fs: flag.NewFlagSet("preview "+name, flag.ContinueOnError), stdout: os.Stdout, stderr: os.Stderr}
	c.fs.SetOutput(os.Stderr)
	c.fs.BoolVar(&c.json, "json", false, "sortie JSON")

	switch name {
	case "daemon":
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		if err := daemon.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "preview daemon :", err)
			return 1
		}
		return 0
	case "init":
		typ := c.fs.String("type", "web", "web ou artifact")
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		return c.init(*typ)
	case "up", "reload", "status", "down":
		setup := false
		if name == "reload" {
			c.fs.BoolVar(&setup, "setup", false, "refaire setup avant de relancer")
		}
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		root, err := findRoot()
		if err != nil {
			return c.fail(err, nil)
		}
		if name == "up" || name == "reload" {
			fmt.Fprintf(c.stderr, "preview : %s de %s…\n", name, root)
		}
		resp, err := call(name, api.Request{Path: root, Setup: setup, PathEnv: os.Getenv("PATH")})
		return c.show(name, resp, err)
	case "ls", "gc":
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		resp, err := call(name, api.Request{})
		return c.show(name, resp, err)
	case "check":
		var paths stringList
		c.fs.Var(&paths, "path", "page à ouvrir, répétable (par défaut : check.paths, sinon /)")
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		root, err := findRoot()
		if err != nil {
			return c.fail(err, nil)
		}
		fmt.Fprintf(c.stderr, "preview : check de %s…\n", root)
		resp, err := call(name, api.Request{Path: root, Paths: paths, PathEnv: os.Getenv("PATH")})
		if err != nil {
			return c.fail(err, nil)
		}
		if c.json {
			return c.printJSON(resp, resp.OK)
		}
		if resp.Check == nil {
			return c.fail(errors.New(resp.Error), resp.LogTail)
		}
		c.checkReport(resp.Check)
		if !resp.OK {
			fmt.Fprintln(c.stderr, "erreur :", resp.Error)
			return 1
		}
		return 0
	case "clean":
		apply := c.fs.Bool("apply", false, "supprimer vraiment (sans : simulation)")
		grace := c.fs.Int("grace", -1, "délai des worktrees en jours (par défaut : config du daemon)")
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		req := api.Request{Apply: *apply}
		if *grace >= 0 {
			req.GraceDays = grace
		}
		resp, err := call(name, req)
		return c.show(name, resp, err)
	case "share":
		forF := c.fs.String("for", "", "durée : 30m, 2h, 24h (par défaut), 3d ; 7 jours au plus")
		pwF := c.fs.String("password", "", "mot de passe choisi, 8 caractères au moins (par défaut : généré)")
		noWait := c.fs.Bool("no-wait", false, "rendre la main sans attendre le lien")
		status := c.fs.Bool("status", false, "montrer le partage en cours, sans rien ouvrir")
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		root, err := findRoot()
		if err != nil {
			return c.fail(err, nil)
		}
		if *status {
			return c.shareStatus(root)
		}
		return c.share(root, *forF, *pwF, *noWait)
	case "unshare":
		all := c.fs.Bool("all", false, "couper tous les partages")
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		req := api.Request{All: *all}
		if !*all {
			root, err := findRoot()
			if err != nil {
				return c.fail(err, nil)
			}
			req.Path = root
		}
		resp, err := call("unshare", req)
		if err != nil {
			return c.fail(err, nil)
		}
		if c.json {
			return c.printJSON(resp, resp.OK)
		}
		if !resp.OK {
			return c.fail(errors.New(resp.Error), nil)
		}
		if len(resp.Removed) == 0 {
			fmt.Fprintln(c.stdout, "aucun partage en cours")
		}
		for _, r := range resp.Removed {
			fmt.Fprintln(c.stdout, "partage coupé :", r)
		}
		return 0
	case "gateway":
		// Commande interne : la passerelle d'un partage, lancée par le daemon.
		conf := c.fs.String("config", "", "fichier de configuration de la passerelle")
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		cfg, err := gateway.Load(*conf)
		if err != nil {
			fmt.Fprintln(os.Stderr, "preview gateway :", err)
			return 1
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
		defer stop()
		if err := gateway.Serve(ctx, cfg); err != nil {
			fmt.Fprintln(os.Stderr, "preview gateway :", err)
			return 1
		}
		return 0
	case "password":
		stdin := c.fs.Bool("stdin", false, "lire le mot de passe sur l'entrée standard")
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		return c.password(*stdin)
	case "logs":
		follow := c.fs.Bool("f", false, "suivre le journal en direct")
		n := c.fs.Int("n", 100, "nombre de lignes")
		if err := c.fs.Parse(rest); err != nil {
			return 2
		}
		return c.logs(*follow, *n)
	}
	fmt.Fprintf(os.Stderr, "commande inconnue : %s\n\n%s", name, usage)
	return 2
}

// findRoot remonte depuis le dossier courant jusqu'au preview.yml. À défaut,
// la racine du dépôt git, ou le dossier courant.
func findRoot() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for d := wd; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, config.FileName)); err == nil {
			return d, nil
		}
		if filepath.Dir(d) == d {
			break
		}
	}
	if top := gitTop(wd); top != "" {
		return top, nil
	}
	return wd, nil
}

func gitTop(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// projectName : nom du dépôt principal (aussi depuis un worktree), sinon du dossier.
func projectName(dir string) string {
	if out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output(); err == nil {
		common := strings.TrimSpace(string(out))
		if filepath.Base(common) == ".git" {
			return names.Label(filepath.Base(filepath.Dir(common)))
		}
		return names.Label(strings.TrimSuffix(filepath.Base(common), ".git"))
	}
	return names.Label(filepath.Base(dir))
}

func (c *cmd) init(typ string) int {
	if typ != config.TypeWeb && typ != config.TypeArtifact {
		return c.fail(fmt.Errorf("type inconnu %q (web ou artifact)", typ), nil)
	}
	wd, _ := os.Getwd()
	root := gitTop(wd)
	if root == "" {
		root = wd
	}
	path := filepath.Join(root, config.FileName)
	if _, err := os.Stat(path); err == nil {
		return c.fail(fmt.Errorf("%s existe déjà", path), nil)
	}
	name := projectName(root)
	if name == "" {
		name = "projet"
	}
	if err := os.WriteFile(path, []byte(config.Template(name, typ)), 0o644); err != nil {
		return c.fail(err, nil)
	}
	if c.json {
		return c.printJSON(map[string]any{"ok": true, "path": path}, true)
	}
	fmt.Fprintf(c.stdout, "%s créé : complète-le, puis lance `preview up`\n", path)
	return 0
}

// ---- client du socket ----

func httpClient() *http.Client {
	sock := api.SocketPath()
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
}

func daemonErr(err error) error {
	return fmt.Errorf("le daemon ne répond pas sur %s (%v) : vérifie `systemctl status preview`", api.SocketPath(), err)
}

func call(name string, req api.Request) (*api.Response, error) {
	body, _ := json.Marshal(req)
	resp, err := httpClient().Post("http://preview/"+name, "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, daemonErr(err)
	}
	defer resp.Body.Close()
	var out api.Response
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("réponse illisible du daemon (HTTP %d) : %v", resp.StatusCode, err)
	}
	return &out, nil
}

// ---- affichage ----

func (c *cmd) printJSON(v any, ok bool) int {
	enc := json.NewEncoder(c.stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
	if ok {
		return 0
	}
	return 1
}

func (c *cmd) fail(err error, tail []string) int {
	if c.json {
		return c.printJSON(api.Response{Error: err.Error(), LogTail: tail}, false)
	}
	fmt.Fprintln(c.stderr, "erreur :", err)
	if len(tail) > 0 {
		fmt.Fprintln(c.stderr, "--- dernières lignes du journal ---")
		for _, l := range tail {
			fmt.Fprintln(c.stderr, l)
		}
	}
	return 1
}

func (c *cmd) show(name string, resp *api.Response, err error) int {
	if err != nil {
		return c.fail(err, nil)
	}
	ok := resp.OK && (name != "status" || resp.Preview == nil || resp.Preview.State != "failed")
	if c.json {
		return c.printJSON(resp, ok)
	}
	if !resp.OK {
		return c.fail(errors.New(resp.Error), resp.LogTail)
	}
	switch name {
	case "up", "reload":
		p := resp.Preview
		if p.Type == config.TypeArtifact {
			if len(p.Builds) > 0 {
				b := p.Builds[0]
				fmt.Fprintf(c.stderr, "preview : %s compilé en %s (commit %s)\n", p.ID, time.Duration(b.DurationMS)*time.Millisecond, b.Commit)
				for _, f := range b.Files {
					fmt.Fprintln(c.stdout, f.Local)
				}
			}
			return 0
		}
		fmt.Fprintf(c.stderr, "preview : %s prêt (port %d)\n", p.ID, p.Port)
		fmt.Fprintln(c.stdout, p.URL)
	case "status":
		c.status(resp.Preview)
		if !ok {
			return c.fail(fmt.Errorf("la preview %s est en échec : %s", resp.Preview.ID, resp.Preview.LastError), resp.LogTail)
		}
	case "ls":
		c.list(resp.Previews)
	case "clean":
		c.cleanReport(resp.Clean)
		if !resp.OK {
			return 1
		}
	case "down", "gc":
		if len(resp.Removed) == 0 {
			fmt.Fprintln(c.stdout, "rien à nettoyer")
		}
		for _, r := range resp.Removed {
			fmt.Fprintln(c.stdout, "supprimé :", r)
		}
	}
	return 0
}

func (c *cmd) status(p *api.Preview) {
	w := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "id\t%s\n", p.ID)
	fmt.Fprintf(w, "état\t%s\n", p.State)
	if p.URL != "" {
		fmt.Fprintf(w, "url\t%s\n", p.URL)
	}
	fmt.Fprintf(w, "projet\t%s (branche %s, type %s)\n", p.Project, p.Branch, p.Type)
	if p.MemoryBytes > 0 {
		fmt.Fprintf(w, "mémoire\t%s / %s\n", human(p.MemoryBytes), human(p.MemoryMax))
	}
	if p.CPULimit > 0 {
		fmt.Fprintf(w, "cpu\t%s / %g cœurs\n", cpuText(p.CPUPercent), p.CPULimit)
	}
	fmt.Fprintf(w, "activité\t%s\n", ago(p.LastActivity))
	fmt.Fprintf(w, "dossier\t%s\n", p.Path)
	fmt.Fprintf(w, "unité\t%s\n", p.Unit)
	if p.LastError != "" {
		fmt.Fprintf(w, "erreur\t%s\n", p.LastError)
	}
	for i, b := range p.Builds {
		if i == 0 {
			fmt.Fprintln(w, "builds\t")
		}
		fmt.Fprintf(w, "  %s\t%s, commit %s, %s, %s\n", b.ID, b.Status, b.Commit, time.Duration(b.DurationMS)*time.Millisecond, human(b.Size))
		for _, f := range b.Files {
			fmt.Fprintf(w, "\t  %s (%s)\n", f.Local, human(f.Size))
		}
	}
	w.Flush()
}

func (c *cmd) list(ps []*api.Preview) {
	if len(ps) == 0 {
		fmt.Fprintln(c.stdout, "aucune preview")
		return
	}
	w := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tPROJET\tBRANCHE\tTYPE\tÉTAT\tMÉMOIRE\tCPU\tACTIVITÉ\tURL")
	for _, p := range ps {
		mem := "-"
		if p.MemoryBytes > 0 {
			mem = human(p.MemoryBytes)
		}
		u := p.URL
		if u == "" {
			u = "-"
		}
		cpu := "-"
		if p.CPULimit > 0 {
			cpu = cpuText(p.CPUPercent)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.ID, p.Project, p.Branch, p.Type, p.State, mem, cpu, ago(p.LastActivity), u)
	}
	w.Flush()
}

func (c *cmd) logs(follow bool, n int) int {
	root, err := findRoot()
	if err != nil {
		return c.fail(err, nil)
	}
	q := url.Values{"path": {root}, "lines": {strconv.Itoa(n)}}
	if follow {
		q.Set("follow", "1")
	}
	resp, err := httpClient().Get("http://preview/logs?" + q.Encode())
	if err != nil {
		return c.fail(daemonErr(err), nil)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(resp.Body)
		return c.fail(errors.New(strings.TrimSpace(string(msg))), nil)
	}
	if c.json {
		data, _ := io.ReadAll(resp.Body)
		lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		return c.printJSON(map[string]any{"ok": true, "lines": lines}, true)
	}
	_, _ = io.Copy(c.stdout, resp.Body)
	return 0
}

func human(b int64) string {
	switch {
	case b <= 0:
		return "-"
	case b >= 1<<30:
		return fmt.Sprintf("%.1f Go", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%d Mo", b>>20)
	}
	return fmt.Sprintf("%d Ko", b>>10)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "à l'instant"
	case d < time.Hour:
		return fmt.Sprintf("il y a %d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("il y a %d h", int(d.Hours()))
	}
	return fmt.Sprintf("il y a %d j", int(d.Hours()/24))
}

// password enregistre l'empreinte bcrypt du mot de passe de l'interface.
// Le daemon la relit à chaque connexion : pas besoin de le redémarrer.
func (c *cmd) password(fromStdin bool) int {
	var pw []byte
	if fromStdin {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 4096))
		if err != nil {
			return c.fail(err, nil)
		}
		pw = bytes.TrimRight(data, "\r\n")
	} else {
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			return c.fail(errors.New("pas de terminal : utilise ssh -t, ou --stdin"), nil)
		}
		defer tty.Close()
		read := func(prompt string) ([]byte, error) {
			fmt.Fprint(tty, prompt)
			b, err := term.ReadPassword(int(tty.Fd()))
			fmt.Fprintln(tty)
			return b, err
		}
		a, err := read("Mot de passe de l'interface : ")
		if err != nil {
			return c.fail(err, nil)
		}
		b, err := read("Encore une fois : ")
		if err != nil {
			return c.fail(err, nil)
		}
		if !bytes.Equal(a, b) {
			return c.fail(errors.New("les deux saisies diffèrent"), nil)
		}
		pw = a
	}
	if len(pw) < 12 {
		return c.fail(errors.New("12 caractères au moins"), nil)
	}
	hash, err := bcrypt.GenerateFromPassword(pw, 12)
	if err != nil {
		return c.fail(err, nil)
	}
	path := daemonconf.PasswordPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return c.fail(err, nil)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(hash, '\n'), 0o600); err != nil {
		return c.fail(err, nil)
	}
	if err := os.Rename(tmp, path); err != nil {
		return c.fail(err, nil)
	}
	url := ""
	if dc, err := daemonconf.Load(); err == nil {
		url = dc.UIURL()
	}
	fmt.Fprintf(c.stdout, "mot de passe enregistré. Interface : %s\n", url)
	return 0
}

// cpuText : 100 % = un cœur.
func cpuText(pct float64) string {
	if pct < 0.5 {
		return "0 %"
	}
	return fmt.Sprintf("%.0f %%", pct)
}

func (c *cmd) cleanReport(r *api.CleanReport) {
	if r == nil {
		return
	}
	if !r.Applied {
		fmt.Fprintln(c.stdout, "Simulation : rien n'est supprimé. Relance avec --apply pour supprimer.")
	}
	fmt.Fprintln(c.stdout)
	w := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	if len(r.Remove) == 0 {
		fmt.Fprintln(w, "Rien à supprimer.")
	} else {
		title := "À SUPPRIMER"
		if r.Applied {
			title = "SUPPRIMÉ"
		}
		fmt.Fprintf(w, "%s\tCIBLE\tTAILLE\tRAISON\n", title)
		for _, it := range r.Remove {
			why := it.Reason
			if it.Error != "" {
				why = "ÉCHEC : " + it.Error
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", it.Kind, it.Target, human(it.Size), why)
		}
		fmt.Fprintf(w, "total\t\t%s\t\n", human(r.Size))
	}
	if len(r.Keep) > 0 {
		fmt.Fprintln(w, "\t\t\t")
		fmt.Fprintln(w, "GARDÉ\tCIBLE\t\tRAISON")
		for _, it := range r.Keep {
			fmt.Fprintf(w, "%s\t%s\t\t%s\n", it.Kind, it.Target, it.Reason)
		}
	}
	w.Flush()
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func (c *cmd) checkReport(r *api.CheckReport) {
	fmt.Fprintf(c.stdout, "%s (%s)\n\n", r.ID, r.URL)
	w := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TAILLE\tPAGE\tHTTP\tERREURS\tAVERT.\tCAPTURE")
	for _, p := range r.Pages {
		fmt.Fprintf(w, "%s %dx%d\t%s\t%d\t%d\t%d\t%s\n", p.Viewport, p.Width, p.Height, p.Path, p.Status, len(p.Errors), len(p.Warnings), p.Screenshot)
	}
	w.Flush()
	for _, p := range r.Pages {
		for _, m := range p.Errors {
			line := fmt.Sprintf("[%s %s] %s : %s", p.Viewport, p.Path, m.Kind, firstLine(m.Text))
			if m.URL != "" {
				line += " (" + m.URL + ")"
			}
			fmt.Fprintln(c.stdout, "  erreur  "+line)
		}
	}
	// Les avertissements sont souvent identiques d'une taille à l'autre : une fois chacun.
	seen := map[string]bool{}
	for _, p := range r.Pages {
		for _, m := range p.Warnings {
			if t := firstLine(m.Text); !seen[t] {
				seen[t] = true
				fmt.Fprintln(c.stdout, "  avert.  "+t)
			}
		}
	}
	if r.Errors == 0 {
		fmt.Fprintln(c.stdout, "\nAucune erreur.")
	}
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	if len(l) > 300 {
		l = l[:300] + "…"
	}
	return l
}
