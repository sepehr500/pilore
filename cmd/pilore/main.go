// pilore — browse, search and back up your pi coding-agent sessions.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/sepehr500/pilore/internal/config"
	"github.com/sepehr500/pilore/internal/index"
	"github.com/sepehr500/pilore/internal/score"
	"github.com/sepehr500/pilore/internal/store"
	"github.com/sepehr500/pilore/internal/tui"
)

// version is set by goreleaser via -ldflags "-X main.version=…".
// version is set by goreleaser via -ldflags; `go install pkg@vX` leaves it
// empty and we fall back to the module version recorded in the binary.
var version = ""

func versionString() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return "dev"
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pilore:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if len(args) == 0 {
		return runTUI(cfg)
	}
	switch args[0] {
	case "index":
		return cmdIndex(cfg, args[1:])
	case "top":
		return cmdTop(cfg, args[1:])
	case "search":
		return cmdSearch(cfg, args[1:])
	case "backup":
		return cmdBackup(cfg, args[1:])
	case "version", "--version", "-v":
		fmt.Println("pilore", versionString())
		return nil
	case "-h", "--help", "help":
		usage()
		return nil
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func usage() {
	fmt.Print(`pilore — browse, search and back up your pi sessions

usage:
  pilore                      open the TUI
  pilore index [-rebuild]     refresh the index and print stats
  pilore top [-n 20]          print the most important sessions
  pilore search [flags] <q>   ranked search (-n, -p, -f, --since, --in, --user, --sort, --json)
  pilore backup ...           snapshot sessions to a directory or s3:// (see: pilore backup -h)

config: ~/.config/pilore/config.toml   data: ~/.local/share/pilore/
press ? inside the TUI for the legend and key reference.
`)
}

func openIndex(cfg *config.Config, refresh bool) (*index.Index, error) {
	ix, err := index.Open(cfg.IndexPath())
	if err != nil {
		return nil, err
	}
	if refresh {
		var last int
		_, err = ix.RefreshAll(context.Background(), cfg.SourceDirs(), func(p index.Progress) {
			if p.Total > 0 && (p.Done-last >= 50 || p.Done == p.Total) {
				last = p.Done
				fmt.Fprintf(os.Stderr, "\rindexing %d/%d", p.Done, p.Total)
			}
		})
		if last > 0 {
			fmt.Fprintln(os.Stderr)
		}
		if err != nil {
			ix.Close()
			return nil, err
		}
	}
	return ix, nil
}

func cmdIndex(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("index", flag.ContinueOnError)
	rebuild := fs.Bool("rebuild", false, "delete and rebuild the index")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *rebuild {
		for _, s := range []string{"", "-wal", "-shm"} {
			os.Remove(cfg.IndexPath() + s)
		}
	}
	ix, err := index.Open(cfg.IndexPath())
	if err != nil {
		return err
	}
	defer ix.Close()
	var last int
	st, err := ix.RefreshAll(context.Background(), cfg.SourceDirs(), func(p index.Progress) {
		if p.Total > 0 && (p.Done-last >= 25 || p.Done == p.Total) {
			last = p.Done
			fmt.Fprintf(os.Stderr, "\rindexing %d/%d", p.Done, p.Total)
		}
	})
	if last > 0 {
		fmt.Fprintln(os.Stderr)
	}
	if err != nil {
		return err
	}
	n, _ := ix.Count()
	fmt.Printf("%d sessions · scanned %d · indexed %d · removed %d · %s\n%s\n",
		n, st.Scanned, st.Indexed, st.Removed, st.Elapsed.Round(time.Millisecond), cfg.IndexPath())
	return nil
}

func cmdTop(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("top", flag.ContinueOnError)
	n := fs.Int("n", 20, "rows")
	all := fs.Bool("all", false, "include one-shot sessions")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ix, err := openIndex(cfg, true)
	if err != nil {
		return err
	}
	defer ix.Close()
	metas, err := ix.Sessions()
	if err != nil {
		return err
	}
	w := cfg.ScoreWeights()
	now := time.Now()
	type row struct {
		m  *index.Meta
		st score.Stats
	}
	var rows []row
	for _, m := range metas {
		st := w.StatsFor(m.UserTS, m.Messages, m.Compactions, false, now)
		if st.OneShot && !*all {
			continue
		}
		rows = append(rows, row{m, st})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].st.Importance > rows[j].st.Importance })
	ax := score.DefaultAxis
	fmt.Printf("%s  %-44s %-16s %3s %5s %6s %3s %5s %s\n", ax.Label(), "session", "project", "↺", "t", "span", "⧉", "last", "score")
	for i, r := range rows {
		if i >= *n {
			break
		}
		title := r.m.Title()
		if len(title) > 44 {
			title = title[:43] + "…"
		}
		fmt.Printf("%s  %-44s %-16s %3d %5d %6s %3d %5s %5.1f\n",
			ax.Spark(r.m.UserTS, now), title, trunc(r.m.Project(), 16),
			r.st.Visits, r.m.UserTurns, fmt.Sprintf("%.1fd", r.st.SpanDays), r.m.Compactions,
			score.Age(now.Sub(r.st.LastUser)), r.st.Importance)
	}
	fmt.Printf("\n%d active · %d one-shots hidden\n", len(rows), len(metas)-len(rows))
	return nil
}

