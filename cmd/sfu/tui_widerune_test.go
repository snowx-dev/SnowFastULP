package main

// item 90 exact-budget pin, sfu side: the trimToDisplayWidth cut arm is
// EXACT-budget — a cut line measures exactly max cells (the pre-fix
// composition TruncateRight(s, max-1)+ansiReset+"…" undershot to max-1 cells
// whenever the cut left exactly 1 budget cell before a 2-cell grapheme). The
// cut now routes through tuiframe.TruncateToBudget.

import (
	"strings"
	"testing"
)

func TestTrimToDisplayWidthExactBudget(t *testing.T) {
	in := "cjk 漢字テスト名前テスト名前テスト名前テスト名前テスト名前テスト名前.txt"
	for _, max := range []int{6, 8, 13, 26, 46} {
		got := trimToDisplayWidth(in, max)
		if w := tuiVisibleWidth(got); w != max {
			t.Fatalf("cut to %d measures %d cells, want exactly %d: %q", max, w, max, got)
		}
		if !strings.HasSuffix(got, "…") {
			t.Fatalf("cut line must end with the ellipsis: %q", got)
		}
	}
	styled := "\033[38;2;255;100;100m" + in + "\033[0m"
	got := trimToDisplayWidth(styled, 26)
	if w := tuiVisibleWidth(got); w != 26 {
		t.Fatalf("styled cut measures %d, want 26: %q", w, got)
	}
	resetIdx := strings.LastIndex(got, ansiReset)
	tail := got[resetIdx+len(ansiReset):]
	if !strings.HasSuffix(tail, "…") || strings.TrimSpace(tail) != "…" {
		t.Fatalf("between the reset and the ellipsis only unstyled pad spaces: %q", got)
	}
}
