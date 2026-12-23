package index

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fx = `{"type":"session","version":3,"id":"s1","timestamp":"2030-01-01T09:00:00.000Z","cwd":"/home/u/proj"}
{"type":"message","id":"u1","timestamp":"2030-01-01T09:00:10.000Z","message":{"role":"user","content":[{"type":"text","text":"make the pantry search match partial ingredient names"}],"timestamp":1893488410000}}
{"type":"message","id":"a1","timestamp":"2030-01-01T09:00:20.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Prefix matching is on; wiring it into recipes.ts"},{"type":"toolCall","id":"c","name":"edit","arguments":{"path":"recipes.ts"}}],"model":"m","usage":{"cost":{"total":0.1}}}}
{"type":"session_info","id":"n","timestamp":"2030-01-01T09:30:00.000Z","name":"Recipe Search Highlighting"}
`
const fx2 = `{"type":"session","version":3,"id":"s2","timestamp":"2029-12-30T10:00:00.000Z","cwd":"/home/u/other"}
{"type":"message","id":"u1","timestamp":"2029-12-30T10:00:01.000Z","message":{"role":"user","content":"the pantry db locks when two tabs are open","timestamp":1893319201000}}
`

func setup(t *testing.T) (*Index, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "sessions", "--proj--")
	os.MkdirAll(root, 0o755)
	os.WriteFile(filepath.Join(root, "a.jsonl"), []byte(fx), 0o644)
	os.WriteFile(filepath.Join(root, "b.jsonl"), []byte(fx2), 0o644)
	ix, err := Open(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix, filepath.Join(dir, "sessions")
}

func TestRefreshSearchAndIncremental(t *testing.T) {
	ix, root := setup(t)
	var last Progress
	st, err := ix.Refresh(context.Background(), root, func(p Progress) { last = p })
	if err != nil || st.Indexed != 2 || st.Scanned != 2 || last.Done != 2 {
		t.Fatalf("refresh: %+v %v %+v", st, err, last)
	}
	ss, _ := ix.Sessions()
	if len(ss) != 2 || ss[0].Name != "Recipe Search Highlighting" || len(ss[0].UserTS) != 1 || ss[0].Cost != 0.1 {
		t.Fatalf("sessions: %+v", ss[0])
	}
	if files, _ := ix.Files(ss[0].Seq); len(files) != 1 || files[0].Path != "recipes.ts" {
		t.Fatalf("files: %+v", files)
	}

	hits, err := ix.Search("pantry partial")
	if err != nil || len(hits) != 1 || hits[0].TermsHit != 2 || hits[0].Matches != 1 || hits[0].ByRole["user"] != 1 {
		t.Fatalf("search: %+v %v", hits, err)
	}
	if !strings.Contains(hits[0].Snippets[0], SnippetStart+"pantry"+SnippetEnd) {
		t.Fatalf("snippet markers: %q", hits[0].Snippets[0])
	}
	hits, _ = ix.Search("pantry")
	if len(hits) != 2 {
		t.Fatalf("both should match pantry: %d", len(hits))
	}
	// Name matches through the name turn.
	if hits, _ = ix.Search("highlighting"); len(hits) != 1 || hits[0].ByRole["name"] != 1 {
		t.Fatalf("name search: %+v", hits)
	}
	// Bad FTS syntax → no results, no error.
	if hits, err := ix.Search(`"unbalanced`); err != nil || len(hits) != 0 {
		t.Fatalf("bad syntax: %v %v", hits, err)
	}

	// Second refresh: nothing changed.
	st, _ = ix.Refresh(context.Background(), root, nil)
	if st.Indexed != 0 {
		t.Fatalf("expected no-op, indexed %d", st.Indexed)
	}
	// Remove one, modify the other.
	os.Remove(filepath.Join(root, "--proj--", "b.jsonl"))
	time.Sleep(10 * time.Millisecond)
	os.WriteFile(filepath.Join(root, "--proj--", "a.jsonl"), []byte(fx+`{"type":"message","id":"u2","timestamp":"2030-01-01T11:00:00.000Z","message":{"role":"user","content":"more","timestamp":1893495600000}}`+"\n"), 0o644)
	st, _ = ix.Refresh(context.Background(), root, nil)
	if st.Indexed != 1 || st.Removed != 1 {
		t.Fatalf("incremental: %+v", st)
	}
	ss, _ = ix.Sessions()
	if len(ss) != 1 || ss[0].UserTurns != 2 {
		t.Fatalf("after modify: %+v", ss)
	}
	if hits, _ := ix.Search("locks"); len(hits) != 0 {
		t.Fatal("removed file still searchable")
	}
}

