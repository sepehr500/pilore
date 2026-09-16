package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/sepehr500/pilore/internal/config"
	"github.com/sepehr500/pilore/internal/index"
	"github.com/sepehr500/pilore/internal/store"
)

// TestDemoFrames drives the real model through a scripted session and writes
// one ANSI frame per step plus a manifest of hold durations, for `make demo`
// to rasterise into the README gif. No terminal, browser or real sessions
// are involved: the corpus is the same synthetic one the screenshots use.
//
// Gated: PILORE_DEMO_FRAMES=dir go test ./internal/tui/ -run DemoFrames
func TestDemoFrames(t *testing.T) {
	out := os.Getenv("PILORE_DEMO_FRAMES")
	if out == "" {
		t.Skip("set PILORE_DEMO_FRAMES to render demo frames")
	}
	os.RemoveAll(out)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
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
	st, err := store.Open(filepath.Join(dir, "user.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := &config.Config{SessionsDir: root, PiBin: "pi", DataDir: dir}
	cfg.Weights = config.WeightsConfig{Visits: 3, Turns: 1, Compactions: 1.5, Span: 1, Star: 4, RecencyDays: 30, RecencyFloor: 0.4, VisitGapMin: 120, OneShotTurns: 3}
	m := New(cfg, ix, st)
	m.anim.on = false
	m.theme = brandTheme()
	m.input.Focus() // Init() does this in the real program
	m.reload()
	m.Update(tea.WindowSizeMsg{Width: 150, Height: 34})
	for _, r := range m.rows {
		if r.meta.Name == "Pantry Search Ranking" {
			m.stars[r.meta.File] = true
		}
	}
	m.rebuild()
	settle(m)

	d := &demoRecorder{t: t, m: m, dir: out}
	d.hold(1800) // launch

	// Move through the ranked list.
	for i := 0; i < 3; i++ {
		d.key("down", 450)
	}
	d.hold(700)
	for i := 0; i < 3; i++ {
		d.key("up", 350)
	}
	d.hold(600)

	// Drill down: type a phrase, results narrow live.
	d.typeText("broke the test", 70)
	d.hold(1500)
	d.key("down", 800)
	d.key("tab", 800) // step to the next matched turn
	d.key("tab", 1300)

	// Clear, then group by project.
	d.key("esc", 700)
	d.key("ctrl+g", 1400)
	d.key("down", 500)
	d.key("down", 1300)
	d.key("ctrl+g", 700)

	// Reveal the one-shots, then hide them again.
	d.key("ctrl+n", 1400)
	d.key("ctrl+n", 1200)

	if err := os.WriteFile(filepath.Join(out, "frames.txt"), []byte(d.manifest.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d frames -> %s", d.n, out)
}

type demoRecorder struct {
	t        *testing.T
	m        *Model
	dir      string
	n        int
	manifest strings.Builder
}

// hold snapshots the current screen and holds it for ms milliseconds.
func (d *demoRecorder) hold(ms int) {
	d.n++
	name := fmt.Sprintf("f%04d.ans", d.n)
	screen := d.m.View()
	assertFits(d.t, name, screen, d.m.width)
	if err := os.WriteFile(filepath.Join(d.dir, name), []byte(screen), 0o644); err != nil {
		d.t.Fatal(err)
	}
	fmt.Fprintf(&d.manifest, "%s %d\n", name, ms)
}

// key sends one key and resolves every command it produces synchronously
// (search debounce, detail fetch, group detail), then snapshots.
func (d *demoRecorder) key(k string, holdMs int) {
	var msg tea.KeyMsg
	switch k {
	case "down":
		msg = tea.KeyMsg{Type: tea.KeyDown}
	case "up":
		msg = tea.KeyMsg{Type: tea.KeyUp}
	case "tab":
		msg = tea.KeyMsg{Type: tea.KeyTab}
	case "esc":
		msg = tea.KeyMsg{Type: tea.KeyEsc}
	case "ctrl+g":
		msg = tea.KeyMsg{Type: tea.KeyCtrlG}
	case "ctrl+n":
		msg = tea.KeyMsg{Type: tea.KeyCtrlN}
	default:
		msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
	}
	_, cmd := d.m.Update(msg)
	d.drain(cmd)
	d.hold(holdMs)
}

// typeText sends s one rune at a time, holding after each so the gif shows
// the results narrowing as the query grows.
func (d *demoRecorder) typeText(s string, perCharMs int) {
	for _, r := range s {
		d.key(string(r), perCharMs)
	}
}

// drain runs cmd and feeds its message back, recursively, until the model is
// quiescent. Timer-backed commands (debounce) are collapsed to their message.
func (d *demoRecorder) drain(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	switch v := msg.(type) {
	case nil:
		return
	case tea.BatchMsg:
		for _, c := range v {
			d.drain(c)
		}
		return
	}
	// The debounce tick is the only timer; deliver it immediately.
	if _, ok := msg.(searchTickMsg); ok {
		msg = searchTickMsg{seq: d.m.searchSeq}
	}
	_, next := d.m.Update(msg)
	d.drain(next)
}
