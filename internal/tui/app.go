// Package tui is the Bubble Tea front end: an importance-sorted session table
// with a detail pane, keyword drill-down, and (later) grouped/journal views.
package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/sepehr500/pilore/internal/config"
	"github.com/sepehr500/pilore/internal/index"
	"github.com/sepehr500/pilore/internal/score"
	"github.com/sepehr500/pilore/internal/store"
)

const (
	searchDebounce = 60 * time.Millisecond
	minDetailWidth = 112 // below this the detail pane is hidden
)

// Model is the root Bubble Tea model.
type Model struct {
	cfg     *config.Config
	ix      *index.Index
	st      *store.Store
	weights score.Weights
	theme   Theme
	axis    score.Axis

	width, height int
	now           time.Time

	// Data
	metas  []*index.Meta
	stars  map[string]bool
	hits   []*index.Hit // nil when not searching
	rows   []row
	hidden int // one-shots hidden from the current list

	// View state
	help         bool
	anim         anims
	starCmd      tea.Cmd
	helpScroll   int
	grouped      bool
	journal      bool
	weeks        []*week
	jitems       []journalItem
	expanded     map[string]bool
	groups       []*group
	items        []listItem // grouped view: headers + rows of expanded groups
	projDetail   *projectDetail
	cursor       int
	offset       int
	sort         sortKey
	showOneShots bool
	showDetail   bool
	searching    bool // search box focused
	input        textinput.Model
	query        string // last query actually searched
	searchSeq    int
	hitCursor    int // which matched turn the detail pane centres on

	// Detail pane cache for the selected row.
	detail *detailData

	// Index refresh
	indexing  bool
	progress  index.Progress
	progressC chan tea.Msg
	status    string
	err       error
}

// New builds the root model. The index is opened but not refreshed; Init
// kicks off the incremental refresh in the background.
func New(cfg *config.Config, ix *index.Index, st *store.Store) *Model {
	in := textinput.New()
	in.Prompt = ""
	in.Placeholder = "search to drill down ›"
	in.CharLimit = 200
	m := &Model{
		cfg: cfg, ix: ix, st: st,
		weights:    cfg.ScoreWeights(),
		theme:      defaultTheme(),
		axis:       score.DefaultAxis,
		now:        time.Now(),
		showDetail: true,
		input:      in,
		stars:      map[string]bool{},
		expanded:   map[string]bool{},
		searching:  true,
		anim:       anims{on: cfg.Animate()},
	}
	m.reload()
	return m
}

// ---------------------------------------------------------------------------
// Messages
// ---------------------------------------------------------------------------

type (
	progressMsg    index.Progress
	refreshDoneMsg struct {
		stats index.Stats
		err   error
	}
	searchTickMsg   struct{ seq int }
	searchResultMsg struct {
		seq   int
		query string
		hits  []*index.Hit
		err   error
	}
	detailMsg struct {
		file string
		data *detailData
	}
	projectDetailMsg struct {
		key  string
		data *projectDetail
	}
	openedMsg struct{ err error }
)

// ---------------------------------------------------------------------------
// Init / Update
// ---------------------------------------------------------------------------

func (m *Model) Init() tea.Cmd {
	return tea.Batch(m.input.Focus(), m.startRefresh(), m.loadDetail(), m.enterAnim())
}

func (m *Model) startRefresh() tea.Cmd {
	if m.indexing {
		return nil
	}
	m.indexing = true
	m.progress = index.Progress{}
	ch := make(chan tea.Msg, 16)
	m.progressC = ch
	go func() {
		st, err := m.ix.RefreshAll(context.Background(), m.cfg.SourceDirs(), func(p index.Progress) {
			// Coalesce: drop progress if the UI is behind.
			select {
			case ch <- progressMsg(p):
			default:
			}
		})
		ch <- refreshDoneMsg{st, err}
	}()
	return waitFor(ch)
}

