package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixture = `{"type":"session","version":3,"id":"abc","timestamp":"2030-01-01T14:45:21.938Z","cwd":"/home/u/Documents/proj"}
{"type":"model_change","id":"m1","parentId":null,"timestamp":"2030-01-01T14:45:21.956Z","provider":"openrouter","modelId":"x/y"}
{"type":"message","id":"u1","timestamp":"2030-01-01T14:45:36.575Z","message":{"role":"user","content":[{"type":"text","text":"hello   there"}],"timestamp":1893488410000}}
{"type":"message","id":"a1","timestamp":"2030-01-01T14:45:39.132Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"Hi! \u001b[31mred\u001b[0m"},{"type":"toolCall","id":"c1","name":"bash","arguments":{"command":"cd /x && go test ./... -v | tail"}},{"type":"toolCall","id":"c2","name":"edit","arguments":{"path":"a/b.go","edits":[]}}],"model":"x/y","usage":{"cost":{"total":0.5}}}}
{"type":"message","id":"t1","timestamp":"2030-01-01T14:45:40.000Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"bash","content":[{"type":"text","text":"ok"}]}}
not json at all
{"type":"session_info","id":"n1","timestamp":"2030-01-01T15:00:00.000Z","name":"My Session"}
{"type":"compaction","id":"k1","timestamp":"2030-01-01T18:00:00.000Z","summary":"we did things"}
{"type":"message","id":"u2","timestamp":"2030-01-02T09:00:00.000Z","message":{"role":"user","content":"plain string content","timestamp":1893554073427}}
{"type":"message","id":"a2","timestamp":"2030-01-02T09:00:05.000Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"c3","name":"edit","arguments":{"path":"a/b.go"}},{"type":"toolCall","id":"c4","name":"read","arguments":{"path":"README.md"}}],"model":"z/w","usage":{"cost":{"total":0.25}}}}
`

