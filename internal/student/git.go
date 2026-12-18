package student

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Backend : le programme fourni par git pour le protocole HTTP « smart ».
var Backend = "/usr/lib/git-core/git-http-backend"

// Git sert les dépôts d'un accès, et seulement les siens : Dir est le
// dossier de ses dépôts, choisi par le daemon d'après l'IP de la connexion.
// Aucun hook n'est jamais exécuté : un push ne lance aucun code hors du
// conteneur de build.
type Git struct {
	Dir    string // <état>/students/<accès>/repos
	MaxMB  int    // taille d'un dépôt
	User   string // nom de l'accès, pour REMOTE_USER
	Create func(project string) error
	// Pushed est appelé après chaque push accepté, avec les branches avant
	// et après (nom -> commit).
	Pushed func(project string, before, after map[string]string)
}

// Repo : chemin du dépôt nu d'un projet.
func (g *Git) Repo(project string) string { return filepath.Join(g.Dir, project+".git") }

// ServeHTTP traite /git/<projet>.git/… : seulement le protocole smart
// (info/refs, git-upload-pack, git-receive-pack), jamais les fichiers du dépôt.
func (g *Git) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/git/")
	project, op, ok2 := strings.Cut(rest, ".git/")
	if !ok || !ok2 || !ValidProject(project) {
		gitError(w, http.StatusNotFound, "dépôt inconnu : l'adresse est http://<hôte>/git/<projet>.git (minuscules, chiffres, tirets)")
		return
	}
	var service string
	switch {
	case r.Method == http.MethodGet && op == "info/refs":
		service = r.URL.Query().Get("service")
	case r.Method == http.MethodPost && (op == "git-upload-pack" || op == "git-receive-pack"):
		service = op
		// Type exact : une page web ne peut pas l'envoyer sans requête
		// préalable CORS, que le daemon n'accorde jamais.
		if r.Header.Get("Content-Type") != "application/x-"+op+"-request" {
			gitError(w, http.StatusUnsupportedMediaType, "type de requête inattendu")
			return
		}
	default:
		gitError(w, http.StatusNotFound, "seul le protocole git « smart » est servi")
		return
	}
	if service != "git-upload-pack" && service != "git-receive-pack" {
		gitError(w, http.StatusForbidden, "client git trop ancien : protocole smart obligatoire")
		return
	}
	repo := g.Repo(project)
	if _, err := os.Stat(repo); err != nil {
		if service != "git-receive-pack" {
			gitError(w, http.StatusNotFound, "dépôt "+project+" inconnu : pousse-le d'abord (git push)")
			return
		}
		if err := g.Create(project); err != nil {
			gitError(w, http.StatusForbidden, err.Error())
			return
		}
	}
	push := service == "git-receive-pack" && r.Method == http.MethodPost
	var before map[string]string
	if push {
		if size := DirSize(repo); size > int64(g.MaxMB)<<20 {
			gitError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("dépôt %s plein (%d Mo au plus) : supprime-le depuis la page étudiant, puis pousse à nouveau", project, g.MaxMB))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, int64(g.MaxMB)<<20+1<<20)
		before = Branches(repo)
	}
	h := &cgi.Handler{
		Path: Backend,
		Dir:  repo,
		Env: []string{
			"GIT_PROJECT_ROOT=" + g.Dir,
			"GIT_HTTP_EXPORT_ALL=1",
			"REMOTE_USER=" + g.User,
			// Ni la config de dev, ni celle du système : seule celle du dépôt.
			"HOME=" + g.Dir,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"PATH=/usr/bin:/bin",
		},
		InheritEnv: []string{},
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/" + project + ".git/" + op
	h.ServeHTTP(w, r2)
	if push && g.Pushed != nil {
		after := Branches(repo)
		g.Pushed(project, before, after)
	}
}

func gitError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	fmt.Fprintln(w, msg)
}

// Init crée un dépôt nu, sans modèle (donc sans exemples de hooks), qui
// vérifie les objets reçus et n'exécute aucun hook.
func Init(repo string, maxMB int) error {
	if err := os.MkdirAll(filepath.Dir(repo), 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "git", "init", "--quiet", "--bare", "--template=", "--initial-branch=main", repo).CombinedOutput(); err != nil {
		return fmt.Errorf("git init : %v : %s", err, bytes.TrimSpace(out))
	}
	for _, kv := range [][2]string{
		{"core.hooksPath", "/dev/null"},
		{"receive.fsckObjects", "true"},
		{"transfer.fsckObjects", "true"},
		{"receive.maxInputSize", strconv.Itoa(maxMB) + "m"},
		{"http.receivepack", "true"},
		{"receive.denyNonFastForwards", "false"},
		{"receive.denyDeletes", "false"},
		{"core.symlinks", "false"},
	} {
		if out, err := exec.CommandContext(ctx, "git", "-C", repo, "config", kv[0], kv[1]).CombinedOutput(); err != nil {
			os.RemoveAll(repo)
			return fmt.Errorf("git config %s : %v : %s", kv[0], err, bytes.TrimSpace(out))
		}
	}
	return nil
}

// Branches rend les branches d'un dépôt : nom -> commit.
func Branches(repo string) map[string]string {
	out, err := exec.Command("git", "-C", repo, "for-each-ref", "--format=%(objectname) %(refname)", "refs/heads/").Output()
	m := map[string]string{}
	if err != nil {
		return m
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		id, ref, ok := strings.Cut(sc.Text(), " ")
		if ok {
			m[strings.TrimPrefix(ref, "refs/heads/")] = id
		}
	}
	return m
}

// DirSize : place prise par un dossier, liens symboliques non suivis.
func DirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}

// Projects rend les dépôts d'un dossier d'accès.
func Projects(dir string) []string {
	ents, _ := os.ReadDir(dir)
	var out []string
	for _, e := range ents {
		if p, ok := strings.CutSuffix(e.Name(), ".git"); ok && e.IsDir() && ValidProject(p) {
			out = append(out, p)
		}
	}
	return out
}