func waitFor(ch chan tea.Msg) tea.Cmd {
	return func() tea.Msg { return <-ch }
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clamp()
		return m, nil

	case progressMsg:
		m.progress = index.Progress(msg)
		return m, tea.Batch(waitFor(m.progressC), m.kick())

	case animMsg:
		return m, m.onTick(time.Time(msg))

	case refreshDoneMsg:
		m.indexing = false
		if msg.err != nil {
			m.err = msg.err
		} else if msg.stats.Indexed > 0 || msg.stats.Removed > 0 {
			m.reload()
			m.status = fmt.Sprintf("indexed %d · %s", msg.stats.Indexed, msg.stats.Elapsed.Round(time.Millisecond))
			if m.query != "" {
				return m, m.runSearch(m.query)
			}
			return m, tea.Batch(m.loadDetail(), m.enterAnim())
		}
		return m, nil

	case searchTickMsg:
		if msg.seq != m.searchSeq {
			return m, nil
		}
		return m, m.runSearch(strings.TrimSpace(m.input.Value()))

	case searchResultMsg:
		if msg.seq != m.searchSeq {
			return m, nil
		}
		m.query = msg.query
		if msg.err != nil {
			m.err = msg.err
		}
		if msg.query == "" {
			m.hits = nil
		} else {
			m.hits = msg.hits
			if m.hits == nil {
				m.hits = []*index.Hit{}
			}
		}
		m.rebuild()
		m.cursor, m.offset, m.hitCursor = 0, 0, 0
		return m, m.loadDetail()

	case detailMsg:
		if r := m.selected(); r != nil && r.meta.File == msg.file {
			m.detail = msg.data
		}
		return m, nil

	case projectDetailMsg:
		if g := m.selectedGroup(); g != nil && g.key == msg.key {
			m.projDetail = msg.data
		}
		return m, nil

	case openedMsg:
		if msg.err != nil {
			m.err = msg.err
		}
		m.now = time.Now()
		return m, m.startRefresh()

	case tea.KeyMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()

	if m.help {
		switch key {
		case "ctrl+c":
			return m, tea.Quit
		case "down", "j":
			m.helpScroll++
		case "up", "k":
			m.helpScroll--
		case "pgdown", "ctrl+d":
			m.helpScroll += 10
		case "pgup", "ctrl+u":
			m.helpScroll -= 10
		default:
			m.help = false
			m.helpScroll = 0
		}
		return m, nil
	}
	if key == "f1" || (key == "?" && !m.searching) {
		m.help = true
		return m, nil
	}

	// Keys that work in both modes: navigation, open, and ctrl commands.
	if model, cmd, ok := m.commonKey(key); ok {
		return model, cmd
	}

	// Search box has focus: it eats printable keys.
	if m.searching {
		switch key {
		case "esc":
			if m.input.Value() == "" {
				m.searching = false
				m.input.Blur()
				return m, nil
			}
			m.input.SetValue("")
			return m, m.scheduleSearch()
		case "tab":
			if m.hits != nil {
				m.hitCursor++
				return m, m.loadDetail()
			}
			m.searching = false
			m.input.Blur()
			return m, nil
		}
		var cmd tea.Cmd
		before := m.input.Value()
		m.input, cmd = m.input.Update(msg)
		if m.input.Value() != before {
			return m, tea.Batch(cmd, m.scheduleSearch())
		}
		return m, cmd
	}

	// Command mode: single-letter shortcuts.
	switch key {
	case "q":
		return m, tea.Quit
	case "esc":
		if m.query != "" || m.input.Value() != "" {
			m.input.SetValue("")
			return m, m.scheduleSearch()
		}
		return m, tea.Quit
	case "/", "i":
		m.searching = true
		return m, m.input.Focus()
	case "tab":
		m.hitCursor++
		return m, m.loadDetail()
	case "j":
		m.move(1)
	case "k":
		m.move(-1)
	case "g":
		return m.toggleGrouped()
	case "J":
		return m.toggleJournal()
	case "s":
		return m.cycleSort()
	case " ":
		m.showDetail = !m.showDetail
	case "*":
		m.toggleStar()
		return m, m.takeStarCmd()
	case "l":
		if g := m.selectedGroup(); g != nil && !g.expanded {
			m.toggleGroup(g)
		}
		return m, nil
	case "h":
		return m.collapseKey()
	case "[", "]":
		return m.jumpWeek(key == "]")
	}
	return m, m.loadDetailIfMoved()
}

