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
