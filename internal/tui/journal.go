package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sepehr500/pilore/internal/score"
)

// Journal view inverts the table: weeks are the primary axis and a session
// appears under every week it was active, with that week's numbers.

type weekEntry struct {
	row    *row
	turns  int         // user turns this week
	visits int         // visits that started this week
	first  time.Time   // first activity this week
	others []time.Time // other weeks this session touched (starts), newest first
}

type week struct {
	start    time.Time // Monday 00:00 local
	entries  []weekEntry
	sessions int
	turns    int
	projects int
}

type journalItem struct {
	week  *week
	entry *weekEntry // nil for the week header
}

const journalWeeks = 8

// weekStart returns the Monday 00:00 of t's week in local time.
func weekStart(t time.Time) time.Time {
	t = t.Local()
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	wd := int(d.Weekday()+6) % 7 // Monday = 0
	return d.AddDate(0, 0, -wd)
}

func buildJournal(rows []row, w score.Weights, now time.Time) []*week {
	thisWeek := weekStart(now)
	oldest := thisWeek.AddDate(0, 0, -7*(journalWeeks-1))
	byStart := map[int64]*week{}
	for i := range rows {
		r := &rows[i]
		perWeek := map[int64]*weekEntry{}
		var order []int64
		for _, t := range r.meta.UserTS {
			ts := time.UnixMilli(t)
			ws := weekStart(ts)
			if ws.Before(oldest) {
				continue
			}
			k := ws.UnixMilli()
			e := perWeek[k]
			if e == nil {
				e = &weekEntry{row: r, first: ts}
				perWeek[k] = e
				order = append(order, k)
			}
			e.turns++
			if ts.Before(e.first) {
				e.first = ts
			}
		}
		for _, v := range w.Visits(r.meta.UserTS) {
			if e := perWeek[weekStart(v.Start).UnixMilli()]; e != nil {
				e.visits++
			}
		}
		sort.Slice(order, func(a, b int) bool { return order[a] > order[b] })
		for _, k := range order {
			e := perWeek[k]
			for _, o := range order {
				if o != k {
					e.others = append(e.others, time.UnixMilli(o))
				}
			}
			wk := byStart[k]
			if wk == nil {
				wk = &week{start: time.UnixMilli(k)}
				byStart[k] = wk
			}
			wk.entries = append(wk.entries, *e)
		}
	}
	out := make([]*week, 0, len(byStart))
	for _, wk := range byStart {
		sort.SliceStable(wk.entries, func(i, j int) bool {
			if wk.entries[i].turns != wk.entries[j].turns {
				return wk.entries[i].turns > wk.entries[j].turns
			}
			return wk.entries[i].row.score > wk.entries[j].row.score
		})
		projects := map[string]bool{}
		for _, e := range wk.entries {
			wk.turns += e.turns
			projects[e.row.meta.CWD] = true
		}
		wk.sessions = len(wk.entries)
		wk.projects = len(projects)
		out = append(out, wk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].start.After(out[j].start) })
	return out
}

