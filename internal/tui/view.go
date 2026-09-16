package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/sepehr500/pilore/internal/score"
)

// Column lane widths (cells). Name and file lanes flex.
const (
	laneSpark   = 18
	laneProject = 14
	laneVisits  = 3
	laneTurns   = 5
	laneSpan    = 6
	laneComp    = 3
	laneLast    = 4
	laneCost    = 7
	laneTrend   = 1
	laneTerms   = 5
	laneHits    = 12
	laneGap     = 2
	minName     = 18
	minFile     = 14
)

func (m *Model) View() string {
	if m.width == 0 {
		return ""
	}
	th := m.theme
	var b strings.Builder

	// Row 1: header
	left := th.Text.Bold(true).Render("pilore") + "  " + th.Muted.Render(m.modeLabel())
	right := m.headerRight()
	b.WriteString(padBetween(left, th.Muted.Render(right), m.width) + "\n")

	// Row 2: controls + search
	b.WriteString(m.viewControls() + "\n")
	b.WriteString("\n")

	// Body: table (+ detail)
	tableW := m.width
	detail := m.detailVisible()
	dw := m.detailWidth()
	if detail {
		tableW = m.width - dw - 3
	}
	bodyH := m.pageSize() + 3 // axis + colhead + rows + footer note
	if m.help {
		for _, l := range m.viewHelpScreen(m.width, bodyH) {
			b.WriteString(l + "\n")
		}
		b.WriteString("\n" + fit(m.viewHelp(), m.width))
		return b.String()
	}
	var table []string
	if m.journal {
		table = m.viewJournal(tableW, bodyH)
	} else {
		table = m.viewTable(tableW, bodyH)
	}
	if detail {
		var right []string
		if g := m.selectedGroup(); g != nil {
			right = m.viewProjectDetail(g, dw, bodyH)
		} else {
			right = m.viewDetail(dw, bodyH)
		}
		sep := th.Rule.Render("│")
		for i := 0; i < bodyH; i++ {
			l, r := "", ""
			if i < len(table) {
				l = table[i]
			}
			if i < len(right) {
				r = right[i]
			}
			b.WriteString(padRight(l, tableW) + " " + sep + " " + fit(r, dw) + "\n")
		}
	} else {
		for i := 0; i < bodyH; i++ {
			if i < len(table) {
				b.WriteString(table[i])
			}
			b.WriteString("\n")
		}
	}

	// Help line
	b.WriteString(fit(m.viewHelp(), m.width))
	return b.String()
}

func (m *Model) modeLabel() string {
	switch {
	case m.journal:
		return "activity · journal"
	case m.hits != nil && m.grouped:
		return "activity › drill-down · by project"
	case m.hits != nil:
		return "activity › drill-down"
	case m.grouped:
		return "activity · by project"
	}
	return "activity"
}

func (m *Model) headerRight() string {
	if m.err != nil {
		return m.theme.Warn.Render("error: " + m.err.Error())
	}
	if m.indexing && m.progress.Total > 0 {
		return fmt.Sprintf("%s indexing %d/%d", m.theme.Accent.Render(spinner(time.Now())), m.progress.Done, m.progress.Total)
	}
	if m.hits != nil {
		s := fmt.Sprintf("%d of %d active match", len(m.rows), len(m.metas)-m.browseHidden())
		if m.hidden > 0 {
			s += fmt.Sprintf(" · %d one-shot matches hidden (^N)", m.hidden)
		}
		return s
	}
	s := fmt.Sprintf("%d active", len(m.rows))
	if m.hidden > 0 {
		s += fmt.Sprintf(" · %d one-shots hidden (^N)", m.hidden)
	}
	if m.status != "" {
		s += " · " + m.status
	}
	return s
}

// browseHidden is the one-shot count in browse mode regardless of current mode.
func (m *Model) browseHidden() int {
	if m.showOneShots {
		return 0
	}
	return countOneShots(m.metas, nil, m.stars, m.weights, m.now)
}

