package tui

import (
	"math"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Animations are short (≤ 350ms), explain a state change, and cost nothing
// when idle: the tick loop runs only while something is in flight.
//
//   enter   sparklines grow from flat on load and view/sort switches
//           (never on search keystrokes; rows are never blanked)
//   cursor  the selection marker widens ▏▎▍▌ when the cursor lands
//   star    a fresh star shows ✦ for a beat before settling to ★
//   spinner a braille spinner in the header while the index refreshes
//
// Nothing here blinks: every animation is a monotonic transition, so a
// terminal that drops frames just sees it settle sooner.

const (
	frame     = 33 * time.Millisecond
	enterDur  = 240 * time.Millisecond
	cursorDur = 120 * time.Millisecond
	starDur   = 200 * time.Millisecond
)

type animMsg time.Time

// anims is the per-model animation state.
type anims struct {
	on      bool // config: animations enabled
	ticking bool
	enter   time.Time
	cursor  time.Time
	stars   map[string]time.Time
}

func easeOut(t float64) float64 {
	t = math.Max(0, math.Min(1, t))
	return 1 - math.Pow(1-t, 3)
}

// progress of an animation started at `at`: 1 when idle or disabled.
func (a *anims) progress(at time.Time, dur time.Duration, now time.Time) float64 {
	if !a.on || at.IsZero() {
		return 1
	}
	return easeOut(float64(now.Sub(at)) / float64(dur))
}

func (a *anims) active(now time.Time) bool {
	if !a.on {
		return false
	}
	if now.Sub(a.enter) < enterDur || now.Sub(a.cursor) < cursorDur {
		return true
	}
	for f, at := range a.stars {
		if now.Sub(at) < starDur {
			return true
		}
		delete(a.stars, f)
	}
	return false
}

// kick starts the tick loop if it is not already running.
func (m *Model) kick() tea.Cmd {
	if !m.anim.on || m.anim.ticking {
		return nil
	}
	m.anim.ticking = true
	return tea.Tick(frame, func(t time.Time) tea.Msg { return animMsg(t) })
}

func (m *Model) onTick(now time.Time) tea.Cmd {
	if m.indexing || m.anim.active(now) {
		return tea.Tick(frame, func(t time.Time) tea.Msg { return animMsg(t) })
	}
	m.anim.ticking = false
	return nil
}

// enterAnim restarts the pour-in; call when the list's contents change
// meaningfully (load, search, view/sort switch) — not on star toggles.
func (m *Model) enterAnim() tea.Cmd {
	if !m.anim.on {
		return nil
	}
	m.anim.enter = time.Now()
	return m.kick()
}

func (m *Model) cursorAnim() tea.Cmd {
	if !m.anim.on {
		return nil
	}
	m.anim.cursor = time.Now()
	return m.kick()
}

func (m *Model) starAnim(file string) tea.Cmd {
	if !m.anim.on {
		return nil
	}
	if m.anim.stars == nil {
		m.anim.stars = map[string]time.Time{}
	}
	m.anim.stars[file] = time.Now()
	return m.kick()
}

// rowEnter returns the sparkline growth factor for a visible row. Rows are
// always drawn; only the bars animate, with a slight top-down stagger.
func (m *Model) rowEnter(i, n int, now time.Time) (visible bool, grow float64) {
	p := m.anim.progress(m.anim.enter, enterDur, now)
	if p >= 1 {
		return true, 1
	}
	stagger := 0.3 / float64(max(1, n))
	start := stagger * float64(i)
	if p <= start {
		return true, 0
	}
	return true, easeOut((p - start) / (1 - start))
}

// growSpark scales block glyphs toward flat: level' = level × f.
// Separators and empty cells are left alone.
func growSpark(s string, f float64) string {
	if f >= 1 {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if i := slices.Index(blockRamp, r); i >= 0 {
			b.WriteRune(blockRamp[int(math.Round(float64(i)*f))])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

var blockRamp = []rune("▁▂▃▄▅▆▇█")

var markerRamp = []string{"▏", "▎", "▍", "▌"}

func (m *Model) markerGlyph(now time.Time) string {
	p := m.anim.progress(m.anim.cursor, cursorDur, now)
	i := min(len(markerRamp)-1, int(p*float64(len(markerRamp))))
	return markerRamp[i]
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func spinner(now time.Time) string {
	return spinnerFrames[(now.UnixMilli()/80)%int64(len(spinnerFrames))]
}

// starGlyph returns the star to draw for a file: ✦ briefly for a fresh star.
func (m *Model) starGlyph(file string, now time.Time) (glyph string, fresh bool) {
	at, ok := m.anim.stars[file]
	if !ok || !m.anim.on || now.Sub(at) >= starDur {
		return "★", false
	}
	return "✦", true
}