func flattenJournal(weeks []*week) []journalItem {
	var out []journalItem
	for _, wk := range weeks {
		out = append(out, journalItem{week: wk})
		for i := range wk.entries {
			out = append(out, journalItem{week: wk, entry: &wk.entries[i]})
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Rendering
// ---------------------------------------------------------------------------

const (
	laneWeekSpark = 7
	laneJTurns    = 5
	laneJVisits   = 8
)

func (m *Model) viewJournal(w, h int) []string {
	th := m.theme
	w-- // marker column
	var out []string
	nameW, alsoW := m.journalLanes(w)

	out = append(out, " "+th.Dim.Render(fit("MTWTFSS", laneWeekSpark))+strings.Repeat(" ", laneGap)+
		th.Dim.Render("day of week · Monday first · blank = still ahead · scaled per row"))
	var hb strings.Builder
	hb.WriteString(fit("week", laneWeekSpark) + strings.Repeat(" ", laneGap))
	hb.WriteString(fit("session", nameW) + strings.Repeat(" ", laneGap))
	hb.WriteString(fit("project", laneProject) + strings.Repeat(" ", laneGap))
	hb.WriteString(rfit("turns", laneJTurns) + " " + fit("visits", laneJVisits))
	if alsoW > 0 {
		hb.WriteString(strings.Repeat(" ", laneGap) + fit("also active", alsoW))
	}
	out = append(out, " "+th.Header.Render(hb.String()))

	ps := m.pageSize()
	end := min(len(m.jitems), m.offset+ps)
	now := time.Now()
	for i := m.offset; i < end; i++ {
		it := m.jitems[i]
		sel := i == m.cursor
		visible, grow := m.rowEnter(i-m.offset, end-m.offset, now)
		if !visible {
			out = append(out, "")
			continue
		}
		if it.entry == nil {
			out = append(out, m.mark(sel)+m.viewWeekHeader(it.week, sel, w))
			continue
		}
		out = append(out, m.mark(sel)+m.viewWeekEntry(it.week, it.entry, sel, nameW, alsoW, w, grow))
	}
	if len(m.jitems) == 0 {
		out = append(out, "", strings.Repeat(" ", laneWeekSpark+laneGap)+th.Dim.Render("no activity in the last 8 weeks"))
	}
	for len(out) < h-1 {
		out = append(out, "")
	}
	more := len(m.jitems) - end
	note := ""
	if more > 0 {
		note = fmt.Sprintf("▾ %d more", more)
	}
	pos := fmt.Sprintf("%d entries · %d weeks", len(m.jitems)-len(m.weeks), len(m.weeks))
	out = append(out, " "+padBetween(strings.Repeat(" ", laneWeekSpark+laneGap)+th.Dim.Render(note), th.Dim.Render(pos), w))
	return out
}

func (m *Model) journalLanes(w int) (nameW, alsoW int) {
	fixed := laneWeekSpark + laneGap + laneGap + laneProject + laneGap + laneJTurns + 1 + laneJVisits
	flex := w - fixed
	if flex < minName+laneGap+20 {
		return max(8, flex), 0
	}
	nameW = flex * 55 / 100
	return nameW, flex - nameW - laneGap
}

func (m *Model) viewWeekHeader(wk *week, selected bool, w int) string {
	th := m.theme
	base, accent := th.Text, th.Accent
	if selected {
		base, accent = th.Selected, th.SelectedAccent
	}
	label := "WEEK OF " + strings.ToUpper(wk.start.Format("Jan 2"))
	if weekStart(m.now).Equal(wk.start) {
		label = "THIS WEEK · " + label
	}
	counts := fmt.Sprintf(" · %d sessions · %d turns · %d projects", wk.sessions, wk.turns, wk.projects)
	endDay := wk.start.AddDate(0, 0, 6)
	if endDay.After(m.now) {
		endDay = m.now
	}
	right := fmt.Sprintf("%s → %s", wk.start.Format("Mon Jan 2"), endDay.Format("Mon Jan 2"))
	left := accent.Render("▍ ") + base.Bold(true).Render(label) + base.Faint(true).Render(counts)
	line := padBetween(left, base.Faint(true).Render(right), w)
	if selected {
		return line + th.Selected.Render(strings.Repeat(" ", max(0, w-width(line))))
	}
	return line
}

func (m *Model) viewWeekEntry(wk *week, e *weekEntry, selected bool, nameW, alsoW, w int, grow float64) string {
	th := m.theme
	base, accent, dim := th.Text, th.Accent, th.Dim
	if selected {
		base, accent, dim = th.Selected, th.SelectedAccent, th.Selected.Faint(true)
	}
	gap := base.Render(strings.Repeat(" ", laneGap))
	var b strings.Builder
	spark := growSpark(score.WeekSpark(e.row.meta.UserTS, wk.start, m.now), grow)
	if selected {
		b.WriteString(accent.Render(spark))
	} else {
		b.WriteString(dim.Render(spark))
	}
	b.WriteString(gap)
	title, unnamed := displayTitle(e.row.meta)
	if e.row.starred {
		title = "★ " + title
	}
	ns := base
	if selected {
		ns = accent
	} else if unnamed {
		ns = th.Muted
	}
	b.WriteString(ns.Render(fit(title, nameW)) + gap)
	b.WriteString(dim.Render(fit(e.row.meta.Project(), laneProject)) + gap)
	num := base
	if selected {
		num = accent
	}
	b.WriteString(num.Render(rfit(fmt.Sprintf("%dt", e.turns), laneJTurns)) + base.Render(" "))
	b.WriteString(dim.Render(fit(fmt.Sprintf("%d of %d", e.visits, e.row.stats.Visits), laneJVisits)))
	if alsoW > 0 {
		b.WriteString(gap)
		if len(e.others) == 0 {
			b.WriteString(dim.Render(fit("—", alsoW)))
		} else {
			var parts []string
			for i, o := range e.others {
				if i >= 3 {
					parts = append(parts, fmt.Sprintf("+%d", len(e.others)-3))
					break
				}
				parts = append(parts, o.Format("Jan 2"))
			}
			b.WriteString(dim.Render(fit("↩ "+strings.Join(parts, " · "), alsoW)))
		}
	}
	line := b.String()
	if selected {
		return line + th.Selected.Render(strings.Repeat(" ", max(0, w-width(line))))
	}
	return line
}
