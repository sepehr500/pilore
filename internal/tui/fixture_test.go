package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/sepehr500/pilore/internal/config"
	"github.com/sepehr500/pilore/internal/index"
)

// syntheticCorpus writes an invented set of pi sessions under dir/sessions.
// Shapes are chosen to exercise every code path: a long revisited session,
// a fork, one-shots, an unnamed session, a compaction, several projects.
func syntheticCorpus(t *testing.T, dir string, now time.Time) string {
	t.Helper()
	root := filepath.Join(dir, "sessions")
	type turn struct {
		role string
		text string
		at   time.Time
		tool string
	}
	line := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b) + "\n"
	}
	write := func(project, id, name string, turns []turn) {
		cwd := "/home/u/code/" + project
		d := filepath.Join(root, "--home-u-code-"+project+"--")
		os.MkdirAll(d, 0o755)
		var sb strings.Builder
		sb.WriteString(line(map[string]any{"type": "session", "version": 3, "id": id, "timestamp": turns[0].at.Format(time.RFC3339Nano), "cwd": cwd}))
		prev := ""
		for i, tu := range turns {
			eid := fmt.Sprintf("%s-%d", id, i)
			var content any = []map[string]any{{"type": "text", "text": tu.text}}
			if tu.tool != "" {
				content = []map[string]any{{"type": "text", "text": tu.text}, {"type": "toolCall", "id": "c" + eid, "name": "edit", "arguments": map[string]any{"path": tu.tool}}}
			}
			msg := map[string]any{"role": tu.role, "content": content, "timestamp": tu.at.UnixMilli()}
			if tu.role == "assistant" {
				msg["model"] = "example/model-1"
				msg["usage"] = map[string]any{"cost": map[string]any{"total": 0.07}}
			}
			sb.WriteString(line(map[string]any{"type": "message", "id": eid, "parentId": prev, "timestamp": tu.at.Format(time.RFC3339Nano), "message": msg}))
			prev = eid
		}
		if name != "" {
			sb.WriteString(line(map[string]any{"type": "session_info", "id": id + "-n", "parentId": prev, "timestamp": turns[len(turns)-1].at.Format(time.RFC3339Nano), "name": name}))
		}
		os.WriteFile(filepath.Join(d, turns[0].at.UTC().Format("2006-01-02T15-04-05-000Z")+"_"+id+".jsonl"), []byte(sb.String()), 0o644)
	}
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	days := func(n float64) time.Duration { return time.Duration(n * 24 * float64(time.Hour)) }

	// A long, revisited session over three weeks.
	var long []turn
	for visit := 0; visit < 6; visit++ {
		base := ago(days(20 - float64(visit)*3.5))
		for i := 0; i < 8; i++ {
			at := base.Add(time.Duration(i) * 9 * time.Minute)
			long = append(long,
				turn{"user", fmt.Sprintf("visit %d: refine the pantry search ranking, step %d", visit, i), at, ""},
				turn{"assistant", "Adjusting the bm25 weights and re-running the fixture queries.", at.Add(time.Minute), "src/search/rank.go"},
			)
		}
	}
	write("pantry", "a1b2c3", "Pantry Search Ranking", long)
	write("pantry", "a1b2c4", "Recipe Import Parser", []turn{
		{"user", "the recipe importer drops the last ingredient when the list ends with a blank line", ago(days(2)), ""},
		{"assistant", "The scanner returns early on the trailing newline; trimming before the split fixes it.", ago(days(2)).Add(time.Minute), "src/import/recipe.go"},
		{"user", "add a test for that", ago(days(2)).Add(3 * time.Minute), ""},
		{"assistant", "Added TestTrailingBlankLine.", ago(days(2)).Add(4 * time.Minute), "src/import/recipe_test.go"},
		{"user", "now handle windows line endings too", ago(days(1)), ""},
		{"assistant", "Normalising CRLF before parsing.", ago(days(1)).Add(time.Minute), "src/import/recipe.go"},
	})
	write("garden", "d4e5f6", "Sprinkler Schedule Solver", []turn{
		{"user", "write a solver that schedules sprinkler zones so total flow never exceeds the pump limit", ago(days(9)), ""},
		{"assistant", "Modelling it as bin packing over 15-minute slots.", ago(days(9)).Add(time.Minute), "solver/pack.go"},
		{"user", "sqlite: persist the schedule so it survives restarts", ago(days(8)), ""},
		{"assistant", "Adding a schedules table with WAL mode.", ago(days(8)).Add(time.Minute), "solver/store.go"},
		{"user", "the pump limit should be configurable", ago(days(0.3)), ""},
		{"assistant", "Reading it from config.toml with a 40 L/min default.", ago(days(0.3)).Add(time.Minute), "solver/config.go"},
	})
	write("garden", "d4e5f7", "", []turn{
		{"user", "what does this error mean: sqlite database is locked", ago(days(40)), ""},
		{"assistant", "Two writers without WAL; enable journal_mode=WAL.", ago(days(40)).Add(time.Minute), ""},
	})
	write("dotfiles", "g7h8i9", "Terminal Theme Sync", []turn{
		{"user", "sync my terminal theme from the system palette", ago(days(75)), ""},
		{"assistant", "Reading the palette file and writing the terminal config.", ago(days(75)).Add(time.Minute), "theme/sync.sh"},
		{"user", "also do the editor", ago(days(74)), ""},
		{"assistant", "Done.", ago(days(74)).Add(time.Minute), "theme/editor.lua"},
		{"user", "the editor theme regressed after the update", ago(days(5)), ""},
		{"assistant", "The palette keys were renamed; mapping old to new.", ago(days(5)).Add(time.Minute), "theme/editor.lua"},
	})
	// One-shots.
	for i := 0; i < 5; i++ {
		write("scratch", fmt.Sprintf("os%d", i), "", []turn{
			{"user", fmt.Sprintf("quick question %d about sqlite indexes", i), ago(days(float64(3 + i*7))), ""},
			{"assistant", "Covering index on (a, b) suffices.", ago(days(float64(3 + i*7))).Add(time.Minute), ""},
		})
	}
	return root
}

