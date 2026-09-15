package tui

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/sepehr500/pilore/internal/index"
	"github.com/sepehr500/pilore/internal/score"
	"github.com/sepehr500/pilore/internal/session"
)

// projectDetail is the dashboard shown when a group header is selected.
type projectDetail struct {
	files      []index.AggFile
	commands   []session.Command
	activeDays int // distinct days with activity in the last 120
	peakWeek   time.Time
	peakTurns  int
	thisWeek   int
	models     map[string]float64 // cost by model family
}

func fetchProjectDetail(ix *index.Index, g *group) *projectDetail {
	d := &projectDetail{models: map[string]float64{}}
	seqs := make([]int64, 0, len(g.rows))
	days := map[int64]bool{}
	weeks := map[int64]int{}
	now := time.Now()
	cut := now.AddDate(0, 0, -120).UnixMilli()
	weekAgo := now.AddDate(0, 0, -7).UnixMilli()
	for _, r := range g.rows {
		seqs = append(seqs, r.meta.Seq)
		for _, t := range r.meta.UserTS {
			if t >= cut {
				days[t/86_400_000] = true
			}
			weeks[t/(7*86_400_000)]++
			if t >= weekAgo {
				d.thisWeek++
			}
		}
		// Cost attribution: split evenly across the session's models.
		if len(r.meta.Models) > 0 {
			share := r.meta.Cost / float64(len(r.meta.Models))
			for _, mdl := range r.meta.Models {
				d.models[modelFamily(mdl)] += share
			}
		}
	}
	d.activeDays = len(days)
	for wk, n := range weeks {
		if n > d.peakTurns {
			d.peakTurns, d.peakWeek = n, time.UnixMilli(wk*7*86_400_000)
		}
	}
	d.files, _ = ix.ProjectFiles(seqs, 5)
	d.commands, _ = ix.ProjectCommands(seqs, 3)
	return d
}

// modelFamily shortens "anthropic/claude-opus-4.6" to "opus", "openai/gpt-5.6-sol" to "gpt".
func modelFamily(m string) string {
	if i := strings.IndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	for _, fam := range []string{"opus", "sonnet", "haiku", "kimi", "gpt", "gemini", "deepseek", "qwen", "grok", "fable", "astra"} {
		if strings.Contains(m, fam) {
			return fam
		}
	}
	if i := strings.IndexAny(m, "-:"); i > 0 {
		return m[:i]
	}
	return m
}

func (m *Model) viewProjectDetail(g *group, w, h int) []string {
	th := m.theme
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
	rank := 0
	for i, gg := range m.groups {
		if gg == g {
			rank = i + 1
			break
		}
	}
	add(th.Accent.Render(fit(fmt.Sprintf("PROJECT · RANKS %d OF %d", rank, len(m.groups)), w)))
	add(th.Text.Bold(true).Render(fit(g.label, w)))
	add(th.Dim.Render(fitLeft(fmt.Sprintf("%s · %d sessions · active %s ago", g.key, len(g.rows), score.Age(m.now.Sub(g.last))), w)))
	add("")

	d := m.projDetail
	label(fmt.Sprintf("totals across %d active sessions", len(g.rows)), "")
	avg := 0
	if len(g.rows) > 0 {
		avg = g.turns / len(g.rows)
	}
	add(fmt.Sprintf("%s %s %s", fit("user turns", 12), th.Text.Render(rfit(fmt.Sprint(g.turns), 9)), th.Dim.Render(fmt.Sprintf("· avg %d / session", avg))))
	add(fmt.Sprintf("%s %s %s", fit("visits", 12), th.Text.Render(rfit(fmt.Sprint(g.visits), 9)), th.Dim.Render(fmt.Sprintf("· %d one-shots hidden", g.oneShots))))
	add(fmt.Sprintf("%s %s", fit("compactions", 12), th.Text.Render(rfit(fmt.Sprint(g.comp), 9))))
	if d != nil {
		add(fmt.Sprintf("%s %s %s", fit("active days", 12), th.Text.Render(rfit(fmt.Sprint(d.activeDays), 9)), th.Dim.Render("· of the last 120")))
	}
	cost := fmt.Sprintf("$%.2f", g.cost)
	add(fmt.Sprintf("%s %s", fit("cost", 12), th.Text.Render(rfit(cost, 9))))
	if d != nil && len(d.models) > 0 {
		type kv struct {
			k string
			v float64
		}
		var kvs []kv
		for k, v := range d.models {
			kvs = append(kvs, kv{k, v})
		}
		sort.Slice(kvs, func(i, j int) bool { return kvs[i].v > kvs[j].v })
		var parts []string
		for i, e := range kvs {
			if i >= 3 {
				break
			}
			parts = append(parts, fmt.Sprintf("%s $%.0f", e.k, e.v))
		}
		add(fmt.Sprintf("%s %s", fit("models", 12), th.Dim.Render(fit(strings.Join(parts, " · "), w-13))))
	}
	add("")

	label("activity · all sessions summed", "")
	add(fmt.Sprintf("%s %s", fit("shape", 12), th.Text.Render(m.axis.Render(g.buckets))))
	if d != nil {
		if d.peakTurns > 0 {
			add(fmt.Sprintf("%s %s", fit("peak week", 12), th.Dim.Render(fmt.Sprintf("%s · %d turns", d.peakWeek.Local().Format("Jan 02"), d.peakTurns))))
		}
		add(fmt.Sprintf("%s %s", fit("this week", 12), th.Dim.Render(fmt.Sprintf("%d turns", d.thisWeek))))
	}
	add("")

	if d == nil {
		add(th.Dim.Render("loading…"))
		return out
	}
	if len(d.files) > 0 {
		label("files most touched", "sessions · edits")
		for _, f := range d.files {
			right := fmt.Sprintf("%d · %d", f.Sessions, f.N)
			add(fitLeft(f.Path, w-width(right)-2) + "  " + th.Dim.Render(right))
		}
		add("")
	}
	if len(d.commands) > 0 {
		label("commands run most", "")
		var parts []string
		for _, c := range d.commands {
			parts = append(parts, fmt.Sprintf("%s ×%d", c.Cmd, c.N))
		}
		add(th.Dim.Render(fit(strings.Join(parts, " · "), w)))
		add("")
	}
	// Most recent session in the group.
	var latest *row
	for i := range g.rows {
		if latest == nil || g.rows[i].stats.LastUser.After(latest.stats.LastUser) {
			latest = &g.rows[i]
		}
	}
	if latest != nil && len(out) < h-3 {
		label("last active", score.Age(m.now.Sub(latest.stats.LastUser))+" ago")
		title, _ := displayTitle(latest.meta)
		add(fit(title, w))
		if latest.meta.LastMessage != "" {
			add(clampLines(styleLines(wrap("“"+latest.meta.LastMessage+"”", w), th.Muted), 2)...)
		}
	}
	return out
}
