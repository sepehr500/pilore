// Package score derives behavioural signals from a session's user-message
// timestamps: visits, span, importance, sparklines and trend. Everything here
// is pure and cheap, so it runs at render time from the stored timestamps —
// tuning a weight or an axis never requires a reindex.
package score

import (
	"math"
	"strings"
	"time"
)

// Weights are the tunable parameters of the importance score.
type Weights struct {
	VisitsW      float64       // multiplier on ln(1+visits)
	TurnsW       float64       // multiplier on ln(1+user turns)
	CompactionsW float64       // per compaction (linear)
	SpanW        float64       // multiplier on ln(1+span days)
	StarW        float64       // flat bonus for a starred session
	RecencyDays  float64       // e-folding time of the recency multiplier
	RecencyFloor float64       // minimum recency multiplier for very old sessions
	VisitGap     time.Duration // idle time that starts a new visit
	OneShotTurns int           // sessions with 1 visit and <= this many turns are noise
}

// Default weights. Every weight is overridable in config.toml; they are
// applied at render time so changing them never reindexes.
var Default = Weights{
	VisitsW: 3, TurnsW: 1, CompactionsW: 1.5, SpanW: 1, StarW: 4,
	RecencyDays: 30, RecencyFloor: 0.4,
	VisitGap: 2 * time.Hour, OneShotTurns: 3,
}

// Visit is a contiguous burst of user activity.
type Visit struct {
	Start, End time.Time
	Turns      int
}

// Visits clusters sorted user timestamps (ms) with the configured idle gap.
func (w Weights) Visits(userTS []int64) []Visit {
	if len(userTS) == 0 {
		return nil
	}
	gap := w.VisitGap.Milliseconds()
	var out []Visit
	cur := Visit{Start: ms(userTS[0]), End: ms(userTS[0]), Turns: 1}
	for i := 1; i < len(userTS); i++ {
		if userTS[i]-userTS[i-1] > gap {
			out = append(out, cur)
			cur = Visit{Start: ms(userTS[i]), End: ms(userTS[i]), Turns: 1}
			continue
		}
		cur.End = ms(userTS[i])
		cur.Turns++
	}
	return append(out, cur)
}

// Stats is the derived summary for one session.
type Stats struct {
	Visits     int
	SpanDays   float64
	FirstUser  time.Time
	LastUser   time.Time
	Importance float64
	OneShot    bool
}

// Stats computes everything at once for a session.
func (w Weights) Stats(userTS []int64, compactions int, starred bool, now time.Time) Stats {
	var st Stats
	if len(userTS) == 0 {
		return st
	}
	st.FirstUser, st.LastUser = ms(userTS[0]), ms(userTS[len(userTS)-1])
	st.Visits = len(w.Visits(userTS))
	st.SpanDays = st.LastUser.Sub(st.FirstUser).Hours() / 24
	st.OneShot = st.Visits == 1 && len(userTS) <= w.OneShotTurns && compactions == 0 && !starred
	st.Importance = w.Importance(st.Visits, len(userTS), compactions, st.SpanDays, starred, now.Sub(st.LastUser))
	return st
}

// StatsFor computes Stats taking total message volume into account so deep
// single-prompt agent runs (e.g. 50+ assistant/tool messages) are not
// misclassified as throwaway one-shots.
func (w Weights) StatsFor(userTS []int64, messages, compactions int, starred bool, now time.Time) Stats {
	st := w.Stats(userTS, compactions, starred, now)
	if st.OneShot && messages > max(12, w.OneShotTurns*4) {
		st.OneShot = false
	}
	return st
}

// Importance is the ranking score:
//
//	base = visits·ln(1+visits) + turns·ln(1+turns) + compactions·n + span·ln(1+days) [+ star]
//	importance = base × (recency_floor + e^(−age_days / recency_days))
//
// Logs so a 300-turn session is not 10× a 30-turn one; compactions linear
// because each is strong evidence the work outgrew one context; recency
// decays to a floor, not zero, so old sessions fade but never vanish.
func (w Weights) Importance(visits, turns, compactions int, spanDays float64, starred bool, age time.Duration) float64 {
	base := w.VisitsW*math.Log1p(float64(visits)) +
		w.TurnsW*math.Log1p(float64(turns)) +
		w.CompactionsW*float64(compactions) +
		w.SpanW*math.Log1p(math.Max(0, spanDays))
	if starred {
		base += w.StarW
	}
	ageDays := math.Max(0, age.Hours()/24)
	recency := w.RecencyFloor + math.Exp(-ageDays/w.RecencyDays)
	return base * recency
}

// Breakdown returns the human-readable factor lines shown in the detail pane
// ("visits 11 · strong"). Labels are coarse on purpose.
type Factor struct{ Name, Value, Label string }

func (w Weights) Breakdown(st Stats, turns, compactions int, now time.Time) []Factor {
	age := now.Sub(st.LastUser)
	return []Factor{
		{"visits", itoa(st.Visits), bucket(float64(st.Visits), 2, 5, "single", "returning", "strong")},
		{"span", days(st.SpanDays), bucket(st.SpanDays, 1, 7, "one sitting", "multi-day", "sustained")},
		{"user turns", itoa(turns), bucket(float64(turns), 10, 60, "brief", "working", "deep")},
		{"compactions", itoa(compactions), bucket(float64(compactions), 1, 4, "none", "grew", "long-running")},
		{"last", Age(age), bucket(-age.Hours(), -24*14, -24*2, "dormant", "recent", "current")},
	}
}

func bucket(v, lo, hi float64, a, b, c string) string {
	switch {
	case v >= hi:
		return c
	case v >= lo:
		return b
	default:
		return a
	}
}

