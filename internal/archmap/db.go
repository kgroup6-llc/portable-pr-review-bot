package archmap

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/badam1/personal-review-bot/internal/gitpath"

	_ "modernc.org/sqlite"
)

// DB is the map database: a SQLite file of its own, apart from the reviews, because it holds a description of your
// infrastructure rather than a record of reviews. It is created readable by you only, and never inside a git work
// tree, so no commit can pick it up.
type DB struct{ db *sql.DB }

// ErrInRepo is why Open refuses a path inside a git work tree.
var ErrInRepo = errors.New("the map database must not live inside a git repository: choose a path outside any work tree")

// ErrExists is why Import refuses a map of a repo that already has one, unless it may replace it.
var ErrExists = errors.New("that repo has a map already")

const schemaVersion = "1"

const schema = `
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS maps (
  repo TEXT PRIMARY KEY, name TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT '', imported_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS zones (
  repo TEXT NOT NULL, ord INTEGER NOT NULL, id TEXT NOT NULL, parent TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT '',
  label TEXT NOT NULL DEFAULT '', x INTEGER NOT NULL DEFAULT 0, y INTEGER NOT NULL DEFAULT 0, w INTEGER NOT NULL DEFAULT 0,
  h INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (repo, id));
CREATE TABLE IF NOT EXISTS nodes (
  repo TEXT NOT NULL, ord INTEGER NOT NULL, id TEXT NOT NULL, zone TEXT NOT NULL, label TEXT NOT NULL DEFAULT '',
  sub TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT '', criticality TEXT NOT NULL DEFAULT '', owner TEXT NOT NULL DEFAULT '',
  notes TEXT NOT NULL DEFAULT '', links TEXT NOT NULL DEFAULT '[]', x INTEGER NOT NULL DEFAULT 0, y INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo, id));
CREATE TABLE IF NOT EXISTS edges (
  repo TEXT NOT NULL, ord INTEGER NOT NULL, from_id TEXT NOT NULL, to_id TEXT NOT NULL, label TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (repo, ord));
CREATE TABLE IF NOT EXISTS rules (
  repo TEXT NOT NULL, ord INTEGER NOT NULL, path TEXT NOT NULL, areas TEXT NOT NULL, PRIMARY KEY (repo, ord));`

