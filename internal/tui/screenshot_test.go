package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/sepehr500/pilore/internal/config"
	"github.com/sepehr500/pilore/internal/index"
)

// TestScreenshots renders README screenshots from an invented corpus.
// Gated: PILORE_SCREENSHOT_OUT=dir go test ./internal/tui/ -run Screenshots
// Then: freeze --language ansi <dir>/browse.ans -o assets/screenshot-browse.png
// TestDemoCorpus writes the synthetic corpus to a stable directory so a real
// terminal session (e.g. a vhs tape for the README gif) can browse it.
// Gated: PILORE_CORPUS_OUT=dir go test ./internal/tui/ -run DemoCorpus
func TestDemoCorpus(t *testing.T) {
	out := os.Getenv("PILORE_CORPUS_OUT")
	if out == "" {
		t.Skip("set PILORE_CORPUS_OUT to write the demo corpus")
	}
	os.RemoveAll(out)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	demoCorpus(t, out)
	t.Logf("demo corpus: %s", out)
}

func TestScreenshots(t *testing.T) {
	out := os.Getenv("PILORE_SCREENSHOT_OUT")
	if out == "" {
		t.Skip("set PILORE_SCREENSHOT_OUT to render screenshots")
	}
	// Tests have no TTY; force colour so the capture looks like a terminal.
	lipgloss.SetColorProfile(termenv.TrueColor)
	lipgloss.SetHasDarkBackground(true)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })
	dir := t.TempDir()
	root := demoCorpus(t, dir)
	ix, err := index.Open(filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if _, err := ix.Refresh(context.Background(), root, nil); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{SessionsDir: root, DataDir: dir, PiBin: "pi"}
	cfg.Weights = config.WeightsConfig{Visits: 3, Turns: 1, Compactions: 1.5, Span: 1, Star: 4, RecencyDays: 30, RecencyFloor: 0.4, VisitGapMin: 120, OneShotTurns: 3}
	m := New(cfg, ix, nil)
	m.anim.on = false
	m.theme = brandTheme()
	m.reload()
	m.stars["*"] = true
	// Star one row so the glyph appears.
	for _, r := range m.rows {
		if strings.HasPrefix(r.meta.Name, "Pantry Search") {
			m.stars[r.meta.File] = true
		}
	}
	m.rebuild()
	m.Update(tea.WindowSizeMsg{Width: 164, Height: 30})
	m.cursor = 0
	settle(m)
	os.MkdirAll(out, 0o755)
	os.WriteFile(filepath.Join(out, "browse.ans"), []byte(m.View()), 0o644)

	m.input.SetValue("broke the test")
	m.searchSeq++
	m.Update(m.runSearch("broke the test")())
	m.cursor = 1
	settle(m)
	os.WriteFile(filepath.Join(out, "search.ans"), []byte(m.View()), 0o644)

	m.input.SetValue("")
	m.searchSeq++
	m.Update(m.runSearch("")())
	m.toggleGrouped()
	if len(m.groups) > 0 {
		m.toggleGroup(m.groups[0])
	}
	settle(m)
	os.WriteFile(filepath.Join(out, "grouped.ans"), []byte(m.View()), 0o644)
}

// brandTheme is defaultTheme with the logo palette as truecolor, so the
// capture is not at the mercy of the rasteriser's ANSI palette.
func brandTheme() Theme {
	amber, teal := lipgloss.Color("#e5a50a"), lipgloss.Color("#4a9e8f")
	text, muted, dim, selBg := lipgloss.Color("#f5efe0"), lipgloss.Color("#b8b2a4"), lipgloss.Color("#6e6a60"), lipgloss.Color("#33312c")
	return Theme{
		Text:           lipgloss.NewStyle().Foreground(text),
		Muted:          lipgloss.NewStyle().Foreground(muted),
		Dim:            lipgloss.NewStyle().Foreground(dim),
		Accent:         lipgloss.NewStyle().Foreground(amber),
		User:           lipgloss.NewStyle().Foreground(teal),
		Warn:           lipgloss.NewStyle().Foreground(lipgloss.Color("#d9534f")),
		Good:           lipgloss.NewStyle().Foreground(teal),
		Selected:       lipgloss.NewStyle().Background(selBg).Foreground(text).Bold(true),
		SelectedAccent: lipgloss.NewStyle().Background(selBg).Foreground(amber).Bold(true),
		Match:          lipgloss.NewStyle().Foreground(amber).Bold(true),
		SelectedMatch:  lipgloss.NewStyle().Background(selBg).Foreground(amber).Bold(true).Underline(true),
		Rule:           lipgloss.NewStyle().Foreground(dim),
		Header:         lipgloss.NewStyle().Foreground(muted),
		Bar:            lipgloss.NewStyle().Foreground(amber).Background(selBg).Bold(true),
	}
}

