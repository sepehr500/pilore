package tui

import (
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/sepehr500/pilore/internal/config"
	"github.com/sepehr500/pilore/internal/index"
)

// TestRenderRealIndex renders every screen at a wide terminal size against
// the local index and dumps them with -v so layout can be eyeballed without a
// terminal. Opt-in: it logs your real session titles and excerpts.
//
//	PILORE_TEST_REAL=1 PILORE_TEST_QUERY=foo go test ./internal/tui/ -run RealIndex -v
func TestRenderRealIndex(t *testing.T) {
	if os.Getenv("PILORE_TEST_REAL") != "1" {
		t.Skip("set PILORE_TEST_REAL=1 to render against the local index")
	}
	cfg, _ := config.Load()
	if _, err := os.Stat(cfg.IndexPath()); err != nil {
		t.Skip("no local index")
	}
	ix, err := index.Open(cfg.IndexPath())
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	m := New(cfg, ix, nil)
	m.anim.on = false // snapshots must be the settled frame
	m.Update(tea.WindowSizeMsg{Width: 170, Height: 44})
	if len(m.rows) == 0 {
		t.Skip("empty index")
	}
	// Detail loads synchronously through the Cmd.
	if cmd := m.loadDetail(); cmd != nil {
		m.Update(cmd())
	}
	browse := m.View()
	t.Log("\n" + browse)
	for i, line := range strings.Split(browse, "\n") {
		if w := width(line); w > 170 {
			t.Errorf("browse line %d overflows: %d cells", i, w)
		}
	}

	// Drill-down.
	q := os.Getenv("PILORE_TEST_QUERY")
	if q == "" {
		q = "sqlite"
	}
	m.input.SetValue(q)
	m.searchSeq++
	m.Update(m.runSearch(q)())
	if cmd := m.loadDetail(); cmd != nil {
		m.Update(cmd())
	}
	search := m.View()
	t.Log("\n" + search)
	for i, line := range strings.Split(search, "\n") {
		if w := width(line); w > 170 {
			t.Errorf("search line %d overflows: %d cells", i, w)
		}
	}

	// Grouped.
	m.input.SetValue("")
	m.searchSeq++
	m.Update(m.runSearch("")())
	m.grouped = true
	m.rebuild()
	m.cursor, m.offset = 0, 0
	if len(m.groups) > 0 {
		m.toggleGroup(m.groups[0])
	}
	if cmd := m.loadDetail(); cmd != nil {
		m.Update(cmd())
	}
	grouped := m.View()
	t.Log("\n" + grouped)
	for i, line := range strings.Split(grouped, "\n") {
		if w := width(line); w > 170 {
			t.Errorf("grouped line %d overflows: %d cells", i, w)
		}
	}

	// Journal.
	m.grouped, m.journal = false, true
	m.rebuild()
	m.cursor, m.offset = 1, 0
	if cmd := m.loadDetail(); cmd != nil {
		m.Update(cmd())
	}
	journal := m.View()
	t.Log("\n" + journal)
	for i, line := range strings.Split(journal, "\n") {
		if w := width(line); w > 170 {
			t.Errorf("journal line %d overflows: %d cells", i, w)
		}
	}
}
