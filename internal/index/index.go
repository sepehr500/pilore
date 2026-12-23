// Package index maintains the SQLite cache over pi session files.
//
// The database is disposable: the JSONL files are the source of truth, and a
// schema mismatch or corruption results in a drop-and-rebuild. Refresh is
// incremental by (mtime, size) fingerprint, parses changed files in parallel
// and writes them through a single goroutine, one transaction per file.
package index

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/sepehr500/pilore/internal/session"
)

const schemaVersion = 3

const schema = `
CREATE TABLE sessions (
  seq             INTEGER PRIMARY KEY,
  file            TEXT NOT NULL UNIQUE,
  id              TEXT NOT NULL DEFAULT '',
  name            TEXT NOT NULL DEFAULT '',
  cwd             TEXT NOT NULL DEFAULT '',
  parent_session  TEXT NOT NULL DEFAULT '',
  created_ms      INTEGER NOT NULL DEFAULT 0,
  modified_ms     INTEGER NOT NULL DEFAULT 0,
  user_turns      INTEGER NOT NULL DEFAULT 0,
  messages        INTEGER NOT NULL DEFAULT 0,
  compactions     INTEGER NOT NULL DEFAULT 0,
  cost            REAL    NOT NULL DEFAULT 0,
  models          TEXT    NOT NULL DEFAULT '',
  first_message   TEXT    NOT NULL DEFAULT '',
  last_message    TEXT    NOT NULL DEFAULT '',
  user_ts         BLOB,
  mtime_ms        INTEGER NOT NULL,
  size            INTEGER NOT NULL
);
CREATE INDEX sessions_modified ON sessions(modified_ms DESC);

-- Session-level weighted FTS5 index (rowid = sessions.seq). Multi-term queries
-- match across turns, titles, project paths, and files with per-column BM25
-- weights and no turn-row truncation limit.
CREATE VIRTUAL TABLE session_docs USING fts5(
  title,
  project,
  user_text,
  summary,
  files_cmds,
  assistant_text,
  tool_text,
  tokenize = 'porter unicode61 remove_diacritics 2'
);

-- turns.rowid = seq<<24 | line, so every per-session operation is a cheap
-- rowid range and no per-turn file column is needed.
CREATE VIRTUAL TABLE turns USING fts5(
  text,
  role UNINDEXED,
  ts   UNINDEXED,
  tokenize = 'porter unicode61 remove_diacritics 2'
);

CREATE TABLE files (
  seq  INTEGER NOT NULL,
  path TEXT NOT NULL,
  kind TEXT NOT NULL,
  n    INTEGER NOT NULL
);
CREATE INDEX files_seq ON files(seq);

CREATE TABLE commands (
  seq  INTEGER NOT NULL,
  cmd  TEXT NOT NULL,
  n    INTEGER NOT NULL
);
CREATE INDEX commands_seq ON commands(seq);
`

// Index is an open session index.
type Index struct {
	db   *sql.DB
	path string
	mu   sync.Mutex // serialises refreshes
}

// Open opens (creating or rebuilding as needed) the index at path.
func Open(path string) (*Index, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	idx, err := open(path)
	if err == nil {
		return idx, nil
	}
	// Corrupt or unreadable: drop and recreate once.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
	return open(path)
}

func open(path string) (*Index, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// modernc sqlite is safe with multiple connections, but a single writer
	// keeps transactions simple and WAL readers are unaffected.
	db.SetMaxOpenConns(4)

	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		db.Close()
		return nil, err
	}
	if version != schemaVersion {
		if _, err := db.Exec(`
			DROP TABLE IF EXISTS session_docs; DROP TABLE IF EXISTS turns;
			DROP TABLE IF EXISTS files; DROP TABLE IF EXISTS commands;
			DROP TABLE IF EXISTS sessions;`); err != nil {
			db.Close()
			return nil, err
		}
		if _, err := db.Exec(schema); err != nil {
			db.Close()
			return nil, err
		}
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
			db.Close()
			return nil, err
		}
	}
	// Cheap integrity probe so a corrupt file is detected at open time.
	var n int
	if err := db.QueryRow("SELECT count(*) FROM sessions").Scan(&n); err != nil {
		db.Close()
		return nil, err
	}
	return &Index{db: db, path: path}, nil
}

// Close releases the database.
func (ix *Index) Close() error { return ix.db.Close() }