var followUps = []string{
	"add a test for that", "now handle the edge case where the input is empty", "run it against last week's data",
	"tighten the error message", "that broke the other test, take a look", "make it configurable",
	"commit and summarise what changed", "why is this slower than before?", "ok, do the same for the other module",
	"can you explain the tradeoff here", "revert the last change and try the simpler approach", "looks good, ship it",
}

// demoCorpus writes ~30 invented sessions across six hobby projects with
// varied shapes: long revisited work, bursts, one-shots, unnamed sessions.
func demoCorpus(t *testing.T, dir string) string {
	t.Helper()
	rng := rand.New(rand.NewSource(7))
	now := time.Now()
	root := filepath.Join(dir, "sessions")
	line := func(v any) string { b, _ := json.Marshal(v); return string(b) + "\n" }

	type sess struct {
		project, name string
		visits        []time.Duration // ago, per visit start
		turnsPerVisit int
		compactions   int
		cost          float64
		files         []string
		firstMsg      string
	}
	write := func(s sess, id int) {
		cwd := "/home/u/code/" + s.project
		d := filepath.Join(root, "--home-u-code-"+s.project+"--")
		os.MkdirAll(d, 0o755)
		var b strings.Builder
		first := now.Add(-s.visits[0])
		sid := fmt.Sprintf("%08x", id)
		b.WriteString(line(map[string]any{"type": "session", "version": 3, "id": sid, "timestamp": first.UTC().Format(time.RFC3339Nano), "cwd": cwd}))
		prev := ""
		n := 0
		perTurnCost := s.cost / float64(max(1, len(s.visits)*s.turnsPerVisit))
		for vi, ago := range s.visits {
			base := now.Add(-ago)
			for i := 0; i < s.turnsPerVisit; i++ {
				at := base.Add(time.Duration(i) * time.Duration(4+rng.Intn(9)) * time.Minute)
				text := s.firstMsg
				if vi > 0 || i > 0 {
					text = followUps[rng.Intn(len(followUps))]
				}
				uid := fmt.Sprintf("%s-u%d", sid, n)
				b.WriteString(line(map[string]any{"type": "message", "id": uid, "parentId": prev, "timestamp": at.UTC().Format(time.RFC3339Nano),
					"message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": text}}, "timestamp": at.UnixMilli()}}))
				aid := fmt.Sprintf("%s-a%d", sid, n)
				content := []map[string]any{{"type": "text", "text": "Working on it."}}
				if len(s.files) > 0 {
					file := s.files[rng.Intn(len(s.files))]
					content = append(content, map[string]any{"type": "toolCall", "id": "c" + aid, "name": "edit", "arguments": map[string]any{"path": file}})
				}
				b.WriteString(line(map[string]any{"type": "message", "id": aid, "parentId": uid, "timestamp": at.Add(40 * time.Second).UTC().Format(time.RFC3339Nano),
					"message": map[string]any{"role": "assistant", "model": "example/model-1", "usage": map[string]any{"cost": map[string]any{"total": perTurnCost}}, "content": content}}))
				prev = aid
				n++
			}
			if vi < s.compactions {
				cid := fmt.Sprintf("%s-k%d", sid, vi)
				b.WriteString(line(map[string]any{"type": "compaction", "id": cid, "parentId": prev, "timestamp": base.Add(time.Hour).UTC().Format(time.RFC3339Nano), "summary": "context summarised"}))
				prev = cid
			}
		}
		if s.name != "" {
			b.WriteString(line(map[string]any{"type": "session_info", "id": sid + "-n", "parentId": prev, "timestamp": first.UTC().Format(time.RFC3339Nano), "name": s.name}))
		}
		os.WriteFile(filepath.Join(d, first.UTC().Format("2006-01-02T15-04-05-000Z")+"_"+sid+".jsonl"), []byte(b.String()), 0o644)
	}
	d := func(days float64) time.Duration { return time.Duration(days * 24 * float64(time.Hour)) }
	h := func(hours float64) time.Duration { return time.Duration(hours * float64(time.Hour)) }

	sessions := []sess{
		{"pantry", "Pantry Search Ranking", []time.Duration{d(21), d(17), d(13), d(9), d(5), d(1.2), h(3)}, 9, 3, 18.4, []string{"src/search/rank.go", "src/search/bm25.go", "src/search/rank_test.go"}, "refine the pantry search ranking so partial ingredient names match"},
		{"pantry", "Recipe Import Parser", []time.Duration{d(2.1), d(1.1), h(5)}, 6, 1, 4.9, []string{"src/import/recipe.go", "src/import/recipe_test.go"}, "the recipe importer drops the last ingredient when the list ends with a blank line"},
		{"pantry", "Shopping List Dedup", []time.Duration{d(30), d(28)}, 5, 0, 2.2, []string{"src/list/merge.go"}, "merge duplicate items on the shopping list, sum quantities"},
		{"pantry", "", []time.Duration{d(45)}, 7, 0, 1.1, []string{"Makefile"}, "why does make test rebuild the sqlite driver every time"},
		{"garden", "Sprinkler Schedule Solver", []time.Duration{d(9), d(8), d(6.5), h(7)}, 7, 1, 6.3, []string{"solver/pack.go", "solver/store.go", "solver/config.go"}, "write a solver that schedules sprinkler zones so total flow never exceeds the pump limit"},
		{"garden", "Soil Sensor Calibration", []time.Duration{d(60), d(59), d(58)}, 6, 1, 3.7, []string{"firmware/adc.c", "firmware/calib.c"}, "calibrate the capacitive soil sensor against three reference samples"},
		{"garden", "Frost Alert Webhook", []time.Duration{d(12)}, 8, 0, 1.6, []string{"alerts/frost.go"}, "send a webhook when the overnight forecast drops below 2°C"},
		{"garden", "", []time.Duration{d(40)}, 2, 0, 0.3, nil, "what does this error mean: sqlite database is locked"},
		{"ledger", "Monthly Close Automation", []time.Duration{d(95), d(64), d(33), d(3)}, 10, 2, 14.2, []string{"close/reconcile.py", "close/report.py", "close/rules.yaml"}, "automate the monthly close: reconcile the bank export against the ledger and flag mismatches"},
		{"ledger", "CSV Bank Export Quirks", []time.Duration{d(66), d(65)}, 5, 0, 1.9, []string{"close/parse_csv.py"}, "the bank export has a trailing summary row and sometimes uses semicolons"},
		{"ledger", "Budget Variance Chart", []time.Duration{d(20)}, 5, 0, 0.9, []string{"charts/variance.py"}, "plot budget vs actual per category as a small multiples chart"},
		{"ledger", "", []time.Duration{d(6)}, 1, 0, 0.1, nil, "how do I round half to even in python"},
		{"dotfiles", "Terminal Theme Sync", []time.Duration{d(75), d(74), d(5)}, 4, 0, 2.4, []string{"theme/sync.sh", "theme/editor.lua"}, "sync my terminal theme from the system palette"},
		{"dotfiles", "Keyboard Layer Remap", []time.Duration{d(50)}, 6, 0, 1.2, []string{"kbd/layers.json"}, "move the arrow cluster onto a hold layer under the home row"},
		{"dotfiles", "", []time.Duration{d(15)}, 2, 0, 0.2, nil, "which fish config file runs for non-interactive shells"},
		{"dotfiles", "", []time.Duration{d(8)}, 1, 0, 0.1, nil, "shortcut to swap two panes"},
		{"birdcam", "Motion Clip Extraction", []time.Duration{d(18), d(16), d(15), d(14)}, 8, 2, 9.8, []string{"clips/motion.py", "clips/ffmpeg.py", "clips/motion_test.py"}, "extract 10s clips around motion events from the birdfeeder camera stream"},
		{"birdcam", "Species Classifier Eval", []time.Duration{d(11), d(10)}, 7, 1, 7.1, []string{"model/eval.py", "model/labels.csv"}, "evaluate the species classifier on last week's clips and report per-class recall"},
		{"birdcam", "Nightly Upload Job", []time.Duration{d(4), h(30)}, 4, 0, 1.4, []string{"jobs/upload.sh"}, "upload the day's best clips to the shared album every night at 2am"},
		{"birdcam", "", []time.Duration{d(25)}, 3, 0, 0.4, nil, "ffmpeg flag to drop audio"},
		{"boardgame", "Turn Resolution Engine", []time.Duration{d(120), d(110), d(100), d(90), d(2)}, 9, 3, 21.0, []string{"engine/turn.ts", "engine/rules.ts", "engine/turn.test.ts"}, "implement simultaneous turn resolution with tie-breaks by initiative"},
		{"boardgame", "Hex Grid Pathfinding", []time.Duration{d(85), d(84)}, 6, 0, 3.3, []string{"engine/hex.ts", "engine/astar.ts"}, "A* over a hex grid with terrain costs"},
		{"boardgame", "Save File Migration", []time.Duration{d(35)}, 5, 1, 2.8, []string{"save/migrate.ts"}, "migrate v2 save files to v3 without losing undo history"},
		{"boardgame", "", []time.Duration{d(70)}, 2, 0, 0.2, nil, "is there a typescript enum for hex directions I can reuse"},
		{"boardgame", "", []time.Duration{d(3)}, 1, 0, 0.1, nil, "regenerate the rules pdf"},
	}
	// Extra one-shots for a realistic "hidden" count.
	for i := 0; i < 14; i++ {
		p := []string{"pantry", "garden", "ledger", "dotfiles", "birdcam", "boardgame"}[i%6]
		sessions = append(sessions, sess{p, "", []time.Duration{d(float64(2 + i*6))}, 1 + i%2, 0, 0.05, nil, fmt.Sprintf("quick question %d about the %s build", i+1, p)})
	}
	for i, s := range sessions {
		write(s, 1000+i)
	}
	return root
}
