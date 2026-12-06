package main

// item 90 exact-budget pins, sfl side: the wide-rune flushness twin of
// cmd/sfu's arm plus the trimToDisplayWidth exact-budget pin. The pre-fix
// composition TruncateRight(s, max-1)+"…" undershot to max-1 cells whenever
// the cut left exactly 1 budget cell before a 2-cell grapheme — the ragged
// right edge (owner's visual signature class). Now the cut routes through
// tuiframe.TruncateToBudget (exact-budget) and every cut measures exactly
// its budget.

import (
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
)

// TestTrimToDisplayWidthExactBudgetSfl: the cut arm is EXACT-budget — a cut
// line measures exactly max cells and ends with the ellipsis; styled input
// keeps the reset before the ellipsis with only unstyled pad between.
func TestTrimToDisplayWidthExactBudgetSfl(t *testing.T) {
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
	resetIdx := strings.LastIndex(got, "\033[0m")
	tail := got[resetIdx+len("\033[0m"):]
	if !strings.HasSuffix(tail, "…") || strings.TrimSpace(tail) != "…" {
		t.Fatalf("between the reset and the ellipsis only unstyled pad spaces: %q", got)
	}
}

// TestMonitorIngestedTwoColumnWideRuneFlushSfl (item 90, sfl twin of
// cmd/sfu's arm): long wide-rune names force the CUT arm inside the real
// frame — every slot row must measure EXACTLY boxInner cells (the pre-fix
// undershoot rendered the ragged right edge).
func TestMonitorIngestedTwoColumnWideRuneFlushSfl(t *testing.T) {
	names := []string{
		"cjk 漢字テスト名前テスト名前テスト名前テスト名前テスト名前テスト名前.zip",
		"fam 👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦.zip",
		"Obsidian Ulps Free Bonus🪻.zip plus filler text so this name overruns the cell budget",
		"a-very-long-credential-dump-filename-that-overflows-the-cell-budget-fully.zip",
		"café-décor-notes-extremely-long-combining-marks-fixture-file-name-overruns.zip",
		"pw.zip",
	}
	oldH := monitorTermHeight
	monitorTermHeight = func() int { return 40 }
	t.Cleanup(func() { monitorTermHeight = oldH })
	oldW := termWidthFull
	termWidthFull = func() int { return 80 }
	t.Cleanup(func() { termWidthFull = oldW })
	tbl := monitortable.New()
	lines := ingestedPlain(monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", names, false))
	body := sflIngestedBoxBody(lines)
	if len(body) < 4 {
		t.Fatalf("frame missing the ingested box body:\n%s", strings.Join(body, "\n"))
	}
	bodyW := boxInner(80) // the width the engine packs into
	for i, ln := range body {
		if got := tuiVisibleWidth(ln); got != bodyW {
			t.Fatalf("slot row %d measures %d cells, want exactly %d (bodyW): %q", i, got, bodyW, ln)
		}
	}
	if !strings.Contains(strings.Join(body, "\n"), "…") {
		t.Fatalf("wide-rune names must actually exercise the cut arm:\n%s", strings.Join(body, "\n"))
	}
}
