package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/sepehr500/pilore/internal/index"
	"github.com/sepehr500/pilore/internal/score"
	"github.com/sepehr500/pilore/internal/session"
)

// detailData is everything the detail pane needs for one session, fetched
// off the UI goroutine.
type detailData struct {
	visits   []score.Visit
	files    []session.FileRef
	commands []session.Command
	// browse mode: one exchange per recent visit, newest first
	exchanges []exchange
	// search mode: matched turns in conversation order, centred on hitCursor
	matched    []index.Turn
	matchTotal int
	matchFirst int // index (0-based) of the first shown matched turn
}

type exchange struct {
	at       time.Time
	user, pi string
}

const detailExchanges = 3

func fetchDetail(ix *index.Index, w score.Weights, r *row, query string, hitCursor, want int) *detailData {
	if want < 3 {
		want = 3
	}
	d := &detailData{}

	d.visits = w.Visits(r.meta.UserTS)
	d.files, _ = ix.Files(r.meta.Seq)
	d.commands, _ = ix.Commands(r.meta.Seq)

	if r.hit != nil {
		matchLines := r.hit.Lines
		if len(matchLines) == 0 && query != "" {
			matchLines = ix.SessionMatchLines(r.meta.Seq, query)
		}
		if len(matchLines) > 0 {
			d.matchTotal = len(matchLines)
			// Prefer chat turns over tool output when choosing which hits to show.
			lines := preferChat(ix, r.meta.Seq, matchLines)
			start := hitCursor
			if start > len(lines)-want {
				start = max(0, len(lines)-want)
			}
			end := min(len(lines), start+want)
			d.matchFirst = start
			d.matched, _ = ix.TurnsAt(r.meta.Seq, lines[start:end])
			return d
		}
	}

	// Browse: last user→assistant exchange of each of the most recent visits.
	turns, err := ix.Turns(r.meta.Seq, session.RoleUser, session.RoleAssistant)
	if err != nil || len(turns) == 0 {
		return d
	}
	for vi := len(d.visits) - 1; vi >= 0 && len(d.exchanges) < detailExchanges; vi-- {
		v := d.visits[vi]
		// The most informative user turn of the visit: the longest one.
		// Ties go to the later turn.
		ui := -1
		for i, t := range turns {
			if t.Role != session.RoleUser || t.TS.Before(v.Start) || t.TS.After(v.End.Add(time.Second)) {
				continue
			}
			if ui < 0 || len(t.Text) >= len(turns[ui].Text) {
				ui = i
			}
		}
		if ui < 0 {
			continue
		}
		ex := exchange{at: turns[ui].TS, user: turns[ui].Text}
		// Pi's reply: the first assistant turn with prose before the next
		// user turn (tool-only turns are skipped).
		for i := ui + 1; i < len(turns) && turns[i].Role != session.RoleUser; i++ {
			if p := stripToolCalls(turns[i].Text); p != "" {
				ex.pi = p
				break
			}
		}
		d.exchanges = append(d.exchanges, ex)
	}
	return d
}

// preferChat reorders matched lines so user/assistant/name hits come before
// tool output, preserving conversation order within each group. Falls back
// to the raw order if the roles can't be fetched.
func preferChat(ix *index.Index, seq int64, lines []int) []int {
	if len(lines) > 400 {
		lines = lines[:400]
	}
	turns, err := ix.TurnsAt(seq, lines)
	if err != nil || len(turns) == 0 {
		return lines
	}
	var chat, rest []int
	for _, t := range turns {
		switch t.Role {
		case session.RoleUser, session.RoleAssistant, session.RoleName, session.RoleCompaction:
			chat = append(chat, t.Line)
		default:
			rest = append(rest, t.Line)
		}
	}
	return append(chat, rest...)
}