func (m *Model) viewControls() string {
	th := m.theme
	var keys []string
	for k := sortKey(0); k < sortKeyCount; k++ {
		if k == sortRelevance && m.hits == nil {
			continue
		}
		name := k.label(m.hits != nil)
		if k == m.sort {
			keys = append(keys, th.Accent.Render("sort: "+name+" ▾"))
		} else {
			keys = append(keys, th.Dim.Render(name))
		}
	}
	var group string
	switch {
	case m.grouped:
		group = th.Accent.Render("group: project ▾") + th.Dim.Render("  (g)")
	case m.journal:
		group = th.Accent.Render("view: journal ▾") + th.Dim.Render("  (J)")
	default:
		group = th.Dim.Render("group: off (g) · journal (J)")
	}
	boxW := min(48, max(20, m.width/3))
	avail := max(10, m.width-boxW-2)
	// Degrade gracefully: full sort list, then just the active key, then no
	// group hint. Never truncate mid-word.
	full := strings.Join(keys, th.Dim.Render(" · ")) + th.Dim.Render("  (s)")
	active := th.Accent.Render("sort: "+m.sort.label(m.hits != nil)+" ▾") + th.Dim.Render("  (s)")
	var left string
	for _, cand := range []string{full + "   " + group, active + "   " + group, active} {
		if width(cand) <= avail {
			left = cand
			break
		}
	}
	if left == "" {
		left = fit(active, avail)
	}

	// Search box
	var box string
	if m.searching {
		m.input.Width = boxW - 4
		box = th.Accent.Render("› ") + m.input.View()
	} else if v := m.input.Value(); v != "" {
		box = th.Accent.Render("/ ") + th.Text.Render(v) + th.Dim.Render("  esc clears")
	} else {
		box = th.Dim.Render("/ search to drill down ›")
	}
	return padBetween(left, fit(box, boxW), m.width)
}

// ---------------------------------------------------------------------------
// Table
// ---------------------------------------------------------------------------

type lanes struct {
	name, file, project, cost int
	search                    bool
}

// lanes allocates column widths for a table of width w. Fixed lanes first;
// flex goes to name and file. When space is short, drop file, then project,
// then let name shrink.
func (m *Model) lanes(w int) lanes {
	l := lanes{search: m.hits != nil, project: laneProject, cost: laneCost}
	if m.grouped {
		l.project = 0 // the group header is the project
	}
	metrics := laneVisits + 1 + laneTurns + 1 + laneSpan + 1 + laneComp + 1 + laneLast
	fixed := laneSpark + laneGap + laneGap + metrics + laneGap
	if l.search {
		fixed += laneTerms + 1 + laneHits
	} else {
		fixed += laneTrend
	}
	flex := w - fixed - l.project - 1 - l.cost // name + optional (gap+file)
	if l.project > 0 {
		flex -= laneGap
	}
	if flex >= minName+laneGap+minFile {
		l.name = flex * 60 / 100
		l.file = flex - l.name - laneGap
		return l
	}
	// Drop the file lane first (the detail pane lists files anyway).
	l.file = 0
	if flex >= minName {
		l.name = flex
		return l
	}
	// Then cost.
	flex += 1 + l.cost
	l.cost = 0
	if flex >= minName {
		l.name = flex
		return l
	}
	// Drop the project column.
	if l.project > 0 {
		flex += laneProject + laneGap
		l.project = 0
	}
	l.name = max(8, flex)
	return l
}

// mark prefixes a row with the selection bar (or a blank marker cell).
func (m *Model) mark(selected bool) string {
	if selected {
		return m.theme.Bar.Render(m.markerGlyph(time.Now()))
	}
	return " "
}