// ---------------------------------------------------------------------------
// Refresh
// ---------------------------------------------------------------------------

// Progress is reported while indexing: done of total files, and the file
// just completed (empty for the initial 0/total report).
type Progress struct {
	Done, Total int
	File        string
}

// Stats summarises a refresh.
type Stats struct {
	Scanned, Indexed, Removed int
	Elapsed                   time.Duration
}

type diskFile struct {
	path  string
	mtime int64
	size  int64
}

// Refresh reconciles the index with the session files under root. Only
// files whose (mtime, size) changed are re-parsed; missing files are pruned.
// Progress callbacks arrive from the writer goroutine.
func (ix *Index) Refresh(ctx context.Context, root string, progress func(Progress)) (Stats, error) {
	return ix.RefreshAll(ctx, []string{root}, progress)
}

// RefreshAll indexes several session roots into one index. Files under any
// root are kept; files under none are removed.
func (ix *Index) RefreshAll(ctx context.Context, roots []string, progress func(Progress)) (Stats, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	start := time.Now()

	var disk []diskFile
	for _, root := range roots {
		files, err := listSessionFiles(root)
		if err != nil {
			return Stats{}, err
		}
		disk = append(disk, files...)
	}
	known, err := ix.fingerprints()
	if err != nil {
		return Stats{}, err
	}

	var toIndex []diskFile
	onDisk := make(map[string]bool, len(disk))
	for _, f := range disk {
		onDisk[f.path] = true
		if fp, ok := known[f.path]; !ok || fp != [2]int64{f.mtime, f.size} {
			toIndex = append(toIndex, f)
		}
	}
	var toRemove []string
	for path := range known {
		if !onDisk[path] {
			toRemove = append(toRemove, path)
		}
	}

	for _, path := range toRemove {
		if err := ix.deleteSession(path); err != nil {
			return Stats{}, err
		}
	}

	if progress != nil {
		progress(Progress{Done: 0, Total: len(toIndex)})
	}

	// Fan out parsing; funnel writes.
	type parsed struct {
		f   diskFile
		s   *session.Session
		err error
	}
	jobs := make(chan diskFile)
	results := make(chan parsed)
	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for f := range jobs {
				s, err := session.ParseFile(f.path)
				select {
				case results <- parsed{f, s, err}:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, f := range toIndex {
			select {
			case jobs <- f:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(results)
	}()

	done := 0
	for r := range results {
		if r.err == nil {
			// A concurrently-written file is retried on the next refresh
			// because its fingerprint is only recorded on success.
			if err := ix.upsert(r.f, r.s); err != nil && !errors.Is(err, context.Canceled) {
				return Stats{}, err
			}
		}
		done++
		if progress != nil {
			progress(Progress{Done: done, Total: len(toIndex), File: r.f.path})
		}
		if ctx.Err() != nil {
			break
		}
	}
	return Stats{Scanned: len(disk), Indexed: done, Removed: len(toRemove), Elapsed: time.Since(start)}, ctx.Err()
}

func listSessionFiles(root string) ([]diskFile, error) {
	var out []diskFile
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable subtree: skip
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		out = append(out, diskFile{path: path, mtime: info.ModTime().UnixMilli(), size: info.Size()})
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return out, err
}

func (ix *Index) fingerprints() (map[string][2]int64, error) {
	rows, err := ix.db.Query("SELECT file, mtime_ms, size FROM sessions")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][2]int64{}
	for rows.Next() {
		var f string
		var m, s int64
		if err := rows.Scan(&f, &m, &s); err != nil {
			return nil, err
		}
		out[f] = [2]int64{m, s}
	}
	return out, rows.Err()
}

// LineBits is the rowid split: low 24 bits = JSONL line, high bits = seq.
const LineBits = 24

func rowidRange(seq int64) (lo, hi int64) {
	return seq << LineBits, (seq+1)<<LineBits - 1
}

func clearSession(tx *sql.Tx, seq int64) error {
	lo, hi := rowidRange(seq)
	if _, err := tx.Exec("DELETE FROM session_docs WHERE rowid = ?", seq); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM turns WHERE rowid BETWEEN ? AND ?", lo, hi); err != nil {
		return err
	}
	for _, q := range []string{"DELETE FROM files WHERE seq = ?", "DELETE FROM commands WHERE seq = ?"} {
		if _, err := tx.Exec(q, seq); err != nil {
			return err
		}
	}
	return nil
}

func (ix *Index) deleteSession(path string) error {
	tx, err := ix.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var seq int64
	if err := tx.QueryRow("SELECT seq FROM sessions WHERE file = ?", path).Scan(&seq); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if err := clearSession(tx, seq); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM sessions WHERE seq = ?", seq); err != nil {
		return err
	}
	return tx.Commit()
}