// ---------------------------------------------------------------------------
// Sparklines
// ---------------------------------------------------------------------------

var blocks = []rune("▁▂▃▄▅▆▇█")

// Axis describes the fixed log-time sparkline: right edge = now.
// Zones are rendered oldest→newest, separated by '│'.
type Axis struct {
	Months, Weeks, Days int
}

// DefaultAxis is 4 monthly · 5 weekly · 7 daily cells = 16 cells + 2 separators.
var DefaultAxis = Axis{Months: 4, Weeks: 5, Days: 7}

// Width is the rendered width in cells.
func (a Axis) Width() int { return a.Months + a.Weeks + a.Days + 2 }

// Label is the header shown once above the lane, aligned to the zones.
func (a Axis) Label() string {
	return pad("4mo", a.Months) + "│" + pad("5wk", a.Weeks) + "│" + pad("7d", a.Days)
}

// Buckets counts user timestamps into the axis cells, oldest first.
// Cell boundaries are measured back from the start of "today" so the
// rightmost day cell is exactly today.
func (a Axis) Buckets(userTS []int64, now time.Time) []int {
	cells := make([]int, a.Months+a.Weeks+a.Days)
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	day := 24 * time.Hour
	dayEdge := dayStart.Add(-time.Duration(a.Days-1) * day)    // start of oldest day cell
	weekEdge := dayEdge.Add(-time.Duration(a.Weeks) * 7 * day) // start of oldest week cell
	monthEdge := weekEdge.Add(-time.Duration(a.Months) * 30 * day)
	for _, t := range userTS {
		ts := ms(t)
		switch {
		case !ts.Before(dayEdge):
			i := int(ts.Sub(dayEdge) / day)
			if i >= a.Days {
				i = a.Days - 1
			}
			cells[a.Months+a.Weeks+i]++
		case !ts.Before(weekEdge):
			i := int(ts.Sub(weekEdge) / (7 * day))
			cells[a.Months+i]++
		case !ts.Before(monthEdge):
			i := int(ts.Sub(monthEdge) / (30 * day))
			cells[i]++
		}
	}
	return cells
}

// Spark renders the buckets as glyphs scaled to the row's own max.
func (a Axis) Spark(userTS []int64, now time.Time) string {
	return a.Render(a.Buckets(userTS, now))
}

// Render turns pre-computed buckets into the glyph string (allows summing
// several sessions' buckets for grouped rows).
func (a Axis) Render(cells []int) string {
	max := 0
	for _, c := range cells {
		if c > max {
			max = c
		}
	}
	var b strings.Builder
	for i, c := range cells {
		if i == a.Months || i == a.Months+a.Weeks {
			b.WriteRune('│')
		}
		b.WriteRune(glyph(c, max))
	}
	return b.String()
}

// WeekSpark is the 7-cell Monday-first day-of-week spark used by journal
// view. Future days in the current week render as spaces.
func WeekSpark(userTS []int64, weekStart time.Time, now time.Time) string {
	cells := make([]int, 7)
	for _, t := range userTS {
		d := int(ms(t).Sub(weekStart).Hours() / 24)
		if d >= 0 && d < 7 {
			cells[d]++
		}
	}
	max := 0
	for _, c := range cells {
		if c > max {
			max = c
		}
	}
	today := int(now.Sub(weekStart).Hours() / 24)
	var b strings.Builder
	for i, c := range cells {
		if i > today {
			b.WriteRune(' ')
		} else {
			b.WriteRune(glyph(c, max))
		}
	}
	return b.String()
}

func glyph(c, max int) rune {
	if c == 0 || max == 0 {
		return '·'
	}
	i := int(math.Round(float64(c) / float64(max) * float64(len(blocks)-1)))
	if i < 0 {
		i = 0
	}
	return blocks[i]
}

// Trend compares this week's activity to last week's: ↑ ↓ → or · when both
// are zero.
func Trend(userTS []int64, now time.Time) string {
	weekAgo := now.Add(-7 * 24 * time.Hour).UnixMilli()
	twoAgo := now.Add(-14 * 24 * time.Hour).UnixMilli()
	this, last := 0, 0
	for _, t := range userTS {
		switch {
		case t >= weekAgo:
			this++
		case t >= twoAgo:
			last++
		}
	}
	switch {
	case this == 0 && last == 0:
		return "·"
	case this > last:
		return "↑"
	case this < last:
		return "↓"
	default:
		return "→"
	}
}

// ---------------------------------------------------------------------------
// Formatting helpers shared with the UI
// ---------------------------------------------------------------------------

// Age formats a duration as a compact relative age: 3m, 2h, 5d, 3w, 2mo, 1y.
func Age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return itoa(int(d.Minutes())) + "m"
	case d < 48*time.Hour:
		return itoa(int(d.Hours())) + "h"
	case d < 14*24*time.Hour:
		return itoa(int(d.Hours()/24)) + "d"
	case d < 60*24*time.Hour:
		return itoa(int(d.Hours()/24/7)) + "w"
	case d < 365*24*time.Hour:
		return itoa(int(d.Hours()/24/30)) + "mo"
	default:
		return itoa(int(d.Hours()/24/365)) + "y"
	}
}

func days(d float64) string {
	switch {
	case d < 1:
		return "<1d"
	case d < 10:
		return strings.TrimSuffix(strings.TrimSuffix(ftoa1(d), "0"), ".") + "d"
	default:
		return itoa(int(d)) + "d"
	}
}

func ms(v int64) time.Time { return time.UnixMilli(v) }

func pad(s string, n int) string {
	if len(s) >= n {
		return s[:n]
	}
	return s + strings.Repeat(" ", n-len(s))
}

func itoa(i int) string { return strconvItoa(i) }
