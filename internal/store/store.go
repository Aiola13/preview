// Package store garde l'état des previews dans SQLite (pilote sans cgo).
package store

import (
	"database/sql"
	"errors"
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
`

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

func (s *Store) Delete(path string) error {
	_, err := s.db.Exec(`DELETE FROM previews WHERE path = ?`, path)
	return err
}

// LabelTaken dit si label est déjà utilisé par un autre worktree.
func (s *Store) LabelTaken(label, exceptPath string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM previews WHERE label = ? AND path <> ?`, label, exceptPath).Scan(&n)
	return n > 0, err
}

// PortsUsed renvoie les ports réservés.
func (s *Store) PortsUsed() (map[int]bool, error) {
	rows, err := s.db.Query(`SELECT port FROM previews WHERE port <> 0`)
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
