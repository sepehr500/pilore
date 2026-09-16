package tui

import (
	"math"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Animations are short (≤ 350ms), explain a state change, and cost nothing
// when idle: the tick loop runs only while something is in flight.
//
//   cursor  the selection marker widens ▏▎▍▌ when the cursor lands
//   star    a fresh star shows ✦ for a beat before settling to ★
//   spinner a braille spinner in the header while the index refreshes
//
// Nothing here blinks: every animation is a monotonic transition, so a
// terminal that drops frames just sees it settle sooner. The history
// sparklines are deliberately static: they are a record, and animating a
// record implies something happened to it.

const (
	frame     = 33 * time.Millisecond
	cursorDur = 120 * time.Millisecond
	starDur   = 200 * time.Millisecond
)

type animMsg time.Time

// anims is the per-model animation state.
type anims struct {
	on      bool // config: animations enabled
	ticking bool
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
	if now.Sub(a.cursor) < cursorDur {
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