// commonKey handles keys that behave identically whether or not the search
// box is focused. ok=false means the key was not consumed.
func (m *Model) commonKey(key string) (tea.Model, tea.Cmd, bool) {
	switch key {
	case "ctrl+c":
		return m, tea.Quit, true
	case "enter":
		if g := m.selectedGroup(); g != nil {
			m.toggleGroup(g)
			return m, nil, true
		}
		model, cmd := m.open()
		return model, cmd, true
	case "down":
		m.move(1)
	case "up":
		m.move(-1)
	case "pgdown", "ctrl+d":
		m.move(m.pageSize())
	case "pgup", "ctrl+u":
		m.move(-m.pageSize())
	case "home":
		m.cursor = 0
		m.clamp()
	case "end":
		m.cursor = m.listLen() - 1
		m.clamp()
	case "right":
		if g := m.selectedGroup(); g != nil && !g.expanded {
			m.toggleGroup(g)
		}
		return m, nil, true
	case "left":
		model, cmd := m.collapseKey()
		return model, cmd, true
	case "shift+down":
		m.hitCursor++
		return m, m.loadDetail(), true
	case "shift+up":
		if m.hitCursor > 0 {
			m.hitCursor--
		}
		return m, m.loadDetail(), true
	case "ctrl+s":
		model, cmd := m.cycleSort()
		return model, cmd, true
	case "ctrl+g":
		model, cmd := m.toggleGrouped()
		return model, cmd, true
	case "ctrl+t":
		model, cmd := m.toggleJournal()
		return model, cmd, true
	case "ctrl+p":
		m.showDetail = !m.showDetail
		return m, nil, true
	case "ctrl+n":
		m.showOneShots = !m.showOneShots
		m.rebuild()
		m.clamp()
		return m, tea.Batch(m.loadDetail(), m.enterAnim()), true
	case "ctrl+k":
		m.toggleStar()
		return m, m.takeStarCmd(), true
	case "ctrl+r":
		return m, m.startRefresh(), true
	default:
		return m, nil, false
	}
	return m, m.loadDetailIfMoved(), true
}

func (m *Model) cycleSort() (tea.Model, tea.Cmd) {
	m.sort = (m.sort + 1) % sortKeyCount
	if m.sort == sortRelevance && m.hits == nil {
		m.sort = sortImportance
	}
	m.rebuild()
	m.cursor, m.offset = 0, 0
	return m, tea.Batch(m.loadDetail(), m.enterAnim())
}

func (m *Model) toggleGrouped() (tea.Model, tea.Cmd) {
	m.grouped = !m.grouped
	m.journal = false
	m.rebuild()
	m.cursor, m.offset = 0, 0
	return m, tea.Batch(m.loadDetail(), m.enterAnim())
}

func (m *Model) toggleJournal() (tea.Model, tea.Cmd) {
	m.journal = !m.journal
	m.grouped = false
	m.rebuild()
	m.cursor, m.offset = 0, 0
	return m, tea.Batch(m.loadDetail(), m.enterAnim())
}

func (m *Model) takeStarCmd() tea.Cmd {
	c := m.starCmd
	m.starCmd = nil
	return c
}

func (m *Model) toggleStar() {
	r := m.selected()
	if r == nil || m.st == nil {
		return
	}
	starred := !r.starred
	if err := m.st.SetStar(r.meta.File, starred); err != nil {
		m.err = err
		return
	}
	m.stars[r.meta.File] = starred
	m.rebuild()
	if starred {
		m.starCmd = m.starAnim(r.meta.File)
	}
}

// collapseKey folds the selected group, or the group of the selected row.
func (m *Model) collapseKey() (tea.Model, tea.Cmd) {
	if g := m.selectedGroup(); g != nil && g.expanded {
		m.toggleGroup(g)
		return m, nil
	}
	if m.grouped && m.cursor < len(m.items) && m.items[m.cursor].row != nil {
		g := m.items[m.cursor].group
		m.toggleGroup(g)
		for i, it := range m.items {
			if it.group == g && it.row == nil {
				m.cursor = i
				break
			}
		}
		m.clamp()
		return m, m.loadDetail()
	}
	return m, nil
}

func (m *Model) jumpWeek(forward bool) (tea.Model, tea.Cmd) {
	if !m.journal {
		return m, nil
	}
	step := -1
	if forward {
		step = 1
	}
	for i := m.cursor + step; i >= 0 && i < len(m.jitems); i += step {
		if m.jitems[i].entry == nil {
			m.cursor = i
			break
		}
	}
	m.clamp()
	return m, m.loadDetail()
}

// ---------------------------------------------------------------------------
// Data plumbing
// ---------------------------------------------------------------------------

func (m *Model) reload() {
	metas, err := m.ix.Sessions()
	if err != nil {
		m.err = err
		return
	}
	m.metas = metas
	if m.st != nil {
		if stars, err := m.st.Stars(); err == nil {
			m.stars = stars
		}
	}
	m.rebuild()
	m.clamp()
}

func (m *Model) rebuild() {
	m.now = time.Now()
	m.rows = buildRows(m.metas, m.hits, m.stars, m.weights, m.sort, m.showOneShots, m.now)
	if m.showOneShots {
		m.hidden = 0
	} else {
		m.hidden = countOneShots(m.metas, m.hits, m.stars, m.weights, m.now)
	}
	if m.grouped {
		m.groups = buildGroups(m.rows, m.metas, m.stars, m.weights, m.axis, m.expanded, m.now)
		m.items = flatten(m.groups)
	} else {
		m.groups, m.items = nil, nil
	}
	if m.journal {
		m.weeks = buildJournal(m.rows, m.weights, m.now)
		m.jitems = flattenJournal(m.weeks)
	} else {
		m.weeks, m.jitems = nil, nil
	}
}

