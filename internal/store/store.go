// Package store garde l'état des previews dans SQLite (pilote sans cgo).
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Preview est une ligne de la table previews. La clé est le chemin du worktree.
type Preview struct {
	Path         string
	Project      string
	Branch       string
	Label        string // label DNS stable, sert aussi de PREVIEW_ID
	Port         int    // port stable, 0 pour un projet artifact
	Type         string
	Desired      string // running ou stopped : ce que le daemon doit restaurer au démarrage
	State        string // starting, setup, running, failed, stopped, building, built
	LastError    string
	PathEnv      string // PATH de l'appelant, réutilisé pour relancer après un redémarrage
	CreatedAt    time.Time
	UpdatedAt    time.Time
	LastActivity time.Time
}

var ErrNotFound = errors.New("preview inconnue")

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS previews (
  path          TEXT PRIMARY KEY,
  project       TEXT NOT NULL,
  branch        TEXT NOT NULL,
  label         TEXT NOT NULL UNIQUE,
  port          INTEGER NOT NULL,
  type          TEXT NOT NULL,
  desired       TEXT NOT NULL DEFAULT 'stopped',
  state         TEXT NOT NULL DEFAULT 'stopped',
  last_error    TEXT NOT NULL DEFAULT '',
  path_env      TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL,
  last_activity INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS previews_port ON previews(port) WHERE port <> 0;
CREATE TABLE IF NOT EXISTS builds (
  id          TEXT PRIMARY KEY,
  path        TEXT NOT NULL,
  label       TEXT NOT NULL,
  commit_id   TEXT NOT NULL,
  status      TEXT NOT NULL,
  started_at  INTEGER NOT NULL,
  duration_ms INTEGER NOT NULL,
  files       TEXT NOT NULL DEFAULT '[]',
  size        INTEGER NOT NULL DEFAULT 0,
  error       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS builds_path ON builds(path, started_at);
CREATE TABLE IF NOT EXISTS shares (
  label       TEXT PRIMARY KEY,
  path        TEXT NOT NULL,
  state       TEXT NOT NULL,
  step        TEXT NOT NULL DEFAULT '',
  url         TEXT NOT NULL DEFAULT '',
  commit_id   TEXT NOT NULL DEFAULT '',
  dirty       INTEGER NOT NULL DEFAULT 0,
  app_port    INTEGER NOT NULL UNIQUE,
  gw_port     INTEGER NOT NULL UNIQUE,
  created_at  INTEGER NOT NULL,
  until       INTEGER NOT NULL,
  url_changed INTEGER NOT NULL DEFAULT 0,
  last_error  TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS sessions (
  id         TEXT PRIMARY KEY,
  hash       TEXT NOT NULL UNIQUE,
  ip         TEXT NOT NULL,
  agent      TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  last_seen  INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS student_apps (
  label         TEXT PRIMARY KEY,
  access        TEXT NOT NULL,
  owner         TEXT NOT NULL,
  project       TEXT NOT NULL,
  branch        TEXT NOT NULL,
  commit_id     TEXT NOT NULL DEFAULT '',
  port          INTEGER NOT NULL UNIQUE,
  desired       TEXT NOT NULL DEFAULT 'stopped',
  state         TEXT NOT NULL DEFAULT 'stopped',
  step          TEXT NOT NULL DEFAULT '',
  last_error    TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL,
  last_activity INTEGER NOT NULL,
  UNIQUE (access, project, branch)
);
CREATE TABLE IF NOT EXISTS images (
  name      TEXT PRIMARY KEY,
  last_used INTEGER NOT NULL
);
`

var migrations = []string{
	`ALTER TABLE sessions ADD COLUMN access TEXT NOT NULL DEFAULT ''`,
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	// Colonnes ajoutées après coup : sans effet si elles existent déjà.
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			db.Close()
			return nil, err
		}
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

const cols = `path, project, branch, label, port, type, desired, state, last_error, path_env, created_at, updated_at, last_activity`

func scan(row interface{ Scan(...any) error }) (*Preview, error) {
	var p Preview
	var c, u, a int64
	err := row.Scan(&p.Path, &p.Project, &p.Branch, &p.Label, &p.Port, &p.Type, &p.Desired, &p.State, &p.LastError, &p.PathEnv, &c, &u, &a)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.CreatedAt, p.UpdatedAt, p.LastActivity = time.Unix(c, 0), time.Unix(u, 0), time.Unix(a, 0)
	return &p, nil
}

func (s *Store) Get(path string) (*Preview, error) {
	return scan(s.db.QueryRow(`SELECT `+cols+` FROM previews WHERE path = ?`, path))
}

func (s *Store) GetByLabel(label string) (*Preview, error) {
	return scan(s.db.QueryRow(`SELECT `+cols+` FROM previews WHERE label = ?`, label))
}

func (s *Store) List() ([]*Preview, error) {
	rows, err := s.db.Query(`SELECT ` + cols + ` FROM previews ORDER BY project, branch, path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Preview
	for rows.Next() {
		p, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Save insère ou met à jour la ligne. Label et port ne changent jamais après la création.
func (s *Store) Save(p *Preview) error {
	now := time.Now()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if p.LastActivity.IsZero() {
		p.LastActivity = now
	}
	p.UpdatedAt = now
	_, err := s.db.Exec(`INSERT INTO previews (`+cols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(path) DO UPDATE SET project=excluded.project, branch=excluded.branch, type=excluded.type,
  desired=excluded.desired, state=excluded.state, last_error=excluded.last_error, path_env=excluded.path_env,
  updated_at=excluded.updated_at, last_activity=excluded.last_activity`,
		p.Path, p.Project, p.Branch, p.Label, p.Port, p.Type, p.Desired, p.State, p.LastError, p.PathEnv,
		p.CreatedAt.Unix(), p.UpdatedAt.Unix(), p.LastActivity.Unix())
	return err
}

// TouchLabel avance la dernière activité d'une preview (requêtes reçues par le proxy).
func (s *Store) TouchLabel(label string, t time.Time) error {
	_, err := s.db.Exec(`UPDATE previews SET last_activity = ? WHERE label = ? AND last_activity < ?`, t.Unix(), label, t.Unix())
	return err
}

func (s *Store) Delete(path string) error {
	_, err := s.db.Exec(`DELETE FROM previews WHERE path = ?`, path)
	return err
}

// LabelTaken dit si label est déjà utilisé par un autre worktree, ou par
// une preview d'étudiant.
func (s *Store) LabelTaken(label, exceptPath string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT (SELECT count(*) FROM previews WHERE label = ? AND path <> ?)
  + (SELECT count(*) FROM student_apps WHERE label = ?)`, label, exceptPath, label).Scan(&n)
	return n > 0, err
}

// PortsUsed renvoie les ports réservés.
func (s *Store) PortsUsed() (map[int]bool, error) {
	rows, err := s.db.Query(`SELECT port FROM previews WHERE port <> 0
UNION SELECT app_port FROM shares UNION SELECT gw_port FROM shares UNION SELECT port FROM student_apps`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	used := map[int]bool{}
	for rows.Next() {
		var p int
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		used[p] = true
	}
	return used, rows.Err()
}

// BuildFile est un fichier produit par un build, copié hors du worktree.
type BuildFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Build struct {
	ID        string
	Path      string
	Label     string
	Commit    string
	Status    string // ok ou failed
	StartedAt time.Time
	Duration  time.Duration
	Files     []BuildFile
	Size      int64
	Error     string
}

func (s *Store) AddBuild(b *Build) error {
	files, err := json.Marshal(b.Files)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO builds (id, path, label, commit_id, status, started_at, duration_ms, files, size, error)
VALUES (?,?,?,?,?,?,?,?,?,?)`, b.ID, b.Path, b.Label, b.Commit, b.Status, b.StartedAt.UnixMilli(), b.Duration.Milliseconds(), string(files), b.Size, b.Error)
	return err
}

// Builds renvoie les builds d'un worktree, du plus récent au plus ancien.
func (s *Store) Builds(path string) ([]*Build, error) {
	rows, err := s.db.Query(`SELECT id, path, label, commit_id, status, started_at, duration_ms, files, size, error
FROM builds WHERE path = ? ORDER BY started_at DESC, id DESC`, path)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Build
	for rows.Next() {
		var b Build
		var started, dur int64
		var files string
		if err := rows.Scan(&b.ID, &b.Path, &b.Label, &b.Commit, &b.Status, &started, &dur, &files, &b.Size, &b.Error); err != nil {
			return nil, err
		}
		b.StartedAt, b.Duration = time.UnixMilli(started), time.Duration(dur)*time.Millisecond
		if err := json.Unmarshal([]byte(files), &b.Files); err != nil {
			return nil, err
		}
		out = append(out, &b)
	}
	return out, rows.Err()
}

func (s *Store) DeleteBuild(id string) error {
	_, err := s.db.Exec(`DELETE FROM builds WHERE id = ?`, id)
	return err
}

func (s *Store) DeleteBuilds(path string) error {
	_, err := s.db.Exec(`DELETE FROM builds WHERE path = ?`, path)
	return err
}

// UseImage note qu'un build vient de se servir de l'image.
func (s *Store) UseImage(name string, t time.Time) error {
	_, err := s.db.Exec(`INSERT INTO images (name, last_used) VALUES (?, ?)
ON CONFLICT(name) DO UPDATE SET last_used = excluded.last_used`, name, t.Unix())
	return err
}

// ImagesUsed renvoie la dernière utilisation connue de chaque image.
func (s *Store) ImagesUsed() (map[string]time.Time, error) {
	rows, err := s.db.Query(`SELECT name, last_used FROM images`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var n string
		var t int64
		if err := rows.Scan(&n, &t); err != nil {
			return nil, err
		}
		out[n] = time.Unix(t, 0)
	}
	return out, rows.Err()
}

func (s *Store) ForgetImage(name string) error {
	_, err := s.db.Exec(`DELETE FROM images WHERE name = ?`, name)
	return err
}

// Share : le partage public d'une preview (un au plus par preview).
type Share struct {
	Label      string // celui de la preview
	Path       string
	State      string // preparing, open, failed
	Step       string // étape en cours, pour l'affichage
	URL        string
	Commit     string
	Dirty      bool
	AppPort    int // version partagée, sur 127.0.0.1
	GwPort     int // passerelle, sur 127.0.0.1
	CreatedAt  time.Time
	Until      time.Time
	URLChanged bool // nouveau lien après un redémarrage du VPS
	LastError  string
}

const shareCols = `label, path, state, step, url, commit_id, dirty, app_port, gw_port, created_at, until, url_changed, last_error`

func scanShare(row interface{ Scan(...any) error }) (*Share, error) {
	var sh Share
	var c, u int64
	err := row.Scan(&sh.Label, &sh.Path, &sh.State, &sh.Step, &sh.URL, &sh.Commit, &sh.Dirty, &sh.AppPort, &sh.GwPort, &c, &u, &sh.URLChanged, &sh.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sh.CreatedAt, sh.Until = time.Unix(c, 0), time.Unix(u, 0)
	return &sh, nil
}

func (s *Store) GetShare(label string) (*Share, error) {
	return scanShare(s.db.QueryRow(`SELECT `+shareCols+` FROM shares WHERE label = ?`, label))
}

func (s *Store) Shares() ([]*Share, error) {
	rows, err := s.db.Query(`SELECT ` + shareCols + ` FROM shares ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Share
	for rows.Next() {
		sh, err := scanShare(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

func (s *Store) SaveShare(sh *Share) error {
	if sh.CreatedAt.IsZero() {
		sh.CreatedAt = time.Now()
	}
	_, err := s.db.Exec(`INSERT INTO shares (`+shareCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(label) DO UPDATE SET state=excluded.state, step=excluded.step, url=excluded.url, commit_id=excluded.commit_id,
  dirty=excluded.dirty, until=excluded.until, url_changed=excluded.url_changed, last_error=excluded.last_error`,
		sh.Label, sh.Path, sh.State, sh.Step, sh.URL, sh.Commit, sh.Dirty, sh.AppPort, sh.GwPort,
		sh.CreatedAt.Unix(), sh.Until.Unix(), sh.URLChanged, sh.LastError)
	return err
}

func (s *Store) DeleteShare(label string) error {
	_, err := s.db.Exec(`DELETE FROM shares WHERE label = ?`, label)
	return err
}

// Session est une session de l'interface ouverte par cookie. Seul le hash
// SHA-256 du cookie est gardé.
type Session struct {
	ID        string // identifiant public, pour la liste et la déconnexion à distance
	Hash      string
	IP        string // IP WireGuard de l'appareil : le cookie ne vaut que depuis elle
	Agent     string
	CreatedAt time.Time
	LastSeen  time.Time
	ExpiresAt time.Time
	Access    string // accès WireGuard qui tenait l'IP à l'ouverture : la session tombe s'il change
}

const sessionCols = `id, hash, ip, agent, created_at, last_seen, expires_at, access`

func scanSession(row interface{ Scan(...any) error }) (*Session, error) {
	var x Session
	var c, l, e int64
	err := row.Scan(&x.ID, &x.Hash, &x.IP, &x.Agent, &c, &l, &e, &x.Access)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	x.CreatedAt, x.LastSeen, x.ExpiresAt = time.Unix(c, 0), time.Unix(l, 0), time.Unix(e, 0)
	return &x, nil
}

func (s *Store) SaveSession(x *Session) error {
	_, err := s.db.Exec(`INSERT INTO sessions (`+sessionCols+`) VALUES (?,?,?,?,?,?,?,?)`,
		x.ID, x.Hash, x.IP, x.Agent, x.CreatedAt.Unix(), x.LastSeen.Unix(), x.ExpiresAt.Unix(), x.Access)
	return err
}

func (s *Store) SetSessionAccess(id, access string) error {
	_, err := s.db.Exec(`UPDATE sessions SET access = ? WHERE id = ?`, access, id)
	return err
}

func (s *Store) SessionByHash(hash string) (*Session, error) {
	return scanSession(s.db.QueryRow(`SELECT `+sessionCols+` FROM sessions WHERE hash = ?`, hash))
}

func (s *Store) Sessions() ([]*Session, error) {
	rows, err := s.db.Query(`SELECT ` + sessionCols + ` FROM sessions ORDER BY last_seen DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Session
	for rows.Next() {
		x, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) TouchSession(id string, t time.Time) error {
	_, err := s.db.Exec(`UPDATE sessions SET last_seen = ? WHERE id = ?`, t.Unix(), id)
	return err
}

func (s *Store) DeleteSession(id string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE id = ?`, id)
	return err
}

// DeleteExpiredSessions retire les sessions expirées et rend leurs identifiants.
func (s *Store) DeleteExpiredSessions(now time.Time) ([]string, error) {
	rows, err := s.db.Query(`SELECT id FROM sessions WHERE expires_at <= ?`, now.Unix())
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	_, err = s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now.Unix())
	return ids, err
}

// StudentApp : une preview lancée par un accès WireGuard (un étudiant), par
// git push. Une par branche poussée.
type StudentApp struct {
	Label        string
	Access       string // identifiant de l'accès (service preview-access)
	Owner        string // nom de l'accès à la création, pour l'affichage
	Project      string
	Branch       string
	Commit       string
	Port         int
	Desired      string // running ou stopped
	State        string // queued, building, starting, running, failed, stopped
	Step         string
	LastError    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	LastActivity time.Time
}

const studentCols = `label, access, owner, project, branch, commit_id, port, desired, state, step, last_error, created_at, updated_at, last_activity`

func scanStudent(row interface{ Scan(...any) error }) (*StudentApp, error) {
	var a StudentApp
	var c, u, l int64
	err := row.Scan(&a.Label, &a.Access, &a.Owner, &a.Project, &a.Branch, &a.Commit, &a.Port, &a.Desired, &a.State, &a.Step, &a.LastError, &c, &u, &l)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.CreatedAt, a.UpdatedAt, a.LastActivity = time.Unix(c, 0), time.Unix(u, 0), time.Unix(l, 0)
	return &a, nil
}

func (s *Store) StudentApp(label string) (*StudentApp, error) {
	return scanStudent(s.db.QueryRow(`SELECT `+studentCols+` FROM student_apps WHERE label = ?`, label))
}

func (s *Store) StudentAppFor(access, project, branch string) (*StudentApp, error) {
	return scanStudent(s.db.QueryRow(`SELECT `+studentCols+` FROM student_apps WHERE access = ? AND project = ? AND branch = ?`, access, project, branch))
}

// StudentApps rend les previews d'un accès, ou de tous si access est vide.
func (s *Store) StudentApps(access string) ([]*StudentApp, error) {
	q := `SELECT ` + studentCols + ` FROM student_apps`
	var args []any
	if access != "" {
		q += ` WHERE access = ?`
		args = append(args, access)
	}
	rows, err := s.db.Query(q+` ORDER BY owner, project, branch`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*StudentApp
	for rows.Next() {
		a, err := scanStudent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) SaveStudentApp(a *StudentApp) error {
	now := time.Now()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.LastActivity.IsZero() {
		a.LastActivity = now
	}
	a.UpdatedAt = now
	_, err := s.db.Exec(`INSERT INTO student_apps (`+studentCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(label) DO UPDATE SET commit_id=excluded.commit_id, desired=excluded.desired, state=excluded.state,
  step=excluded.step, last_error=excluded.last_error, updated_at=excluded.updated_at, last_activity=excluded.last_activity`,
		a.Label, a.Access, a.Owner, a.Project, a.Branch, a.Commit, a.Port, a.Desired, a.State, a.Step, a.LastError,
		a.CreatedAt.Unix(), a.UpdatedAt.Unix(), a.LastActivity.Unix())
	return err
}

func (s *Store) TouchStudentApp(label string, t time.Time) error {
	_, err := s.db.Exec(`UPDATE student_apps SET last_activity = ? WHERE label = ? AND last_activity < ?`, t.Unix(), label, t.Unix())
	return err
}

func (s *Store) DeleteStudentApp(label string) error {
	_, err := s.db.Exec(`DELETE FROM student_apps WHERE label = ?`, label)
	return err
}