func syntheticModel(t *testing.T) *Model {
	t.Helper()
	dir := t.TempDir()
	root := syntheticCorpus(t, dir, time.Now())
	ix, err := index.Open(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	if _, err := ix.Refresh(context.Background(), root, nil); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{SessionsDir: root, DataDir: dir, PiBin: "true"}
	cfg.Weights = config.WeightsConfig{Visits: 3, Turns: 1, Compactions: 1.5, Span: 1, Star: 5, RecencyDays: 30, RecencyFloor: 0.4, VisitGapMin: 120, OneShotTurns: 3}
	m := New(cfg, ix, nil)
	m.anim.on = false
	m.reload()
	return m
}

func settle(m *Model) {
	if cmd := m.loadDetail(); cmd != nil {
		m.Update(cmd())
	}
}

func assertFits(t *testing.T, name, screen string, w int) {
	t.Helper()
	for i, line := range strings.Split(screen, "\n") {
		if got := width(line); got > w {
			t.Errorf("%s line %d overflows: %d > %d cells", name, i, got, w)
		}
	}
}

// TestRenderSynthetic renders every screen against an invented corpus at
// three widths. It runs by default and touches no user data.
func TestRenderSynthetic(t *testing.T) {
	for _, w := range []int{90, 130, 180} {
		t.Run(fmt.Sprintf("w%d", w), func(t *testing.T) {
			m := syntheticModel(t)
			m.Update(tea.WindowSizeMsg{Width: w, Height: 36})
			if len(m.rows) == 0 {
				t.Fatal("no rows from synthetic corpus")
			}
			settle(m)
			browse := m.View()
			assertFits(t, "browse", browse, w)
			for _, want := range []string{"Pantry Search Ranking", "one-shots hidden"} {
				if !strings.Contains(browse, want) {
					t.Errorf("browse missing %q", want)
				}
			}

			m.input.SetValue("sqlite")
			m.searchSeq++
			m.Update(m.runSearch("sqlite")())
			settle(m)
			search := m.View()
			assertFits(t, "search", search, w)
			if !strings.Contains(search, "Sprinkler") {
				t.Errorf("search should surface the sprinkler session")
			}
			// Search mode must not hide one-shots that match the query.
			if len(m.rows) < 6 {
				t.Errorf("search should include matching one-shots, got %d rows", len(m.rows))
			}

			m.input.SetValue("")
			m.searchSeq++
			m.Update(m.runSearch("")())
			m.toggleGrouped()
			if len(m.groups) > 0 {
				m.toggleGroup(m.groups[0])
			}
			settle(m)
			assertFits(t, "grouped", m.View(), w)

			m.toggleJournal()
			m.cursor = 1
			settle(m)
			assertFits(t, "journal", m.View(), w)

			m.help = true
			assertFits(t, "help", m.View(), w)
			if os.Getenv("PILORE_TEST_DUMP") != "" {
				t.Log("\n" + browse + "\n" + search)
			}
		})
	}
}