// stripToolCalls removes the "toolCall …" lines the indexer appends to
// assistant turns so the excerpt reads as prose.
func stripToolCalls(s string) string {
	if i := strings.Index(s, "toolCall "); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// ---------------------------------------------------------------------------
// Rendering
// ---------------------------------------------------------------------------

func (m *Model) viewDetail(w, h int) []string {
	th := m.theme
	r := m.selected()
	if r == nil || w < 20 {
		return nil
	}
	var out []string
	add := func(lines ...string) { out = append(out, lines...) }
	label := func(l, right string) {
		l = th.Header.Render(strings.ToUpper(l))
		if right != "" {
			avail := w - width(l) - 2
			if avail >= 8 {
				right = th.Dim.Render(fit(right, min(avail, width(right))))
				l += strings.Repeat(" ", w-width(l)-width(right)) + right
			}
		}
		add(l)
	}

	// Heading
	title, unnamed := displayTitle(r.meta)
	head := fmt.Sprintf("SELECTED · IMPORTANCE %.1f", r.stats.Importance)
	if r.hit != nil {
		head += fmt.Sprintf(" × RELEVANCE %.2f", r.relevance)
	}
	add(th.Accent.Render(fit(head, w)))
	tstyle := th.Text.Bold(true)
	if unnamed {
		tstyle = th.Muted
	}
	add(clampLines(styleLines(wrap(title, w), tstyle), 2)...)
	sub := fmt.Sprintf("%s · last active %s ago", r.meta.Project(), score.Age(m.now.Sub(r.stats.LastUser)))
	if len(m.cfg.Sources) > 1 {
		if label := m.cfg.SourceLabel(r.meta.File); label != "" {
			sub = label + " · " + sub
		}
	}
	if r.hit != nil {
		sub += fmt.Sprintf(" · %d matched turns", r.hit.Matches)
	}
	add(th.Dim.Render(fit(sub, w)))
	add("")

	// Why this ranks
	label("why this ranks", "")
	for _, f := range m.weights.Breakdown(r.stats, r.meta.UserTurns, r.meta.Compactions, m.now) {
		add(fmt.Sprintf("%s %s %s", fit(f.Name, 12), th.Text.Render(rfit(f.Value, 5)), th.Dim.Render("· "+f.Label)))
	}
	if r.hit != nil {
		if r.hit.TermCount > 0 {
			add(th.Dim.Render(fit(fmt.Sprintf("%.1f importance × %.2f relevance (%d/%d terms)", r.stats.Importance, r.relevance, r.hit.TermsHit, r.hit.TermCount), w)))
		} else {
			add(th.Dim.Render(fit(fmt.Sprintf("%.1f importance · filter match", r.stats.Importance), w)))
		}
	}
	add("")

	d := m.detail
	if d == nil {
		add(th.Dim.Render("loading…"))
		return out
	}

	// Visit timeline
	if n := len(d.visits); n > 0 {
		show := min(n, 3)
		right := ""
		if n > show {
			right = fmt.Sprintf("+ %d earlier", n-show)
		}
		label("visit timeline", right)
		for i := n - 1; i >= n-show; i-- {
			v := d.visits[i]
			add(fmt.Sprintf("%s  %s–%s  %s", fit(dayLabel(v.Start, m.now), 6),
				v.Start.Local().Format("15:04"), v.End.Local().Format("15:04"),
				th.Dim.Render(fmt.Sprintf("· %d turns", v.Turns))))
		}
		add("")
	}

	// Conversation — the block that gets the most room.
	used := len(out)
	reserve := 0
	if len(d.files) > 0 {
		reserve += min(len(d.files), 4) + 2
	}
	convoH := h - used - reserve
	if convoH < 4 {
		convoH = 4
	}
	convo := m.viewConversation(d, r, w, convoH)
	add(convo...)
	add("")

	// Files touched (+ commands in the label row)
	if len(d.files) > 0 {
		right := ""
		if len(d.commands) > 0 {
			var parts []string
			for i, c := range d.commands {
				if i >= 2 {
					break
				}
				parts = append(parts, fmt.Sprintf("%s ×%d", c.Cmd, c.N))
			}
			right = strings.Join(parts, " · ")
		}
		label("files touched", right)
		for i, f := range d.files {
			if i >= 4 {
				add(th.Dim.Render(fmt.Sprintf("+ %d more", len(d.files)-4)))
				break
			}
			add(m.highlightTerms(fitLeft(f.Path, w), th.Text, th.Match))
		}
	}
	return out
}

func (m *Model) viewConversation(d *detailData, r *row, w, h int) []string {
	th := m.theme
	var out []string
	if r.hit != nil && len(d.matched) > 0 {
		hdr := th.Header.Render("CONVERSATION · matched turns")
		pos := th.Dim.Render(fmt.Sprintf("%d–%d of %d · ⇥ step", d.matchFirst+1, d.matchFirst+len(d.matched), d.matchTotal))
		out = append(out, hdr+strings.Repeat(" ", max(1, w-width(hdr)-width(pos)))+pos)
		budget := h - 1
		per := max(2, budget/len(d.matched)-1)
		for _, t := range d.matched {
			if len(out) >= h {
				break
			}
			when := ""
			if !t.TS.IsZero() {
				when = " · " + t.TS.Local().Format("Jan 02 15:04")
			}
			out = append(out, th.Dim.Render(fmt.Sprintf("t%d%s", t.Line, when)))
			role, style := roleLabel(t.Role, th)
			text, base := t.Text, th.Text
			if t.Role == session.RoleAssistant {
				if prose := stripToolCalls(text); prose != "" {
					text = prose
				} else {
					// Matched inside a tool call's arguments: show the call.
					text = strings.TrimPrefix(text, "toolCall ")
					base = th.Dim
				}
			}
			lines := clampLines(wrap(text, w-5), per-1)
			for i, l := range lines {
				prefix := "     "
				if i == 0 {
					prefix = style.Render(fit(role, 4)) + " "
				}
				out = append(out, prefix+m.highlightTerms(l, base, th.Match))
			}
		}
		return out
	}

	// Browse: last exchange per visit.
	hdr := th.Header.Render("CONVERSATION · last exchange per visit")
	pos := th.Dim.Render("newest first")
	out = append(out, hdr+strings.Repeat(" ", max(1, w-width(hdr)-width(pos)))+pos)
	if len(d.exchanges) == 0 {
		out = append(out, th.Dim.Render("(no conversation text)"))
		return out
	}
	per := max(3, (h-1)/len(d.exchanges))
	for _, ex := range d.exchanges {
		if len(out) >= h {
			break
		}
		out = append(out, th.Dim.Render(dayLabel(ex.at, m.now)+" · "+ex.at.Local().Format("15:04")))
		ulines := clampLines(wrap(ex.user, w-5), max(1, (per-1)/2))
		for i, l := range ulines {
			prefix := "     "
			if i == 0 {
				prefix = th.User.Render("You ") + " "
			}
			out = append(out, prefix+l)
		}
		if ex.pi != "" {
			plines := clampLines(wrap(ex.pi, w-5), max(1, per-1-len(ulines)))
			for i, l := range plines {
				prefix := "     "
				if i == 0 {
					prefix = th.Text.Render("Pi  ") + " "
				}
				out = append(out, prefix+th.Muted.Render(l))
			}
		}
	}
	return out
}

func roleLabel(role string, th Theme) (string, interface{ Render(...string) string }) {
	switch role {
	case session.RoleUser:
		return "You", th.User
	case session.RoleAssistant:
		return "Pi", th.Text
	case session.RoleToolResult:
		return "Tool", th.Dim
	case session.RoleName:
		return "Name", th.Dim
	case session.RoleCompaction:
		return "Sum", th.Dim
	default:
		return role, th.Dim
	}
}

// dayLabel renders "Today", "Yest", or "Sep 05".
func dayLabel(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	d0 := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(d0):
		return "Today"
	case !t.Before(d0.AddDate(0, 0, -1)):
		return "Yest"
	default:
		return t.Format("Jan 02")
	}
}

