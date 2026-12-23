package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// viewHelpScreen renders the legend + key reference that replaces the body
// while m.help is set. Two columns when there is room, one otherwise.
func (m *Model) viewHelpScreen(w, h int) []string {
	th := m.theme
	head := func(s string) string { return th.Accent.Bold(true).Render(s) }
	row := func(key, what string) string {
		return th.Text.Render(fit(key, 14)) + th.Dim.Render(what)
	}

	legend := []string{
		head("WHAT THE COLUMNS MEAN"),
		row("history", "when you worked on it, log-time: 4mo │ 5wk │ 7d, right edge = today"),
		row("", "▁▂▃▅█ activity in that slot, scaled per row · MTWTFSS in journal = days"),
		row("↺", "visits — sittings separated by a 2h+ gap in your messages"),
		row("t", "your turns — messages you typed (not tool output)"),
		row("span", "first → last visit"),
		row("⧉", "compactions — how many times the context filled up"),
		row("last", "time since your last message"),
		row("Δ", "trend, this week vs last:  ↑ more  ↓ less  → same  · idle"),
		row("cost", "USD reported by the provider; · when unknown"),
		row("most-touched", "the file read/edited most in this session"),
		row("★", "starred by you (^K / *) — always shown, floats up"),
		row("▾ ▸", "project group, open / folded"),
		"",
		head("IN SEARCH MODE"),
		row("terms", "how many of your words the session contains (2/3); matches span all turns, title, project & files"),
		row("hits Y/P/T", "matching turns, split by who said it: You / Pi / Tool output"),
		row("relevance", "title, project, and user turns rank highest; tool-only hits rank lowest"),
		row("filters", `p:proj  f:file  in:title|user|chat|pi|tool  after:7d  before:2026-11  "exact"  -exclude`),
		"",
		head("WHAT'S HIDDEN"),
		row("one-shots", "1 visit, ≤3 turns, and ≤12 messages — hidden in browse mode (^N shows); search shows everything"),
		row("importance", "default sort: visits + turns + compactions + span, decayed by recency"),
	}

	keys := []string{
		head("KEYS"),
		row("type", "search — results filter as you type; ↑↓ ↵ still work"),
		row("esc", "clear query · again: command mode (letters below)"),
		row("/ or i", "back to the search box"),
		row("↵", "open in pi (resumes the session in its own directory)"),
		row("⇥ ⇧↑↓", "step through matching turns in the preview"),
		row("space ^P", "show / hide the preview pane"),
		row("s ^S", "cycle sort: importance · recent · visits · turns · span · trend · cost"),
		row("g ^G", "group by project · → ← or h l fold"),
		row("J ^T", "journal: weeks first · [ ] jump between weeks"),
		row("^N", "show one-shots"),
		row("* ^K", "star"),
		row("^R", "re-index changed sessions"),
		row("j k pgup pgdn", "move"),
		row("?  F1", "this screen"),
		row("q ^C", "quit"),
		"",
		head("ELSEWHERE"),
		row("sources", "pi and oh-my-pi sessions are indexed together when both exist; ↵ resumes with the right binary"),
		row("pilore backup", "snapshot to a dir or s3:// — status · list · verify · restore · keygen"),
		row("pilore search", "ranked search from the shell (-n, -p, --since, --user, --sort, --json, --no-refresh)"),
		row("config", "~/.config/pilore/config.toml — weights, one-shot threshold, backup, animations = false"),
	}

	// Lay out: two columns when both fit unwrapped, else one wrapped column.
	const keyW = 14
	render := func(items []string, colW int) []string {
		var out []string
		for _, it := range items {
			if colW < 40 || width(it) <= colW {
				out = append(out, fit(it, colW))
				continue
			}
			// Wrap the description under its key.
			plain := ansi.Strip(it)
			key, desc := plain[:min(keyW, len(plain))], strings.TrimSpace(plain[min(keyW, len(plain)):])
			lines := wrap(desc, colW-keyW)
			out = append(out, th.Text.Render(fit(key, keyW))+th.Dim.Render(lines[0]))
			for _, l := range lines[1:] {
				out = append(out, strings.Repeat(" ", keyW)+th.Dim.Render(l))
			}
		}
		return out
	}
	var body []string
	if lw := w/2 - 2; lw >= maxWidth(legend) && lw >= maxWidth(keys) {
		l, r := render(legend, lw), render(keys, lw)
		for i := 0; i < max(len(l), len(r)); i++ {
			a, b := strings.Repeat(" ", lw), ""
			if i < len(l) {
				a = l[i]
			}
			if i < len(r) {
				b = r[i]
			}
			body = append(body, a+"   "+b)
		}
	} else {
		body = append(render(legend, w), "")
		body = append(body, render(keys, w)...)
	}

	// Scroll.
	view := h - 1
	maxScroll := max(0, len(body)-view)
	m.helpScroll = min(max(0, m.helpScroll), maxScroll)
	end := min(len(body), m.helpScroll+view)
	out := append([]string{}, body[m.helpScroll:end]...)
	for len(out) < view {
		out = append(out, "")
	}
	note := "  any key closes"
	if maxScroll > 0 {
		note = fmt.Sprintf("  ↑↓ scroll · %d-%d of %d · any other key closes", m.helpScroll+1, end, len(body))
	}
	return append(out, th.Dim.Render(note))
}

func maxWidth(lines []string) int {
	n := 0
	for _, l := range lines {
		n = max(n, width(l))
	}
	return n
}