func TestParseFixture(t *testing.T) {
	s, err := Parse(strings.NewReader(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "abc" || s.CWD != "/home/u/Documents/proj" || s.Name != "My Session" {
		t.Errorf("header: %+v", s)
	}
	if s.UserTurns != 2 || s.Messages != 5 || s.Compactions != 1 {
		t.Errorf("counts: turns=%d msgs=%d comp=%d", s.UserTurns, s.Messages, s.Compactions)
	}
	if s.FirstMessage != "hello there" || s.LastMessage != "plain string content" {
		t.Errorf("messages: %q / %q", s.FirstMessage, s.LastMessage)
	}
	if s.Cost != 0.75 || len(s.Models) != 2 || s.Models[0] != "x/y" {
		t.Errorf("cost/models: %v %v", s.Cost, s.Models)
	}
	if len(s.UserTS) != 2 || s.UserTS[0] != 1893488410000 {
		t.Errorf("user ts: %v", s.UserTS)
	}
	if !s.Modified.Equal(time.Date(2030, 1, 2, 9, 0, 5, 0, time.UTC)) {
		t.Errorf("modified: %v", s.Modified)
	}
	// ANSI stripped, thinking + toolCall included for assistant.
	var asst *Turn
	for i := range s.Turns {
		if s.Turns[i].Role == RoleAssistant {
			asst = &s.Turns[i]
			break
		}
	}
	if asst == nil || strings.Contains(asst.Text, "\x1b") || !strings.Contains(asst.Text, "hmm") || !strings.Contains(asst.Text, "toolCall bash") {
		t.Errorf("assistant turn: %+v", asst)
	}
	// Files: a/b.go edited twice, README.md read once — sorted by N desc.
	if len(s.Files) != 2 || s.Files[0].Path != "a/b.go" || s.Files[0].N != 2 || s.Files[0].Kind != "edit" || s.Files[1].Kind != "read" {
		t.Errorf("files: %+v", s.Files)
	}
	if len(s.Commands) != 1 || s.Commands[0].Cmd != "go test ./..." {
		t.Errorf("commands: %+v", s.Commands)
	}
	// Roles present.
	roles := map[string]int{}
	for _, tr := range s.Turns {
		roles[tr.Role]++
	}
	for _, r := range []string{RoleUser, RoleAssistant, RoleToolResult, RoleName, RoleCompaction} {
		if roles[r] == 0 {
			t.Errorf("missing role %s in turns: %v", r, roles)
		}
	}
}

func TestNormalizeCommand(t *testing.T) {
	cases := map[string]string{
		"go test ./...":                          "go test ./...",
		"cd /a/b && go test ./... -v":            "go test ./...",
		"cd ~/x; bun run build && echo done":     "bun run build",
		"FOO=1 BAR=2 npm run dev | head -5":      "npm run dev",
		"git status\ngit diff":                   "git status",
		"cd nowhere":                             "",
		"rg -n 'pattern' internal/ --type go -l": "rg -n 'pattern'",
	}
	for in, want := range cases {
		if got := NormalizeCommand(in); got != want {
			t.Errorf("NormalizeCommand(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProjectName(t *testing.T) {
	cases := map[string]string{
		"":                          "~",
		"/home/u/Documents/pilore":  "pilore",
		"/home/u/Documents/app/src": "app/src",
	}
	for in, want := range cases {
		if got := ProjectName(in); got != want {
			t.Errorf("ProjectName(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestRealCorpus parses every session on this machine and checks parser
// invariants. Opt-in: it reads your private sessions and prints a file name
// on failure, so it never runs by default.
//
//	PILORE_TEST_REAL=1 go test ./internal/session/ -run TestRealCorpus -v
func TestRealCorpus(t *testing.T) {
	if os.Getenv("PILORE_TEST_REAL") != "1" {
		t.Skip("set PILORE_TEST_REAL=1 to parse the local pi corpus")
	}
	root := os.Getenv("PI_CODING_AGENT_DIR")
	if root == "" {
		root = filepath.Join(os.Getenv("HOME"), ".pi", "agent")
	}
	root = filepath.Join(root, "sessions")
	if _, err := os.Stat(root); err != nil {
		t.Skip("no local pi sessions")
	}
	var files []string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".jsonl") {
			files = append(files, p)
		}
		return nil
	})
	if len(files) < 10 {
		t.Skip("too few sessions")
	}
	start := time.Now()
	withUsers, bad := 0, 0
	for _, f := range files {
		s, err := ParseFile(f)
		if err != nil {
			bad++
			continue
		}
		if len(s.UserTS) > 0 {
			withUsers++
		}
		for i := 1; i < len(s.UserTS); i++ {
			if s.UserTS[i] < s.UserTS[i-1] {
				t.Fatalf("%s: UserTS not sorted", f)
			}
		}
	}
	t.Logf("parsed %d files (%d with user msgs, %d errors) in %s", len(files), withUsers, bad, time.Since(start).Round(time.Millisecond))
	if bad > 0 {
		t.Errorf("%d files failed to parse", bad)
	}
}

// oh-my-pi is a pi fork: same entries, but titles live in a fixed-width
// first-line slot, on the header, and in title_change entries.
const ompFixture = `{"type":"title","v":1,"title":"Renamed Later","source":"auto","updatedAt":"2030-01-01T09:30:00.000Z","pad":"      "}
{"type":"session","version":3,"id":"omp1","timestamp":"2030-01-01T09:00:00.000Z","cwd":"/home/u/proj","title":"First Title","titleSource":"auto"}
{"type":"model_change","id":"m1","parentId":null,"timestamp":"2030-01-01T09:00:00.100Z","model":"openrouter/x/y","resolvedModelIsFallback":false}
{"type":"message","id":"u1","parentId":"m1","timestamp":"2030-01-01T09:00:10.000Z","message":{"role":"user","content":[{"type":"text","text":"hello"}],"timestamp":1893488410000}}
{"type":"message","id":"a1","parentId":"u1","timestamp":"2030-01-01T09:00:20.000Z","message":{"role":"assistant","content":[{"type":"text","text":"hi"}],"model":"x/y","usage":{"cost":{"total":0.1}}}}
{"type":"title_change","id":"t1","parentId":"a1","timestamp":"2030-01-01T09:30:00.000Z","title":"Renamed Later","source":"user"}
{"type":"custom","customType":"tool_execution_start","data":{}}
{"type":"session_init","id":"i1","parentId":"t1","timestamp":"2030-01-01T09:31:00.000Z","systemPrompt":"..."}
`

func TestParseOhMyPi(t *testing.T) {
	s, err := Parse(strings.NewReader(ompFixture))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Renamed Later" {
		t.Fatalf("name = %q, want the last title", s.Name)
	}
	names := 0
	for _, tu := range s.Turns {
		if tu.Role == RoleName {
			names++
		}
	}
	// The slot (line 1) already carries the final title; the header's stale
	// initial title is skipped and the title_change is a no-op duplicate.
	if names != 1 {
		t.Fatalf("name turns = %d, want 1: %+v", names, s.Turns)
	}
	if s.UserTurns != 1 || s.Cost != 0.1 || s.ID != "omp1" {
		t.Fatalf("basic fields: %+v", s)
	}
}

func TestThinkingDoesNotTruncateProse(t *testing.T) {
	bigThinking := strings.Repeat("pondering ", 1200) // > 8000 bytes
	jsonl := `{"type":"session","version":3,"id":"t1","timestamp":"2030-01-01T09:00:00.000Z","cwd":"/home/u/proj"}` + "\n" +
		`{"type":"message","id":"a1","timestamp":"2030-01-01T09:00:10.000Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"` + bigThinking + `"},{"type":"text","text":"Final answer: enable WAL mode."},{"type":"toolCall","id":"c1","name":"edit","arguments":{"path":"db.go"}}]}}` + "\n"
	s, err := Parse(strings.NewReader(jsonl))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Turns) != 1 {
		t.Fatalf("turns: %+v", s.Turns)
	}
	if !strings.Contains(s.Turns[0].Text, "Final answer: enable WAL mode.") {
		t.Fatalf("prose was truncated by thinking: %q", s.Turns[0].Text[:min(120, len(s.Turns[0].Text))])
	}
	if !strings.Contains(s.Turns[0].Text, "toolCall edit") {
		t.Fatalf("toolCall was truncated by thinking")
	}
	if s.Turns[0].Prose != "Final answer: enable WAL mode." {
		t.Fatalf("Prose field: %q", s.Turns[0].Prose)
	}
}

func TestPastNamesPreservedWithoutSpammingNameTurns(t *testing.T) {
	jsonl := strings.Join([]string{
		`{"type":"session","version":3,"id":"n1","timestamp":"2030-01-01T09:00:00.000Z","cwd":"/home/u/proj"}`,
		`{"type":"session_info","id":"i1","timestamp":"2030-01-01T09:01:00.000Z","name":"Draft One"}`,
		`{"type":"session_info","id":"i2","timestamp":"2030-01-01T09:02:00.000Z","name":"Draft Two"}`,
		`{"type":"session_info","id":"i3","timestamp":"2030-01-01T09:03:00.000Z","name":"Final Title"}`,
	}, "\n") + "\n"
	s, err := Parse(strings.NewReader(jsonl))
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "Final Title" {
		t.Fatalf("Name = %q", s.Name)
	}
	if len(s.PastNames) != 2 || s.PastNames[0] != "Draft One" || s.PastNames[1] != "Draft Two" {
		t.Fatalf("PastNames = %v", s.PastNames)
	}
	nameTurns := 0
	for _, tr := range s.Turns {
		if tr.Role == RoleName {
			nameTurns++
			if tr.Text != "Final Title" {
				t.Fatalf("unexpected RoleName turn: %q", tr.Text)
			}
		}
	}
	if nameTurns != 1 {
		t.Fatalf("expected 1 RoleName turn, got %d", nameTurns)
	}
}