func (ix *Index) upsert(f diskFile, s *session.Session) error {
	tx, err := ix.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Existing session: clear its derived rows first (cheap rowid range).
	var seq int64
	err = tx.QueryRow("SELECT seq FROM sessions WHERE file = ?", f.path).Scan(&seq)
	switch {
	case err == nil:
		if err := clearSession(tx, seq); err != nil {
			return err
		}
	case errors.Is(err, sql.ErrNoRows):
		seq = 0
	default:
		return err
	}

	res, err := tx.Exec(`
		INSERT INTO sessions (file, id, name, cwd, parent_session, created_ms, modified_ms,
		  user_turns, messages, compactions, cost, models, first_message, last_message, user_ts, mtime_ms, size)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(file) DO UPDATE SET
		  id=excluded.id, name=excluded.name, cwd=excluded.cwd, parent_session=excluded.parent_session,
		  created_ms=excluded.created_ms, modified_ms=excluded.modified_ms, user_turns=excluded.user_turns,
		  messages=excluded.messages, compactions=excluded.compactions, cost=excluded.cost, models=excluded.models,
		  first_message=excluded.first_message, last_message=excluded.last_message, user_ts=excluded.user_ts,
		  mtime_ms=excluded.mtime_ms, size=excluded.size`,
		f.path, s.ID, s.Name, s.CWD, s.ParentSession, msOrZero(s.Created), msOrZero(s.Modified),
		s.UserTurns, s.Messages, s.Compactions, s.Cost, strings.Join(s.Models, ","),
		s.FirstMessage, s.LastMessage, encodeTS(s.UserTS), f.mtime, f.size)
	if err != nil {
		return err
	}
	if seq == 0 {
		if seq, err = res.LastInsertId(); err != nil {
			return err
		}
	}

	doc := buildSessionDoc(s)
	if _, err := tx.Exec(`
		INSERT INTO session_docs (rowid, title, project, user_text, summary, files_cmds, assistant_text, tool_text)
		VALUES (?,?,?,?,?,?,?,?)`,
		seq, doc.title, doc.project, doc.userText, doc.summary, doc.filesCmds, doc.assistantText, doc.toolText); err != nil {
		return err
	}

	ins, err := tx.Prepare("INSERT INTO turns (rowid, text, role, ts) VALUES (?,?,?,?)")
	if err != nil {
		return err
	}
	defer ins.Close()
	for _, t := range s.Turns {
		if t.Line >= 1<<LineBits {
			break // absurdly long file; index what fits
		}
		if _, err := ins.Exec(seq<<LineBits|int64(t.Line), t.Text, t.Role, msOrZero(t.TS)); err != nil {
			return err
		}
	}
	insF, err := tx.Prepare("INSERT INTO files (seq, path, kind, n) VALUES (?,?,?,?)")
	if err != nil {
		return err
	}
	defer insF.Close()
	for _, fr := range s.Files {
		if _, err := insF.Exec(seq, fr.Path, fr.Kind, fr.N); err != nil {
			return err
		}
	}
	insC, err := tx.Prepare("INSERT INTO commands (seq, cmd, n) VALUES (?,?,?)")
	if err != nil {
		return err
	}
	defer insC.Close()
	for _, c := range s.Commands {
		if _, err := insC.Exec(seq, c.Cmd, c.N); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---------------------------------------------------------------------------
// user_ts encoding: little-endian int64 array
// ---------------------------------------------------------------------------

func encodeTS(ts []int64) []byte {
	b := make([]byte, 8*len(ts))
	for i, t := range ts {
		binary.LittleEndian.PutUint64(b[i*8:], uint64(t))
	}
	return b
}

func decodeTS(b []byte) []int64 {
	out := make([]int64, len(b)/8)
	for i := range out {
		out[i] = int64(binary.LittleEndian.Uint64(b[i*8:]))
	}
	return out
}

func msOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}