func styleLines(lines []string, st interface{ Render(...string) string }) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = st.Render(l)
	}
	return out
}

// highlightTerms styles occurrences of the current query terms in s.
// Plain-text only: called before any other styling is applied to s.
func (m *Model) highlightTerms(s string, base, hl interface{ Render(...string) string }) string {
	terms := index.ParseQuery(m.query).HighlightTerms()
	if len(terms) == 0 {
		return base.Render(s)
	}
	lower := strings.ToLower(s)
	var spans []span
	for _, t := range terms {
		t = strings.ToLower(t)
		for from := 0; ; {
			i := strings.Index(lower[from:], t)
			if i < 0 {
				break
			}
			spans = append(spans, span{from + i, from + i + len(t)})
			from += i + len(t)
		}
	}
	if len(spans) == 0 {
		return base.Render(s)
	}
	// Merge overlaps.
	sortSpans(spans)
	var b strings.Builder
	pos := 0
	for _, sp := range spans {
		if sp.a < pos {
			if sp.b > pos {
				sp.a = pos
			} else {
				continue
			}
		}
		b.WriteString(base.Render(s[pos:sp.a]))
		b.WriteString(hl.Render(s[sp.a:sp.b]))
		pos = sp.b
	}
	b.WriteString(base.Render(s[pos:]))
	return b.String()
}

type span struct{ a, b int }

func sortSpans(s []span) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j].a < s[j-1].a; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