func (m *Model) toggleGroup(g *group) {
	g.expanded = !g.expanded
	m.expanded[g.key] = g.expanded
	m.items = flatten(m.groups)
	m.clamp()
}

// listLen is the number of selectable lines in the current view.
func (m *Model) listLen() int {
	switch {
	case m.journal:
		return len(m.jitems)
	case m.grouped:
		return len(m.items)
	}
	return len(m.rows)
}

// selectedGroup returns the group header under the cursor, if any.
func (m *Model) selectedGroup() *group {
	if !m.grouped || m.cursor >= len(m.items) || m.items[m.cursor].row != nil {
		return nil
	}
	return m.items[m.cursor].group
}

func (m *Model) scheduleSearch() tea.Cmd {
	m.searchSeq++
	seq := m.searchSeq
	return tea.Tick(searchDebounce, func(time.Time) tea.Msg { return searchTickMsg{seq} })
}

func (m *Model) runSearch(q string) tea.Cmd {
	seq := m.searchSeq
	ix := m.ix
	return func() tea.Msg {
		if q == "" {
			return searchResultMsg{seq: seq, query: ""}
		}
		hits, err := ix.Search(q)
		return searchResultMsg{seq: seq, query: q, hits: hits, err: err}
	}
}

var lastDetailFile string

func (m *Model) loadDetailIfMoved() tea.Cmd {
	kick := m.kick() // the cursor marker may be animating
	if g := m.selectedGroup(); g != nil {
		if "group:"+g.key == lastDetailFile {
			return kick
		}
		return tea.Batch(m.loadDetail(), kick)
	}
	if r := m.selected(); r == nil || r.meta.File == lastDetailFile {
		return kick
	}
	return tea.Batch(m.loadDetail(), kick)
}

func (m *Model) loadDetail() tea.Cmd {
	if g := m.selectedGroup(); g != nil {
		lastDetailFile = "group:" + g.key
		m.projDetail = nil
		ix, gg := m.ix, g
		return func() tea.Msg { return projectDetailMsg{key: gg.key, data: fetchProjectDetail(ix, gg)} }
	}
	r := m.selected()
	if r == nil {
		m.detail = nil
		lastDetailFile = ""
		return nil
	}
	lastDetailFile = r.meta.File
	m.detail = nil
	ix, weights, terms, hitCursor, rr := m.ix, m.weights, index.Terms(m.query), m.hitCursor, *r
	// Roughly a third of the pane below the fixed sections, ~3 lines per turn.
	want := (m.height - 22) / 4
	return func() tea.Msg {
		return detailMsg{file: rr.meta.File, data: fetchDetail(ix, weights, &rr, terms, hitCursor, want)}
	}
}

func (m *Model) open() (tea.Model, tea.Cmd) {
	r := m.selected()
	if r == nil {
		return m, nil
	}
	bin, args := m.cfg.Opener(r.meta.File)
	c := exec.Command(bin, args...)
	c.Dir = r.meta.CWD
	return m, tea.ExecProcess(c, func(err error) tea.Msg { return openedMsg{err} })
}

// ---------------------------------------------------------------------------
// Selection helpers
// ---------------------------------------------------------------------------

func (m *Model) selected() *row {
	if m.journal {
		if m.cursor < 0 || m.cursor >= len(m.jitems) || m.jitems[m.cursor].entry == nil {
			return nil
		}
		return m.jitems[m.cursor].entry.row
	}
	if m.grouped {
		if m.cursor < 0 || m.cursor >= len(m.items) {
			return nil
		}
		return m.items[m.cursor].row
	}
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	return &m.rows[m.cursor]
}

func (m *Model) move(d int) {
	before := m.cursor
	m.cursor += d
	m.hitCursor = 0
	m.clamp()
	if m.cursor != before && m.anim.on {
		m.anim.cursor = time.Now()
	}
}

func (m *Model) clamp() {
	if m.cursor >= m.listLen() {
		m.cursor = m.listLen() - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	ps := m.pageSize()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+ps {
		m.offset = m.cursor - ps + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

// pageSize is how many rows fit in the table body.
func (m *Model) pageSize() int {
	// header(1) + controls(1) + blank(1) + axis(1) + colhead(1) + rows + footer-note(1) + help(1)
	n := m.height - 7
	if n < 1 {
		return 1
	}
	return n
}

func (m *Model) detailVisible() bool {
	return m.showDetail && m.width >= minDetailWidth
}

// detailWidth is ~38% of the terminal, clamped so both panes stay readable.
func (m *Model) detailWidth() int {
	return max(40, min(64, m.width*38/100))
}
