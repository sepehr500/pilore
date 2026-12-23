package score

import (
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 9, 11, 18, 0, 0, 0, time.UTC)

func at(d time.Duration) int64  { return now.Add(-d).UnixMilli() }
func h(n float64) time.Duration { return time.Duration(n * float64(time.Hour)) }

func TestVisits(t *testing.T) {
	ts := []int64{at(h(72)), at(h(71.5)), at(h(71)), at(h(30)), at(h(29)), at(h(1))}
	v := Default.Visits(ts)
	if len(v) != 3 || v[0].Turns != 3 || v[1].Turns != 2 || v[2].Turns != 1 {
		t.Fatalf("visits: %+v", v)
	}
	if Default.Visits(nil) != nil {
		t.Fatal("nil in, nil out")
	}
}

func TestStatsAndImportance(t *testing.T) {
	// A revisited, deep, compacted session touched 2h ago should massively
	// outrank a one-shot from right now.
	var heavy []int64
	for d := 17; d >= 0; d -= 2 {
		for i := 0; i < 30; i++ {
			heavy = append(heavy, at(h(float64(d*24)+2+float64(i)/10)))
		}
	}
	hs := Default.Stats(heavy, 9, false, now)
	os := Default.Stats([]int64{at(h(0.1)), at(h(0.05))}, 0, false, now)
	if hs.Visits != 9 || hs.OneShot || !os.OneShot {
		t.Fatalf("heavy=%+v oneshot=%+v", hs, os)
	}
	if hs.Importance < 5*os.Importance {
		t.Fatalf("importance heavy=%.2f oneshot=%.2f", hs.Importance, os.Importance)
	}
	// Starring exempts a one-shot from the noise filter.
	if Default.Stats([]int64{at(h(1))}, 0, true, now).OneShot {
		t.Fatal("starred one-shot must not be hidden")
	}
	// Deep single-prompt sessions (high message count or compaction) are not one-shots.
	if Default.StatsFor([]int64{at(h(1))}, 50, 0, false, now).OneShot {
		t.Fatal("50-message single-prompt session must not be a one-shot")
	}
	if Default.StatsFor([]int64{at(h(1))}, 4, 1, false, now).OneShot {
		t.Fatal("compacted session must not be a one-shot")
	}
	if !Default.StatsFor([]int64{at(h(1))}, 4, 0, false, now).OneShot {
		t.Fatal("tiny 4-message session should still be a one-shot")
	}
	// Recency: same stats, a year old, is worth the floor multiplier.
	fresh := Default.Importance(5, 50, 1, 10, false, 0)
	old := Default.Importance(5, 50, 1, 10, false, 365*24*time.Hour)
	if ratio := old / fresh; ratio < 0.28 || ratio > 0.30 { // 0.4 / 1.4
		t.Fatalf("recency ratio %.3f", ratio)
	}
}

func TestSpark(t *testing.T) {
	a := DefaultAxis
	// Today, 3 days ago, 2 weeks ago, 3 months ago.
	ts := []int64{at(h(1)), at(h(1.5)), at(h(3 * 24)), at(h(14 * 24)), at(h(90 * 24))}
	s := a.Spark(ts, now)
	rs := []rune(s)
	if len(rs) != a.Width() {
		t.Fatalf("width %d != %d: %q", len(rs), a.Width(), s)
	}
	if rs[a.Months] != '│' || rs[a.Months+a.Weeks+1] != '│' {
		t.Fatalf("separators misplaced: %q", s)
	}
	if rs[len(rs)-1] != '█' { // today has the max (2)
		t.Fatalf("today cell should be max: %q", s)
	}
	if rs[len(rs)-4] == '·' { // 3 days ago
		t.Fatalf("3d-ago cell empty: %q", s)
	}
	if strings.Trim(string(rs[:a.Months]), "·") == "" {
		t.Fatalf("3mo-ago cell empty: %q", s)
	}
	if a.Spark(nil, now) != strings.Repeat("·", a.Months)+"│"+strings.Repeat("·", a.Weeks)+"│"+strings.Repeat("·", a.Days) {
		t.Fatalf("empty spark: %q", a.Spark(nil, now))
	}
	if len([]rune(a.Label())) != a.Width() {
		t.Fatalf("label width: %q", a.Label())
	}
}

func TestTrend(t *testing.T) {
	if Trend(nil, now) != "·" {
		t.Fatal("empty")
	}
	if Trend([]int64{at(h(24)), at(h(25)), at(h(10 * 24))}, now) != "↑" {
		t.Fatal("up")
	}
	if Trend([]int64{at(h(24)), at(h(10 * 24)), at(h(11 * 24))}, now) != "↓" {
		t.Fatal("down")
	}
	if Trend([]int64{at(h(24)), at(h(10 * 24))}, now) != "→" {
		t.Fatal("flat")
	}
}

func TestAge(t *testing.T) {
	cases := map[time.Duration]string{
		30 * time.Second: "now", 5 * time.Minute: "5m", 3 * time.Hour: "3h",
		30 * time.Hour: "30h", 5 * 24 * time.Hour: "5d", 3 * 7 * 24 * time.Hour: "3w",
		100 * 24 * time.Hour: "3mo", 400 * 24 * time.Hour: "1y",
	}
	for d, want := range cases {
		if got := Age(d); got != want {
			t.Errorf("Age(%v)=%q want %q", d, got, want)
		}
	}
}