func TestSchemaMismatchRebuilds(t *testing.T) {
	ix, root := setup(t)
	ix.Refresh(context.Background(), root, nil)
	ix.db.Exec("PRAGMA user_version = 999")
	path := ix.path
	ix.Close()
	ix2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix2.Close()
	if n, _ := ix2.Count(); n != 0 {
		t.Fatalf("expected rebuilt empty index, got %d", n)
	}
}

func TestCorruptFileRebuilds(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "index.db")
	os.WriteFile(p, []byte("this is not a database"), 0o644)
	ix, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	ix.Close()
}

func TestMatchExpr(t *testing.T) {
	if got := MatchExpr(Terms(`sqlite "fts" snip`)); got != `"sqlite" "fts" "snip"*` {
		t.Fatalf("%q", got)
	}
}

func TestSearchCrossTurnMetadataStemmingAndRanking(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "sessions", "--starkblast--")
	os.MkdirAll(root, 0o755)

	// Session 1: Named "AutoHeader Production", cwd starkblast, terms spread across turns,
	// uses camelCase + snake_case + singular "ticket", plus an earlier historical title.
	s1 := `{"type":"session","version":3,"id":"s1","timestamp":"2026-12-20T10:00:00.000Z","cwd":"/home/u/starkblast"}
{"type":"session_info","id":"n0","timestamp":"2026-12-20T10:01:00.000Z","name":"Old Abandoned Title"}
{"type":"message","id":"u1","timestamp":"2026-12-20T10:02:00.000Z","message":{"role":"user","content":"investigate AutoHeader latency in production","timestamp":1797760920000}}
{"type":"message","id":"a1","timestamp":"2026-12-20T10:03:00.000Z","message":{"role":"assistant","content":[{"type":"text","text":"Checked pylon_ticket metrics and deployed a fix."},{"type":"toolCall","id":"c1","name":"edit","arguments":{"path":"src/autoheader/worker.go"}}],"model":"m","usage":{"cost":{"total":0.5}}}}
{"type":"message","id":"u2","timestamp":"2026-12-20T10:10:00.000Z","message":{"role":"user","content":"check the billing dashboard next","timestamp":1797761400000}}
{"type":"session_info","id":"n1","timestamp":"2026-12-20T10:15:00.000Z","name":"AutoHeader Production"}
`
	// Session 2: Unrelated session that only saw "AutoHeader Production" once inside a toolResult dump.
	s2 := `{"type":"session","version":3,"id":"s2","timestamp":"2026-12-21T10:00:00.000Z","cwd":"/home/u/other"}
{"type":"message","id":"u1","timestamp":"2026-12-21T10:00:05.000Z","message":{"role":"user","content":"transcode gopro video clips","timestamp":1797847205000}}
{"type":"message","id":"t1","timestamp":"2026-12-21T10:00:10.000Z","message":{"role":"toolResult","toolName":"bash","content":[{"type":"text","text":"hc list: AutoHeader Production"}]}}
{"type":"session_info","id":"n1","timestamp":"2026-12-21T10:01:00.000Z","name":"GoPro Transcode"}
`
	os.WriteFile(filepath.Join(root, "s1.jsonl"), []byte(s1), 0o644)
	os.WriteFile(filepath.Join(root, "s2.jsonl"), []byte(s2), 0o644)

	ix, err := Open(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if _, err := ix.Refresh(context.Background(), filepath.Join(dir, "sessions"), nil); err != nil {
		t.Fatal(err)
	}
	metas, _ := ix.Sessions()
	idBySeq := map[int64]string{}
	for _, m := range metas {
		idBySeq[m.Seq] = m.ID
	}

	// 1. Cross-turn AND: "autoheader" (turn 1) + "billing" (turn 2) must match s1.
	hits, err := ix.Search("autoheader billing")
	if err != nil || len(hits) != 1 || idBySeq[hits[0].Seq] != "s1" || hits[0].TermsHit != 2 {
		t.Fatalf("cross-turn search: %+v %v", hits, err)
	}

	// 2. Project path + topic: "starkblast" (cwd only!) + "billing" must match s1.
	hits, err = ix.Search("starkblast billing")
	if err != nil || len(hits) != 1 || idBySeq[hits[0].Seq] != "s1" {
		t.Fatalf("project+topic search: %+v %v", hits, err)
	}

	// 3. Identifier splitting + Porter stemming: "header tickets" matches AutoHeader + pylon_ticket.
	hits, err = ix.Search("header tickets")
	if err != nil || len(hits) != 1 || idBySeq[hits[0].Seq] != "s1" {
		t.Fatalf("camelCase+snake_case+stemming: %+v %v", hits, err)
	}

	// 4. Tool-result phrase noise must NOT beat title/user match.
	hits, err = ix.Search("autoheader production")
	if err != nil || len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %+v %v", hits, err)
	}
	if idBySeq[hits[0].Seq] != "s1" {
		t.Fatalf("expected s1 first, got %s (s1 rel=%.2f, s2 rel=%.2f)", idBySeq[hits[0].Seq], hits[0].Relevance, hits[1].Relevance)
	}
	if hits[1].Relevance >= 0.4 {
		t.Fatalf("tool-only hit relevance too high: %.2f", hits[1].Relevance)
	}

	// 5. Historical title is still searchable (in summary) without TitleAll/NameHit inflation.
	hits, err = ix.Search("abandoned")
	if err != nil || len(hits) != 1 || idBySeq[hits[0].Seq] != "s1" || hits[0].NameHit {
		t.Fatalf("historical title: %+v %v", hits, err)
	}

	// 6. Inline filters: p:, f:, in:user, -exclude, and filter-only query.
	if hits, _ = ix.Search("p:starkblast f:worker.go"); len(hits) != 1 || idBySeq[hits[0].Seq] != "s1" {
		t.Fatalf("filter-only query: %+v", hits)
	}
	if hits, _ = ix.Search("in:user autoheader"); len(hits) != 1 || idBySeq[hits[0].Seq] != "s1" {
		t.Fatalf("in:user scope: %+v", hits)
	}
	if hits, _ = ix.Search("autoheader -gopro"); len(hits) != 1 || idBySeq[hits[0].Seq] != "s1" {
		t.Fatalf("exclusion: %+v", hits)
	}

	// 7. OR fallback when multi-term AND finds nothing.
	hits, err = ix.Search("autoheader nonexistentxyz")
	if err != nil || len(hits) == 0 || idBySeq[hits[0].Seq] != "s1" || hits[0].TermsHit != 1 || hits[0].TermCount != 2 {
		t.Fatalf("OR fallback: %+v %v", hits, err)
	}
}

func TestParseQueryAndSanitize(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	pq := parseQueryAt(`p:starkblast f:query.go in:you after:7d "exact phrase" -noise autoheader`, now)
	if pq.Project != "starkblast" || pq.File != "query.go" || pq.Scope != "user" {
		t.Fatalf("filters: %+v", pq)
	}
	if pq.After.IsZero() || len(pq.Phrases) != 1 || pq.Phrases[0] != "exact phrase" {
		t.Fatalf("date/phrase: %+v", pq)
	}
	if len(pq.Exclude) != 1 || pq.Exclude[0] != "noise" || len(pq.Terms) != 1 || pq.Terms[0] != "autoheader" {
		t.Fatalf("exclude/terms: %+v", pq)
	}
	// HighlightTerms excludes filters and negations.
	hl := pq.HighlightTerms()
	if strings.Join(hl, ",") != "autoheader,exact,phrase" {
		t.Fatalf("highlight terms: %v", hl)
	}
	// "c++" must not expand to `"c"*`.
	atoms := buildAtoms(parseQueryAt("c++", now))
	if len(atoms) != 1 || atoms[0].expr != `"c"` {
		t.Fatalf("c++ atom: %+v", atoms)
	}
}