func (m *Model) viewTable(w, h int) []string {
	th := m.theme
	w-- // marker column
	ln := m.lanes(w)
	var out []string

	// Axis label row
	axis := th.Dim.Render(fit(m.axis.Label(), laneSpark))
	note := "right edge is today"
	if !ln.search {
		note += " · Δ = this week vs last"
	} else {
		note += " · hits: Y you  P pi  T tool"
	}
	out = append(out, " "+axis+strings.Repeat(" ", laneGap)+th.Dim.Render(note))

	// Column headers
	var hb strings.Builder
	hb.WriteString(fit("history", laneSpark) + strings.Repeat(" ", laneGap))
	hb.WriteString(fit("session", ln.name) + strings.Repeat(" ", laneGap))
	if ln.project > 0 {
		hb.WriteString(fit("project", ln.project) + strings.Repeat(" ", laneGap))
	}
	hb.WriteString(rfit("↺", laneVisits) + " " + rfit("t", laneTurns) + " " + rfit("span", laneSpan) + " " + rfit("⧉", laneComp) + " " + rfit("last", laneLast))
	if ln.cost > 0 {
		hb.WriteString(" " + rfit("cost", ln.cost))
	}
	if ln.search {
		hb.WriteString(strings.Repeat(" ", laneGap) + rfit("terms", laneTerms) + " " + fit("hits Y/P/T", laneHits))
	} else {
		hb.WriteString(strings.Repeat(" ", laneGap) + fit("Δ", laneTrend))
	}
	if ln.file > 0 {
		hb.WriteString(strings.Repeat(" ", laneGap) + fit("most-touched file", ln.file))
	}
	out = append(out, " "+th.Header.Render(hb.String()))

	// Rows
	ps := m.pageSize()
	total := m.listLen()
	end := min(total, m.offset+ps)
	now := time.Now()
	var topFiles map[int64]string
	if ln.file > 0 && end > m.offset {
		seqs := make([]int64, 0, end-m.offset)
		for i := m.offset; i < end; i++ {
			if r := m.rowAt(i); r != nil {
				seqs = append(seqs, r.meta.Seq)
			}
		}
		topFiles, _ = m.ix.TopFiles(seqs)
	}
	for i := m.offset; i < end; i++ {
		sel := i == m.cursor
		visible, grow := m.rowEnter(i-m.offset, end-m.offset, now)
		if !visible {
			out = append(out, "")
			continue
		}
		if m.grouped && m.items[i].row == nil {
			out = append(out, m.mark(sel)+m.viewGroupHeader(m.items[i].group, sel, ln, w, grow))
			continue
		}
		r := m.rowAt(i)
		out = append(out, m.mark(sel)+m.viewRow(r, sel, ln, topFiles[r.meta.Seq], w, grow))
	}
	if total == 0 {
		msg := "no sessions"
		switch {
		case m.indexing && len(m.metas) == 0:
			msg = "building index — sessions appear as they are indexed"
		case m.hits != nil:
			msg = "no matches"
			if m.hidden > 0 {
				msg += fmt.Sprintf(" among active sessions · %d one-shots match (^N)", m.hidden)
			}
		}
		out = append(out, "", strings.Repeat(" ", laneSpark+laneGap+1)+th.Dim.Render(msg))
	}
	for len(out) < h-1 {
		out = append(out, "")
	}

	// Footer note
	more := total - end
	note = ""
	if more > 0 {
		note = fmt.Sprintf("▾ %d more", more)
	}
	pos := fmt.Sprintf("%d–%d of %d", min(m.offset+1, total), end, total)
	if m.grouped {
		pos = fmt.Sprintf("%d projects · %d sessions", len(m.groups), len(m.rows))
	}
	out = append(out, padBetween(strings.Repeat(" ", laneSpark+laneGap)+th.Dim.Render(note), th.Dim.Render(pos), w))
	return out
}

func (m *Model) viewRow(r *row, selected bool, ln lanes, topFile string, w int, grow float64) string {
	th := m.theme
	base, accent, dim, user := th.Text, th.Accent, th.Dim, th.User
	if selected {
		base, accent, dim, user = th.Selected, th.SelectedAccent, th.Selected.Faint(true), th.Selected.Foreground(lipgloss.Color("6"))
	}
	gap := func() string { return base.Render(strings.Repeat(" ", laneGap)) }

	var b strings.Builder
	// Sparkline
	spark := growSpark(m.axis.Spark(r.meta.UserTS, m.now), grow)
	if selected {
		b.WriteString(accent.Render(spark))
	} else {
		b.WriteString(dim.Render(spark))
	}
	b.WriteString(gap())

	// Name
	title, unnamed := displayTitle(r.meta)
	starPrefix := ""
	if r.starred {
		glyph, flashing := m.starGlyph(r.meta.File, time.Now())
		if flashing {
			starPrefix = th.Accent.Bold(true).Render(glyph) + base.Render(" ")
		} else {
			title = glyph + " " + title
		}
	}
	if m.grouped {
		title = "  " + title
	}
	nameStyle := base
	if selected {
		nameStyle = accent
	} else if unnamed {
		nameStyle = th.Muted
	}
	nameW := ln.name
	if starPrefix != "" {
		b.WriteString(starPrefix)
		nameW -= 2
	}
	if ln.search && m.query != "" && !selected {
		b.WriteString(padRight(m.highlightTerms(fit(title, nameW), nameStyle, th.Match), nameW))
	} else {
		b.WriteString(nameStyle.Render(fit(title, nameW)))
	}
	b.WriteString(gap())

	// Project
	if ln.project > 0 {
		b.WriteString(dim.Render(fit(r.meta.Project(), ln.project)) + gap())
	}

	// Metrics
	num := base
	if selected {
		num = accent
	}
	comp := "·"
	if r.meta.Compactions > 0 {
		comp = fmt.Sprint(r.meta.Compactions)
	}
	b.WriteString(num.Render(rfit(fmt.Sprint(r.stats.Visits), laneVisits)) + base.Render(" "))
	b.WriteString(num.Render(rfit(fmt.Sprint(r.meta.UserTurns), laneTurns)) + base.Render(" "))
	b.WriteString(num.Render(rfit(spanLabel(r.stats.SpanDays), laneSpan)) + base.Render(" "))
	if r.meta.Compactions > 0 {
		b.WriteString(num.Render(rfit(comp, laneComp)))
	} else {
		b.WriteString(dim.Render(rfit(comp, laneComp)))
	}
	b.WriteString(base.Render(" ") + num.Render(rfit(score.Age(m.now.Sub(r.stats.LastUser)), laneLast)))
	if ln.cost > 0 {
		b.WriteString(base.Render(" ") + dim.Render(rfit(costLabel(r.meta.Cost), ln.cost)))
	}

	if ln.search && r.hit != nil {
		terms := fmt.Sprintf("%d/%d", r.hit.TermsHit, r.hit.TermCount)
		hits := fmt.Sprintf("Y%d/P%d/T%d", r.hit.ByRole["user"], r.hit.ByRole["assistant"], r.hit.ByRole["toolResult"])
		ts := dim
		if r.hit.TermsHit == r.hit.TermCount {
			ts = num
		}
		b.WriteString(gap() + ts.Render(rfit(terms, laneTerms)) + base.Render(" "))
		if r.hit.ByRole["user"] > 0 {
			b.WriteString(user.Render(fit(hits, laneHits)))
		} else {
			b.WriteString(dim.Render(fit(hits, laneHits)))
		}
	} else {
		trend := score.Trend(r.meta.UserTS, m.now)
		ts := dim
		if trend == "↑" {
			ts = base
		}
		b.WriteString(gap() + ts.Render(fit(trend, laneTrend)))
	}

	// File
	if ln.file > 0 {
		b.WriteString(gap())
		f := topFile
		if ln.search {
			f = baseName(f)
		}
		if f == "" {
			b.WriteString(dim.Render(fit("", ln.file)))
		} else {
			b.WriteString(dim.Render(fitLeft(f, ln.file)))
		}
	}
	line := b.String()
	if selected {
		line = padRight(line, w)
		return th.Selected.Render("") + line // background already applied per segment
	}
	return line
}

