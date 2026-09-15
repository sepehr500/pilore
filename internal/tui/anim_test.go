package tui

import "testing"

func TestGrowSpark(t *testing.T) {
	in := "··▁█│▄▂"
	if got := growSpark(in, 1); got != in {
		t.Fatalf("f=1 should be identity: %q", got)
	}
	if got := growSpark(in, 0); got != "··▁▁│▁▁" {
		t.Fatalf("f=0 should flatten to ▁: %q", got)
	}
	if got := growSpark(in, 0.5); got != "··▁▅│▃▂" {
		t.Fatalf("f=0.5: %q", got)
	}
}