func cmdSearch(cfg *config.Config, args []string) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	limit := fs.Int("n", 20, "max rows to print (0 = all)")
	project := fs.String("p", "", "filter by project / cwd substring")
	fileFilter := fs.String("f", "", "filter by touched file substring")
	since := fs.String("since", "", "modified after (e.g. 7d, 2w, 2026-11-01)")
	before := fs.String("before", "", "modified before (e.g. 2026-12-01)")
	scope := fs.String("in", "", "restrict scope: title | user | chat | assistant | tool")
	userOnly := fs.Bool("user", false, "shorthand for -in user")
	sortBy := fs.String("sort", "blended", "sort order: blended | relevance | recent | importance")
	noRefresh := fs.Bool("no-refresh", false, "skip incremental index refresh")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var parts []string
	if *project != "" {
		parts = append(parts, "p:"+*project)
	}
	if *fileFilter != "" {
		parts = append(parts, "f:"+*fileFilter)
	}
	if *since != "" {
		parts = append(parts, "after:"+*since)
	}
	if *before != "" {
		parts = append(parts, "before:"+*before)
	}
	if *userOnly {
		parts = append(parts, "in:user")
	} else if *scope != "" {
		parts = append(parts, "in:"+*scope)
	}
	parts = append(parts, fs.Args()...)
	q := strings.TrimSpace(strings.Join(parts, " "))
	if q == "" {
		return fmt.Errorf("search: query required")
	}

	ix, err := openIndex(cfg, !*noRefresh)
	if err != nil {
		return err
	}
	defer ix.Close()

	stars := map[string]bool{}
	if st, err := store.Open(cfg.StorePath()); err == nil {
		if sm, err := st.Stars(); err == nil {
			stars = sm
		}
		st.Close()
	}

	start := time.Now()
	hits, err := ix.Search(q)
	if err != nil {
		return err
	}
	metas, err := ix.Sessions()
	if err != nil {
		return err
	}
	bySeq := make(map[int64]*index.Meta, len(metas))
	for _, m := range metas {
		bySeq[m.Seq] = m
	}

	w := cfg.ScoreWeights()
	now := time.Now()
	type rankedHit struct {
		hit   *index.Hit
		meta  *index.Meta
		stats score.Stats
		score float64
	}
	ranked := make([]rankedHit, 0, len(hits))
	for _, h := range hits {
		m := bySeq[h.Seq]
		if m == nil {
			continue
		}
		st := w.StatsFor(m.UserTS, m.Messages, m.Compactions, stars[m.File], now)
		var sc float64
		switch strings.ToLower(*sortBy) {
		case "relevance":
			sc = h.Relevance*1000 + float64(h.Matches)
		case "recent":
			sc = float64(m.Modified.UnixMilli())
		case "importance":
			sc = st.Importance
		default:
			sc = index.BlendScore(h.Relevance, st.Importance)
		}
		ranked = append(ranked, rankedHit{hit: h, meta: m, stats: st, score: sc})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].meta.Modified.After(ranked[j].meta.Modified)
	})

	elapsed := time.Since(start).Round(time.Millisecond)
	show := ranked
	if *limit > 0 && len(show) > *limit {
		show = show[:*limit]
	}
	for _, r := range show {
		if len(r.hit.Snippets) == 0 && r.hit.TermCount > 0 {
			if s := ix.SessionSnippet(r.meta.Seq, q); s != "" {
				r.hit.Snippets = []string{s}
			}
		}
	}

	if *asJSON {
		type jsonHit struct {
			File       string         `json:"file"`
			ID         string         `json:"id"`
			Title      string         `json:"title"`
			Project    string         `json:"project"`
			CWD        string         `json:"cwd"`
			Modified   string         `json:"modified"`
			UserTurns  int            `json:"user_turns"`
			Messages   int            `json:"messages"`
			Cost       float64        `json:"cost"`
			Relevance  float64        `json:"relevance"`
			Importance float64        `json:"importance"`
			Score      float64        `json:"score"`
			TermsHit   int            `json:"terms_hit"`
			TermCount  int            `json:"term_count"`
			Matches    int            `json:"matches"`
			ByRole     map[string]int `json:"by_role"`
			Snippet    string         `json:"snippet,omitempty"`
		}
		out := make([]jsonHit, 0, len(show))
		for _, r := range show {
			snip := ""
			if len(r.hit.Snippets) > 0 {
				snip = strings.NewReplacer(index.SnippetStart, "[", index.SnippetEnd, "]").Replace(r.hit.Snippets[0])
			}
			out = append(out, jsonHit{
				File: r.meta.File, ID: r.meta.ID, Title: r.meta.Title(),
				Project: r.meta.Project(), CWD: r.meta.CWD,
				Modified: r.meta.Modified.Format(time.RFC3339),
				UserTurns: r.meta.UserTurns, Messages: r.meta.Messages, Cost: r.meta.Cost,
				Relevance: r.hit.Relevance, Importance: r.stats.Importance, Score: r.score,
				TermsHit: r.hit.TermsHit, TermCount: r.hit.TermCount,
				Matches: r.hit.Matches, ByRole: r.hit.ByRole, Snippet: snip,
			})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}

	fmt.Printf("%d sessions match in %s\n\n", len(ranked), elapsed)
	for _, r := range show {
		h, m := r.hit, r.meta
		snip := ""
		if len(h.Snippets) > 0 {
			snip = strings.NewReplacer(index.SnippetStart, "[", index.SnippetEnd, "]").Replace(h.Snippets[0])
		}
		age := "—"
		if !m.Modified.IsZero() {
			age = score.Age(now.Sub(m.Modified))
		}
		terms := "filter"
		if h.TermCount > 0 {
			terms = fmt.Sprintf("%d/%d", h.TermsHit, h.TermCount)
		}
		fmt.Printf("%-44s %-14s %4s  rel %.2f  %-6s %3d hits  Y%d/P%d/T%d\n",
			trunc(m.Title(), 44), trunc(m.Project(), 14), age, h.Relevance, terms, h.Matches,
			h.ByRole["user"], h.ByRole["assistant"], h.ByRole["toolResult"])
		if snip != "" {
			fmt.Printf("   %s\n", trunc(snip, 110))
		}
		fmt.Printf("   %s\n", m.File)
	}
	return nil
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func runTUI(cfg *config.Config) error {
	ix, err := index.Open(cfg.IndexPath())
	if err != nil {
		return err
	}
	defer ix.Close()
	st, err := store.Open(cfg.StorePath())
	if err != nil {
		return err
	}
	defer st.Close()
	p := tea.NewProgram(tui.New(cfg, ix, st), tea.WithAltScreen())
	_, err = p.Run()
	return err
}
