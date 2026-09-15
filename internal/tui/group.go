package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sepehr500/pilore/internal/index"
	"github.com/sepehr500/pilore/internal/score"
)

// group is a project header row in grouped view: its sessions plus summed
// metrics and a summed sparkline.
type group struct {
	key      string // cwd
	label    string
	rows     []row
	oneShots int
	visits   int
	turns    int
	comp     int
	cost     float64
	span     float64 // days between first and last activity across sessions
	last     time.Time
	buckets  []int
	score    float64
	expanded bool
}

// listItem is one visible line in grouped view: a group header or a session.
type listItem struct {
	group *group
	row   *row // nil for headers
}

// buildGroups folds rows into per-project groups. One-shot counts come from
// the full metadata so collapsed headers can say "4 active · 38 one-shots".
func buildGroups(rows []row, metas []*index.Meta, stars map[string]bool, w score.Weights, axis score.Axis, expanded map[string]bool, now time.Time) []*group {
	byKey := map[string]*group{}
	for i := range rows {
		r := &rows[i]
		g := byKey[r.meta.CWD]
		if g == nil {
			g = &group{key: r.meta.CWD, label: r.meta.Project(), buckets: make([]int, axis.Months+axis.Weeks+axis.Days), expanded: expanded[r.meta.CWD]}
			byKey[g.key] = g
		}
		g.rows = append(g.rows, *r)
		g.visits += r.stats.Visits
		g.turns += r.meta.UserTurns
		g.comp += r.meta.Compactions
		g.cost += r.meta.Cost
		if r.stats.LastUser.After(g.last) {
			g.last = r.stats.LastUser
		}
		for i, c := range axis.Buckets(r.meta.UserTS, now) {
			g.buckets[i] += c
		}
	}
	for _, m := range metas {
		if g := byKey[m.CWD]; g != nil && w.Stats(m.UserTS, m.Compactions, stars[m.File], now).OneShot {
			g.oneShots++
		}
	}
	out := make([]*group, 0, len(byKey))
	for _, g := range byKey {
		var first, last int64
		for _, r := range g.rows {
			if len(r.meta.UserTS) == 0 {
				continue
			}
			if first == 0 || r.meta.UserTS[0] < first {
				first = r.meta.UserTS[0]
			}
			if l := r.meta.UserTS[len(r.meta.UserTS)-1]; l > last {
				last = l
			}
		}
		if first > 0 {
			g.span = float64(last-first) / 86_400_000
		}
		for _, r := range g.rows {
			g.score += r.score
		}
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].last.After(out[j].last)
	})
	return out
}

// flatten produces the visible list: headers, then rows for expanded groups.
func flatten(groups []*group) []listItem {
	var out []listItem
	for _, g := range groups {
		out = append(out, listItem{group: g})
		if g.expanded {
			for i := range g.rows {
				out = append(out, listItem{group: g, row: &g.rows[i]})
			}
		}
	}
	return out
}

// viewGroupHeader renders a project header row.
func (m *Model) viewGroupHeader(g *group, selected bool, ln lanes, w int, grow float64) string {
	th := m.theme
	base, accent, dim := th.Text, th.Accent, th.Dim
	if selected {
		base, accent, dim = th.Selected, th.SelectedAccent, th.Selected.Faint(true)
	}
	caret := "▸"
	if g.expanded {
		caret = "▾"
	}
	gap := base.Render(strings.Repeat(" ", laneGap))

	var b strings.Builder
	spark := growSpark(m.axis.Render(g.buckets), grow)
	if selected {
		b.WriteString(accent.Render(spark))
	} else {
		b.WriteString(dim.Render(spark))
	}
	b.WriteString(gap)

	// Name lane absorbs the project lane in grouped view.
	nameW := ln.name
	if ln.project > 0 {
		nameW += laneGap + ln.project
	}
	counts := fmt.Sprintf("%d active", len(g.rows))
	if g.oneShots > 0 {
		counts += fmt.Sprintf(" · %d one-shots", g.oneShots)
	}
	label := caret + " " + g.label
	labelW := min(width(label), nameW-1)
	rest := nameW - labelW - 1
	if selected {
		b.WriteString(accent.Render(fit(label, labelW)))
	} else {
		b.WriteString(base.Bold(true).Render(fit(label, labelW)))
	}
	b.WriteString(base.Render(" ") + dim.Render(fit(counts, max(0, rest))))
	b.WriteString(gap)

	num := base
	if selected {
		num = accent
	}
	comp := "·"
	if g.comp > 0 {
		comp = fmt.Sprint(g.comp)
	}
	b.WriteString(num.Render(rfit(fmt.Sprint(g.visits), laneVisits)) + base.Render(" "))
	b.WriteString(num.Render(rfit(fmt.Sprint(g.turns), laneTurns)) + base.Render(" "))
	b.WriteString(num.Render(rfit(spanLabel(g.span), laneSpan)) + base.Render(" "))
	b.WriteString(dim.Render(rfit(comp, laneComp)) + base.Render(" "))
	b.WriteString(num.Render(rfit(score.Age(m.now.Sub(g.last)), laneLast)))
	if ln.cost > 0 {
		b.WriteString(base.Render(" ") + num.Render(rfit(costLabel(g.cost), ln.cost)))
	}
	if ln.search {
		b.WriteString(gap + dim.Render(fit("", laneTerms+1+laneHits)))
	} else {
		b.WriteString(gap + dim.Render(fit(" ", laneTrend)))
	}
	if ln.file > 0 {
		b.WriteString(gap + dim.Render(fit("", ln.file)))
	}
	line := b.String()
	if selected {
		return line + th.Selected.Render(strings.Repeat(" ", max(0, w-width(line))))
	}
	return line
}