// rowAt returns the session row at list position i (nil for group headers).
func (m *Model) rowAt(i int) *row {
	if m.journal {
		if i < 0 || i >= len(m.jitems) || m.jitems[i].entry == nil {
			return nil
		}
		return m.jitems[i].entry.row
	}
	if m.grouped {
		if i < 0 || i >= len(m.items) {
			return nil
		}
		return m.items[i].row
	}
	if i < 0 || i >= len(m.rows) {
		return nil
	}
	return &m.rows[i]
}

// costLabel formats dollars compactly: $0.84, $12.4, $123, $1.2k.
func costLabel(c float64) string {
	switch {
	case c <= 0:
		return "·"
	case c < 10:
		return fmt.Sprintf("$%.2f", c)
	case c < 100:
		return fmt.Sprintf("$%.1f", c)
	case c < 1000:
		return fmt.Sprintf("$%.0f", c)
	default:
		return fmt.Sprintf("$%.1fk", c/1000)
	}
}

func spanLabel(d float64) string {
	switch {
	case d < 1.0/24:
		return "<1h"
	case d < 1:
		return fmt.Sprintf("%.0fh", d*24)
	case d < 10:
		return fmt.Sprintf("%.1fd", d)
	default:
		return fmt.Sprintf("%.0fd", d)
	}
}

// ---------------------------------------------------------------------------
// Help
// ---------------------------------------------------------------------------

func (m *Model) viewHelp() string {
	th := m.theme
	var keys []string
	k := func(key, what string) { keys = append(keys, th.Text.Render(key)+" "+th.Dim.Render(what)) }
	k("↵", "open")
	k("↑↓", "move")
	if m.searching {
		if m.hits != nil {
			k("⇥", "next hit")
		}
		k("^S", "sort")
		switch {
		case m.grouped:
			k("^G", "ungroup")
			k("→←", "fold")
		case m.journal:
			k("^T", "list")
		default:
			k("^G", "group")
			k("^T", "journal")
		}
		k("^P", "preview")
		k("^N", "one-shots")
		k("^K", "star")
		if m.query != "" || m.input.Value() != "" {
			k("esc", "clear")
		} else {
			k("esc", "commands")
		}
		k("F1", "help")
		return "  " + strings.Join(keys, "  ")
	}
	if m.hits != nil {
		k("⇥", "next hit")
	}
	k("/", "search")
	k("s", "sort")
	switch {
	case m.grouped:
		k("g", "ungroup")
		k("←→", "fold")
	case m.journal:
		k("J", "list")
		k("[ ]", "week")
	default:
		k("g", "group")
		k("J", "journal")
	}
	k("space", "preview")
	k("^N", "one-shots")
	k("*", "star")
	k("?", "help")
	k("q", "quit")
	return "  " + strings.Join(keys, "  ")
}

func padBetween(left, right string, w int) string {
	gap := w - width(left) - width(right)
	if gap < 1 {
		return fit(left, max(0, w-width(right)-1)) + " " + right
	}
	return left + strings.Repeat(" ", gap) + right
}
