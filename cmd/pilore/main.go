// pilore — browse, search and back up your pi coding-agent sessions.
package main

import (
	"context"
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
  pilore                 open the TUI
  pilore index           refresh the index and print stats
  pilore top [-n 20]     print the most important sessions
  pilore search <query>  full-text search from the command line
  pilore backup ...      snapshot sessions to a directory or s3:// (see: pilore backup -h)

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
		st := w.Stats(m.UserTS, m.Compactions, false, now)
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
	q := strings.Join(args, " ")
	if q == "" {
		return fmt.Errorf("search: query required")
	}
	ix, err := openIndex(cfg, false)
	if err != nil {
		return err
	}
	defer ix.Close()
	start := time.Now()
	hits, err := ix.Search(q)
	if err != nil {
		return err
	}
	metas, _ := ix.Sessions()
	bySeq := map[int64]*index.Meta{}
	for _, m := range metas {
		bySeq[m.Seq] = m
	}
	fmt.Printf("%d sessions match in %s\n\n", len(hits), time.Since(start).Round(time.Millisecond))
	for i, h := range hits {
		if i >= 15 {
			break
		}
		m := bySeq[h.Seq]
		if m == nil {
			continue
		}
		snip := ""
		if len(h.Snippets) > 0 {
			snip = strings.NewReplacer(index.SnippetStart, "[", index.SnippetEnd, "]").Replace(h.Snippets[0])
		}
		fmt.Printf("%-48s %-14s %d/%d terms  %3d hits  Y%d/P%d/T%d\n   %s\n",
			trunc(m.Title(), 48), trunc(m.Project(), 14), h.TermsHit, h.TermCount, h.Matches,
			h.ByRole["user"], h.ByRole["assistant"], h.ByRole["toolResult"], trunc(snip, 110))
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
