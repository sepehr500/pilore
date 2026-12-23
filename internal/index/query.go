package index

import (
	"database/sql"
	"strings"
	"time"

	"github.com/sepehr500/pilore/internal/session"
)

// Meta is the per-session row the UI works with. It deliberately omits the
// derived behavioural stats; those are computed by package score from UserTS
// so weights can change without touching the index.
type Meta struct {
	Seq           int64
	File          string
	ID            string
	Name          string
	CWD           string
	ParentSession string
	Created       time.Time
	Modified      time.Time
	UserTurns     int
	Messages      int
	Compactions   int
	Cost          float64
	Models        []string
	FirstMessage  string
	LastMessage   string
	UserTS        []int64
}

// Title is the display name: the session name, else the first message.
func (m *Meta) Title() string {
	if m.Name != "" {
		return m.Name
	}
	if m.FirstMessage != "" {
		return m.FirstMessage
	}
	return "(empty session)"
}

// Project is the short project label for the row.
func (m *Meta) Project() string { return session.ProjectName(m.CWD) }

const metaCols = `seq, file, id, name, cwd, parent_session, created_ms, modified_ms, user_turns, messages,
	compactions, cost, models, first_message, last_message, user_ts`

func scanMeta(rows interface{ Scan(...any) error }) (*Meta, error) {
	var m Meta
	var created, modified int64
	var models string
	var ts []byte
	if err := rows.Scan(&m.Seq, &m.File, &m.ID, &m.Name, &m.CWD, &m.ParentSession, &created, &modified,
		&m.UserTurns, &m.Messages, &m.Compactions, &m.Cost, &models, &m.FirstMessage, &m.LastMessage, &ts); err != nil {
		return nil, err
	}
	if created > 0 {
		m.Created = time.UnixMilli(created)
	}
	if modified > 0 {
		m.Modified = time.UnixMilli(modified)
	}
	if models != "" {
		m.Models = strings.Split(models, ",")
	}
	m.UserTS = decodeTS(ts)
	return &m, nil
}

// Sessions returns every indexed session, newest-modified first.
func (ix *Index) Sessions() ([]*Meta, error) {
	rows, err := ix.db.Query("SELECT " + metaCols + " FROM sessions ORDER BY modified_ms DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Meta
	for rows.Next() {
		m, err := scanMeta(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Count returns the number of indexed sessions.
func (ix *Index) Count() (int, error) {
	var n int
	err := ix.db.QueryRow("SELECT count(*) FROM sessions").Scan(&n)
	return n, err
}

// Files returns the files touched by a session, most-edited first.
func (ix *Index) Files(seq int64) ([]session.FileRef, error) {
	rows, err := ix.db.Query("SELECT path, kind, n FROM files WHERE seq = ? ORDER BY n DESC, path", seq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []session.FileRef
	for rows.Next() {
		var r session.FileRef
		if err := rows.Scan(&r.Path, &r.Kind, &r.N); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Commands returns the normalised commands run in a session, most-run first.
func (ix *Index) Commands(seq int64) ([]session.Command, error) {
	rows, err := ix.db.Query("SELECT cmd, n FROM commands WHERE seq = ? ORDER BY n DESC, cmd", seq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []session.Command
	for rows.Next() {
		var c session.Command
		if err := rows.Scan(&c.Cmd, &c.N); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// TopFiles returns the single most-touched file per session (for the dense
// column), preferring edits/writes over reads. One query for all rows.
func (ix *Index) TopFiles(seqs []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(seqs) == 0 {
		return out, nil
	}
	q := `SELECT seq, path FROM (
	        SELECT seq, path, row_number() OVER (
	          PARTITION BY seq ORDER BY CASE kind WHEN 'read' THEN 1 ELSE 0 END, n DESC, path) AS rn
	        FROM files WHERE seq IN (` + placeholders(len(seqs)) + `)) WHERE rn = 1`
	args := make([]any, len(seqs))
	for i, s := range seqs {
		args[i] = s
	}
	rows, err := ix.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var seq int64
		var p string
		if err := rows.Scan(&seq, &p); err != nil {
			return nil, err
		}
		out[seq] = p
	}
	return out, rows.Err()
}

// ---------------------------------------------------------------------------
// Turns (for the detail pane)
// ---------------------------------------------------------------------------

// Turn is an indexed turn returned to the UI.
type Turn struct {
	Line int
	Role string
	Text string
	TS   time.Time
}

// Turns returns the indexed turns of a session in file order, optionally
// restricted to roles.
func (ix *Index) Turns(seq int64, roles ...string) ([]Turn, error) {
	lo, hi := rowidRange(seq)
	q := "SELECT rowid, role, text, ts FROM turns WHERE rowid BETWEEN ? AND ?"
	args := []any{lo, hi}
	if len(roles) > 0 {
		q += " AND role IN (" + placeholders(len(roles)) + ")"
		for _, r := range roles {
			args = append(args, r)
		}
	}
	q += " ORDER BY rowid"
	rows, err := ix.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTurns(rows)
}

// TurnsAt fetches specific lines of a session.
func (ix *Index) TurnsAt(seq int64, lines []int) ([]Turn, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	args := make([]any, len(lines))
	for i, l := range lines {
		args[i] = seq<<LineBits | int64(l)
	}
	rows, err := ix.db.Query("SELECT rowid, role, text, ts FROM turns WHERE rowid IN ("+placeholders(len(lines))+") ORDER BY rowid", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTurns(rows)
}

func scanTurns(rows *sql.Rows) ([]Turn, error) {
	var out []Turn
	for rows.Next() {
		var t Turn
		var rowid, ts int64
		if err := rows.Scan(&rowid, &t.Role, &t.Text, &ts); err != nil {
			return nil, err
		}
		t.Line = int(rowid & (1<<LineBits - 1))
		if ts > 0 {
			t.TS = time.UnixMilli(ts)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// AggFile is a file aggregated across several sessions.
type AggFile struct {
	Path     string
	Sessions int
	N        int
}

// ProjectFiles aggregates files touched across the given sessions,
// edits/writes weighted above reads, most-touched first.
func (ix *Index) ProjectFiles(seqs []int64, limit int) ([]AggFile, error) {
	if len(seqs) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(seqs)+1)
	for _, s := range seqs {
		args = append(args, s)
	}
	args = append(args, limit)
	rows, err := ix.db.Query(`SELECT path, count(DISTINCT seq), sum(n) FROM files
		WHERE seq IN (`+placeholders(len(seqs))+`) AND kind != 'read'
		GROUP BY path ORDER BY count(DISTINCT seq) DESC, sum(n) DESC, path LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AggFile
	for rows.Next() {
		var f AggFile
		if err := rows.Scan(&f.Path, &f.Sessions, &f.N); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// ProjectCommands aggregates commands across sessions, most-run first.
func (ix *Index) ProjectCommands(seqs []int64, limit int) ([]session.Command, error) {
	if len(seqs) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(seqs)+1)
	for _, s := range seqs {
		args = append(args, s)
	}
	args = append(args, limit)
	rows, err := ix.db.Query(`SELECT cmd, sum(n) FROM commands WHERE seq IN (`+placeholders(len(seqs))+`)
		GROUP BY cmd ORDER BY sum(n) DESC, cmd LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []session.Command
	for rows.Next() {
		var c session.Command
		if err := rows.Scan(&c.Cmd, &c.N); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
