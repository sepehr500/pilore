package tui

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/sepehr500/pilore/internal/index"
	"github.com/sepehr500/pilore/internal/score"
)

// row is one visible session with its derived stats and (in search mode)
// its hit information.
type row struct {
	meta    *index.Meta
	stats   score.Stats
	starred bool
	hit     *index.Hit // nil in browse mode
	// relevance in [0,1] — normalised bm25 × term coverage; 1 in browse mode.
	relevance float64
	score     float64 // what the current sort key orders by
}

type sortKey int

const (
	sortImportance sortKey = iota
	sortRecent
	sortVisits
	sortTurns
	sortSpan
	sortTrend
	sortCost
	sortRelevance // search mode only
	sortKeyCount
)

func (k sortKey) String() string {
	return [...]string{"importance", "recent", "visits", "turns", "span", "trend", "cost", "relevance"}[k]
}

// label is the display name; in search mode the importance sort is really
// importance × relevance and says so.
func (k sortKey) label(searching bool) string {
	if k == sortImportance && searching {
		return "importance × relevance"
	}
	return k.String()
}

// buildRows derives the visible rows from the metadata (and hits when
// searching), applies the one-shot filter and sorts.
func buildRows(metas []*index.Meta, hits []*index.Hit, stars map[string]bool, w score.Weights, key sortKey, showOneShots bool, now time.Time) []row {
	var rows []row
	if hits == nil {
		rows = make([]row, 0, len(metas))
		for _, m := range metas {
			st := w.Stats(m.UserTS, m.Compactions, stars[m.File], now)
			if st.OneShot && !showOneShots {
				continue
			}
			rows = append(rows, row{meta: m, stats: st, starred: stars[m.File], relevance: 1})
		}
	} else {
		bySeq := make(map[int64]*index.Meta, len(metas))
		for _, m := range metas {
			bySeq[m.Seq] = m
		}
		// Normalise bm25: ranks are negative, lower is better.
		best := 0.0
		for _, h := range hits {
			if h.BestRank < best {
				best = h.BestRank
			}
		}
		for _, h := range hits {
			m := bySeq[h.Seq]
			if m == nil {
				continue
			}
			st := w.Stats(m.UserTS, m.Compactions, stars[m.File], now)
			if st.OneShot && !showOneShots {
				continue
			}
			rel := relevance(h, best)
			rows = append(rows, row{meta: m, stats: st, starred: stars[m.File], hit: h, relevance: rel})
		}
	}
	for i := range rows {
		rows[i].score = rowScore(&rows[i], key, now)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].score != rows[j].score {
			return rows[i].score > rows[j].score
		}
		return rows[i].stats.LastUser.After(rows[j].stats.LastUser)
	})
	return rows
}

// relevance maps a hit to [0,1].
//
// Evidence, strongest first: the query appears as a phrase; a term is in the
// session name; the user's own words matched. Then bm25 quality, match
// depth and term coverage refine it. Tool-output-only matches are weak, and
// a couple of assistant mentions buried in a huge session count for little.
func relevance(h *index.Hit, best float64) float64 {
	quality := 0.5
	if best < 0 {
		quality = 0.3 + 0.7*(h.BestRank/best)
	}
	depth := math.Min(1, 0.35+0.18*math.Log2(1+float64(h.Matches)))
	coverage := 1.0
	if h.TermCount > 0 {
		coverage = 0.5 + 0.5*float64(h.TermsHit)/float64(h.TermCount)
	}
	rel := quality * depth * coverage

	chat := h.ByRole["user"] + h.ByRole["name"] + h.ByRole["compaction"]
	switch {
	case chat > 0:
		rel *= 1.3
	case h.ByRole["assistant"] == 0:
		rel *= 0.5 // tool output only
	default:
		// Assistant-only: scale by how much of the conversation is involved.
		rel *= 0.6
	}
	if h.TermCount > 1 && !h.Phrase {
		rel *= 0.6 // terms co-occur but not as the phrase typed
	}
	if h.Phrase && h.TermCount > 1 {
		rel = math.Max(rel, 0.75)
	}
	if h.NameHit {
		rel = math.Max(rel, 0.95)
	}
	return math.Min(1, rel)
}

func rowScore(r *row, key sortKey, now time.Time) float64 {
	switch key {
	case sortRecent:
		return float64(r.stats.LastUser.UnixMilli())
	case sortVisits:
		return float64(r.stats.Visits)
	case sortTurns:
		return float64(r.meta.UserTurns)
	case sortSpan:
		return r.stats.SpanDays
	case sortTrend:
		this, last := weekCounts(r.meta.UserTS, now)
		return float64(this-last)*1000 + float64(this)
	case sortCost:
		return r.meta.Cost
	case sortRelevance:
		if r.hit != nil {
			return r.relevance*1000 + float64(r.hit.Matches)
		}
		return 0
	default:
		if r.hit == nil {
			return r.stats.Importance
		}
		// Relevance leads; importance breaks ties on a log scale so an 8×
		// importance gap cannot overturn a clear relevance difference.
		return r.relevance * (1 + math.Log1p(r.stats.Importance))
	}
}

func weekCounts(ts []int64, now time.Time) (this, last int) {
	weekAgo := now.Add(-7 * 24 * time.Hour).UnixMilli()
	twoAgo := now.Add(-14 * 24 * time.Hour).UnixMilli()
	for _, t := range ts {
		switch {
		case t >= weekAgo:
			this++
		case t >= twoAgo:
			last++
		}
	}
	return
}

// countOneShots reports how many sessions the noise filter hides (browse
// mode) or how many matching one-shots are hidden (search mode).
func countOneShots(metas []*index.Meta, hits []*index.Hit, stars map[string]bool, w score.Weights, now time.Time) int {
	n := 0
	if hits == nil {
		for _, m := range metas {
			if w.Stats(m.UserTS, m.Compactions, stars[m.File], now).OneShot {
				n++
			}
		}
		return n
	}
	bySeq := make(map[int64]*index.Meta, len(metas))
	for _, m := range metas {
		bySeq[m.Seq] = m
	}
	for _, h := range hits {
		if m := bySeq[h.Seq]; m != nil && w.Stats(m.UserTS, m.Compactions, stars[m.File], now).OneShot {
			n++
		}
	}
	return n
}

// displayTitle is the row title: name, else first message in quotes.
func displayTitle(m *index.Meta) (title string, unnamed bool) {
	if m.Name != "" {
		return m.Name, false
	}
	if m.FirstMessage != "" {
		return "“" + m.FirstMessage + "”", true
	}
	return "(empty)", true
}

func baseName(p string) string {
	if i := strings.LastIndexAny(p, "/\\"); i >= 0 {
		return p[i+1:]
	}
	return p
}
