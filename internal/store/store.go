// Package store is the user sidecar database: stars, tags and notes keyed by
// session file. It is deliberately separate from the index so that dropping
// and rebuilding the index never loses user data.
package store

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// Store is an open sidecar database.
type Store struct{ db *sql.DB }

// Open opens or creates the store at path.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)", path))
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS meta (
		  file    TEXT PRIMARY KEY,
		  starred INTEGER NOT NULL DEFAULT 0,
		  tags    TEXT NOT NULL DEFAULT '',
		  note    TEXT NOT NULL DEFAULT ''
		)`); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close releases the database.
func (s *Store) Close() error { return s.db.Close() }

// Stars returns the set of starred session files.
func (s *Store) Stars() (map[string]bool, error) {
	rows, err := s.db.Query("SELECT file FROM meta WHERE starred = 1")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var f string
		if err := rows.Scan(&f); err != nil {
			return nil, err
		}
		out[f] = true
	}
	return out, rows.Err()
}

// SetStar sets or clears the star on a session.
func (s *Store) SetStar(file string, starred bool) error {
	v := 0
	if starred {
		v = 1
	}
	_, err := s.db.Exec(`INSERT INTO meta (file, starred) VALUES (?, ?)
		ON CONFLICT(file) DO UPDATE SET starred = excluded.starred`, file, v)
	return err
}

// Entry is the user data for one session.
type Entry struct {
	Starred bool
	Tags    []string
	Note    string
}

// Get returns the entry for a session (zero value when absent).
func (s *Store) Get(file string) (Entry, error) {
	var e Entry
	var starred int
	var tags string
	err := s.db.QueryRow("SELECT starred, tags, note FROM meta WHERE file = ?", file).Scan(&starred, &tags, &e.Note)
	if err == sql.ErrNoRows {
		return e, nil
	}
	if err != nil {
		return e, err
	}
	e.Starred = starred == 1
	if tags != "" {
		e.Tags = strings.Split(tags, ",")
	}
	return e, nil
}

// SetNote stores a one-line note.
func (s *Store) SetNote(file, note string) error {
	_, err := s.db.Exec(`INSERT INTO meta (file, note) VALUES (?, ?)
		ON CONFLICT(file) DO UPDATE SET note = excluded.note`, file, note)
	return err
}

// SetTags replaces the tag list.
func (s *Store) SetTags(file string, tags []string) error {
	_, err := s.db.Exec(`INSERT INTO meta (file, tags) VALUES (?, ?)
		ON CONFLICT(file) DO UPDATE SET tags = excluded.tags`, file, strings.Join(tags, ","))
	return err
}