// Open opens the map database at path, creating it (and its folder) if needed. It refuses a path inside a git work
// tree. The journal is the plain rollback kind, not WAL, so every change lands in the file itself and Cached notices it.
func Open(path string) (*DB, error) {
	if path == "" {
		return nil, errors.New("no path for the map database")
	}
	if gitpath.InsideWorkTree(path) {
		return nil, ErrInRepo
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600) // yours only, from the start
		if err != nil {
			return nil, err
		}
		f.Close()
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(DELETE)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("map database: %w", err)
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO meta (key, value) VALUES ('schema', ?)`, schemaVersion); err != nil {
		db.Close()
		return nil, fmt.Errorf("map database: %w", err)
	}
	return &DB{db: db}, nil
}

func (d *DB) Close() error { return d.db.Close() }

// Import stores a prepared map. A repo that has a map already keeps it unless replace is set; then the old map goes
// in the same transaction, so a failed import leaves it as it was.
func (d *DB) Import(m *Map, source string, replace bool) error {
	if m.labels == nil {
		if err := m.Prepare(); err != nil {
			return err
		}
	}
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM maps WHERE repo = ?`, m.Repo).Scan(&n); err != nil {
		return err
	}
	if n > 0 && !replace {
		return fmt.Errorf("%s: %w", m.Repo, ErrExists)
	}
	if err := clearTx(tx, m.Repo); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO maps (repo, name, source, imported_at) VALUES (?, ?, ?, ?)`,
		m.Repo, m.Name, source, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	for i, z := range m.Zones {
		if _, err := tx.Exec(`INSERT INTO zones (repo, ord, id, parent, kind, label, x, y, w, h) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.Repo, i, z.ID, z.Parent, z.Kind, z.Label, z.X, z.Y, z.W, z.H); err != nil {
			return err
		}
	}
	for i, n := range m.Nodes {
		links, err := json.Marshal(n.Links)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO nodes (repo, ord, id, zone, label, sub, kind, criticality, owner, notes, links, x, y)
		  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, m.Repo, i, n.ID, n.Zone, n.Label, n.Sub, n.Kind, n.Criticality,
			n.Owner, n.Notes, string(links), n.X, n.Y); err != nil {
			return err
		}
	}
	for i, e := range m.Edges {
		if _, err := tx.Exec(`INSERT INTO edges (repo, ord, from_id, to_id, label) VALUES (?, ?, ?, ?, ?)`,
			m.Repo, i, e.From, e.To, e.Label); err != nil {
			return err
		}
	}
	for i, r := range m.Rules {
		areas, err := json.Marshal(r.Areas)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO rules (repo, ord, path, areas) VALUES (?, ?, ?, ?)`, m.Repo, i, r.Path, string(areas)); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	Forget()
	return nil
}

// Clear removes the map of repo, or every map when repo is "". It says how many maps went.
func (d *DB) Clear(repo string) (int, error) {
	tx, err := d.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	var n int
	q, args := `SELECT COUNT(*) FROM maps`, []any{}
	if repo != "" {
		q, args = q+` WHERE repo = ?`, []any{repo}
	}
	if err := tx.QueryRow(q, args...).Scan(&n); err != nil {
		return 0, err
	}
	if err := clearTx(tx, repo); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	Forget()
	return n, nil
}

func clearTx(tx *sql.Tx, repo string) error {
	for _, t := range []string{"maps", "zones", "nodes", "edges", "rules"} {
		q, args := `DELETE FROM `+t, []any{}
		if repo != "" {
			q, args = q+` WHERE repo = ?`, []any{repo}
		}
		if _, err := tx.Exec(q, args...); err != nil {
			return err
		}
	}
	return nil
}

// Stat is what the database holds for one repo.
type Stat struct {
	Repo, Name, Source         string
	ImportedAt                 time.Time
	Zones, Nodes, Edges, Rules int
}

// Stats lists the maps, by repo.
func (d *DB) Stats() ([]Stat, error) {
	rows, err := d.db.Query(`SELECT repo, name, source, imported_at,
	  (SELECT COUNT(*) FROM zones z WHERE z.repo = m.repo), (SELECT COUNT(*) FROM nodes n WHERE n.repo = m.repo),
	  (SELECT COUNT(*) FROM edges e WHERE e.repo = m.repo), (SELECT COUNT(*) FROM rules r WHERE r.repo = m.repo)
	  FROM maps m ORDER BY repo`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Stat
	for rows.Next() {
		var s Stat
		var at string
		if err := rows.Scan(&s.Repo, &s.Name, &s.Source, &at, &s.Zones, &s.Nodes, &s.Edges, &s.Rules); err != nil {
			return nil, err
		}
		s.ImportedAt, _ = time.Parse(time.RFC3339, at)
		out = append(out, s)
	}
	return out, rows.Err()
}

// Load reads every map, checked and ready to use.
func (d *DB) Load() (*Book, error) {
	var b Book
	rows, err := d.db.Query(`SELECT repo, name FROM maps ORDER BY repo`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		m := &Map{}
		if err := rows.Scan(&m.Repo, &m.Name); err != nil {
			rows.Close()
			return nil, err
		}
		b.Maps = append(b.Maps, m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, m := range b.Maps {
		if err := d.fill(m); err != nil {
			return nil, fmt.Errorf("map of %s: %w", m.Repo, err)
		}
		if err := m.Prepare(); err != nil {
			return nil, fmt.Errorf("map of %s: %w", m.Repo, err)
		}
	}
	return &b, nil
}

func (d *DB) fill(m *Map) error {
	q := func(query string, scan func(*sql.Rows) error) error {
		rows, err := d.db.Query(query, m.Repo)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	if err := q(`SELECT id, parent, kind, label, x, y, w, h FROM zones WHERE repo = ? ORDER BY ord`, func(r *sql.Rows) error {
		var z Zone
		err := r.Scan(&z.ID, &z.Parent, &z.Kind, &z.Label, &z.X, &z.Y, &z.W, &z.H)
		m.Zones = append(m.Zones, z)
		return err
	}); err != nil {
		return err
	}
	if err := q(`SELECT id, zone, label, sub, kind, criticality, owner, notes, links, x, y FROM nodes WHERE repo = ? ORDER BY ord`, func(r *sql.Rows) error {
		var n Node
		var links string
		if err := r.Scan(&n.ID, &n.Zone, &n.Label, &n.Sub, &n.Kind, &n.Criticality, &n.Owner, &n.Notes, &links, &n.X, &n.Y); err != nil {
			return err
		}
		_ = json.Unmarshal([]byte(links), &n.Links)
		m.Nodes = append(m.Nodes, n)
		return nil
	}); err != nil {
		return err
	}
	if err := q(`SELECT from_id, to_id, label FROM edges WHERE repo = ? ORDER BY ord`, func(r *sql.Rows) error {
		var e Edge
		err := r.Scan(&e.From, &e.To, &e.Label)
		m.Edges = append(m.Edges, e)
		return err
	}); err != nil {
		return err
	}
	return q(`SELECT path, areas FROM rules WHERE repo = ? ORDER BY ord`, func(r *sql.Rows) error {
		var ru Rule
		var areas string
		if err := r.Scan(&ru.Path, &areas); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(areas), &ru.Areas); err != nil {
			return err
		}
		m.Rules = append(m.Rules, ru)
		return nil
	})
}

// Book is every map the database holds.
type Book struct{ Maps []*Map }

// For is the map of repo (nil if it has none).
func (b *Book) For(repo string) *Map {
	if b == nil {
		return nil
	}
	for _, m := range b.Maps {
		if strings.EqualFold(m.Repo, repo) {
			return m
		}
	}
	return nil
}

// Repos lists the repos that have a map.
func (b *Book) Repos() []string {
	if b == nil {
		return nil
	}
	out := make([]string, len(b.Maps))
	for i, m := range b.Maps {
		out[i] = m.Repo
	}
	slices.Sort(out)
	return out
}

// Cached is every map in the database at path, read once and read again only when the file changes. A path that
// doesn't exist yet is an empty book: reading never creates the file.
func Cached(path string) (*Book, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Book{}, nil
	}
	if err != nil {
		return nil, err
	}
	cache.Lock()
	defer cache.Unlock()
	if cache.book != nil && cache.path == path && cache.mod.Equal(fi.ModTime()) && cache.size == fi.Size() {
		return cache.book, nil
	}
	d, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	b, err := d.Load()
	if err != nil {
		return nil, err
	}
	cache.path, cache.mod, cache.size, cache.book = path, fi.ModTime(), fi.Size(), b
	return b, nil
}

// Forget drops the cached maps, so the next Cached reads the file again.
func Forget() {
	cache.Lock()
	cache.book = nil
	cache.Unlock()
}

var cache struct {
	sync.Mutex
	path string
	mod  time.Time
	size int64
	book *Book
}
