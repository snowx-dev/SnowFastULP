package tuiframe

import (
	"strings"
	"testing"
)

// CJK characters occupy two terminal cells; VisibleWidth must count cells, not runes.
func TestVisibleWidthCountsCells(t *testing.T) {
	cases := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"abc", 3},
		{"café", 4},
		{"你好", 4},
		{"a你b", 4},
		{"👨‍👩‍👧", 2},   // ZWJ family: one grapheme cluster, 2 cells
		{"e\u0301", 1}, // combining accent: one grapheme, 1 cell
		{"\033[31mab\033[0m", 2},
		{"\033[31m你\033[0m好", 4},
	}
	for _, tc := range cases {
		if got := VisibleWidth(tc.in); got != tc.want {
			t.Errorf("VisibleWidth(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestTruncateRightRespectsBudget(t *testing.T) {
	if got := TruncateRight("abcdef", 4); got != "abcd" {
		t.Errorf("TruncateRight ASCII = %q, want %q", got, "abcd")
	}
	// Wide chars: budget 4 holds "ab你" (1+1+2), the second 你 doesn't fit.
	if got := TruncateRight("ab你你", 4); got != "ab你" {
		t.Errorf("TruncateRight wide = %q, want %q", got, "ab你")
	}
	if got := TruncateRight("abcdef", 0); got != "" {
		t.Errorf("TruncateRight max=0 = %q, want empty", got)
	}
	if got := TruncateRight("abcdef", -2); got != "" {
		t.Errorf("TruncateRight max<0 = %q, want empty", got)
	}
}

func TestTruncateRightPreservesANSI(t *testing.T) {
	s := "\033[31mred\033[0mplain"
	got := TruncateRight(s, 4)
	if VisibleWidth(got) != 4 {
		t.Fatalf("width = %d, want 4 (%q)", VisibleWidth(got), got)
	}
	if !strings.Contains(got, "\033[31m") {
		t.Fatalf("ANSI color sequence dropped: %q", got)
	}
	if strings.Contains(got, "plain") {
		t.Fatalf("tail not truncated: %q", got)
	}
}

func TestTruncateRightNeverSplitsGrapheme(t *testing.T) {
	// The family emoji is one 2-cell cluster; budget 1 must not split it —
	// it must return "" (or the empty prefix) rather than half an emoji.
	if got := TruncateRight("👨‍👩‍👧ab", 1); VisibleWidth(got) > 1 {
		t.Errorf("TruncateRight split/overflowed grapheme: %q width %d", got, VisibleWidth(got))
	}
}

func TestTruncateLeftKeepsTailAndEllipsis(t *testing.T) {
	if got := TruncateLeft("abcdefghij", 4); got != "…hij" {
		t.Errorf("TruncateLeft ASCII = %q, want %q", got, "…hij")
	}
	if got := TruncateLeft("short", 8); got != "short" {
		t.Errorf("fitting string must be unchanged: %q", got)
	}
	if got := TruncateLeft("abc", 0); got != "" {
		t.Errorf("max=0 = %q, want empty", got)
	}
}

func TestTruncateLeftWideAndGraphemes(t *testing.T) {
	// 7 cells: a(1) 你(2) b(1) 你(2) c(1). Budget 5 keeps the rightmost 4
	// cells plus the ellipsis.
	if got := TruncateLeft("a你b你c", 5); got != "…b你c" {
		t.Errorf("TruncateLeft wide = %q, want %q", got, "…b你c")
	}
	got := TruncateLeft(strings.Repeat("你", 10)+"tail", 6)
	if VisibleWidth(got) != 6 {
		t.Fatalf("width = %d, want 6 (%q)", VisibleWidth(got), got)
	}
	if !strings.HasPrefix(got, "…") {
		t.Fatalf("expected ellipsis prefix: %q", got)
	}
	if strings.Contains(got, "\ufffd") {
		t.Fatalf("mojibake in %q", got)
	}
	// Grapheme cluster must never be split even when it straddles the cut.
	fam := "👨‍👩‍👧" // 2-cell cluster
	got = TruncateLeft("ab"+fam+"cd", 5)
	if !utf8ValidNoSplit(got, fam) {
		t.Errorf("grapheme cluster split or mangled: %q", got)
	}
}

func utf8ValidNoSplit(s, cluster string) bool {
	return strings.Contains(s, cluster) || strings.Contains(s, "…"+cluster) || strings.HasSuffix(s, cluster)
}

func TestPadOrTrimExactCells(t *testing.T) {
	if got := PadOrTrim("ab", 5); got != "ab   " {
		t.Errorf("pad = %q, want %q", got, "ab   ")
	}
	// item 90: the trim arm pads to EXACTLY budget — the pin's original
	// expectation (你好a = exactly 5 cells, boundary-exact cut) is unchanged;
	// the undershoot only fired when 1 budget cell preceded a 2-cell
	// grapheme (covered by TestPadOrTrimExactBudget's sweep).
	if got := PadOrTrim("你好ab", 5); got != "你好a" {
		t.Errorf("trim wide = %q, want %q", got, "你好a")
	}
	if got := PadOrTrim("exact", 5); got != "exact" {
		t.Errorf("exact = %q", got)
	}
	if got := PadOrTrim("x", 0); got != "" {
		t.Errorf("max=0 = %q, want empty", got)
	}
}

func TestPadOrTrimPreservesANSI(t *testing.T) {
	styled := "\033[32mok\033[0m"
	if got := PadOrTrim(styled, 6); got != styled+"    " {
		t.Errorf("pad styled = %q", got)
	}
	if got := PadOrTrim(styled, 1); VisibleWidth(got) != 1 || !strings.Contains(got, "o") {
		t.Errorf("trim styled = %q, want one cell keeping the character", got)
	}
}

func TestPadOrTrimHonorsBudgetsBelow8(t *testing.T) {
	for _, w := range []int{1, 2, 3, 4, 7} {
		if got := PadOrTrim(strings.Repeat("x", 30), w); VisibleWidth(got) != w {
			t.Errorf("PadOrTrim width=%d: got width %d (%q)", w, VisibleWidth(got), got)
		}
	}
}

func TestTruncateLeftMaxOneIsEllipsis(t *testing.T) {
	if got := TruncateLeft("abcdef", 1); got != "…" {
		t.Errorf("TruncateLeft max=1 = %q, want %q", got, "…")
	}
}

// --- item 90 exact-budget pins ---

// wideFixtures90 is the item 90 fixture set: classes whose cut can land
// 1 budget cell before a 2-cell grapheme (the undershoot trigger), plus
// control classes that must stay exact without a pad (ASCII/combining).
var wideFixtures90 = map[string]string{
	"ascii":     "TELEGRAM- @DEMO_TEST_LINES_652_8000000.txt a very long ascii name over budget",
	"emoji":     "Obsidian Ulps Free Bonus🪻.txt plus filler text so this name overruns the cell budget",
	"zwj":       "fam 👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦.txt",
	"combining": "café-décor-notes-extremely-long-combining-marks-fixture-file-name-overruns.txt",
	"cjk":       "cjk 漢字テスト名前テスト名前テスト名前テスト名前.txt",
	"styled":    "\x1b[38;2;255;100;100m" + "cjk 漢字テスト名前テスト名前テスト名前テスト名前.txt" + "\x1b[0m",
}

// TestTruncateToBudgetExactBudget: the primitive's own invariant — every cut
// measures EXACTLY budget cells (item 90). Sweep includes the edge table
// (budget 0/negative, budget 1 = ellipsis only, budget 2, no-cut == budget).
func TestTruncateToBudgetExactBudget(t *testing.T) {
	if got := TruncateToBudget("abc", 0, ""); got != "" {
		t.Errorf("budget 0 = %q, want empty", got)
	}
	if got := TruncateToBudget("abc", -2, ""); got != "" {
		t.Errorf("budget<0 = %q, want empty", got)
	}
	if got := TruncateToBudget("abc", 3, ""); got != "abc" {
		t.Errorf("no-cut == budget must pass through: %q", got)
	}
	if got := TruncateToBudget("abcdef", 5, ""); got != "abcd…" {
		t.Errorf("boundary-exact ASCII cut = %q, want %q", got, "abcd…")
	}
	if got := TruncateToBudget("cjk 漢字テスト名前テスト名前テスト名前テスト名前.txt", 1, ""); got != "…" {
		t.Errorf("budget 1 = %q, want the lone ellipsis", got)
	}
	for class, in := range wideFixtures90 {
		w := VisibleWidth(in)
		for b := 1; b <= w+2; b++ {
			got := TruncateToBudget(in, b, "")
			wantW := b
			if w <= b {
				wantW = w // no-cut passthrough
			}
			if gotW := VisibleWidth(got); gotW != wantW {
				t.Errorf("class=%s budget=%d measures %d cells, want exactly %d: %q", class, b, gotW, wantW, got)
			}
		}
	}
	// Styled: the reset mid keeps pad + ellipsis unstyled, reset-before-
	// ellipsis ordering preserved — between the LAST reset and the marker
	// only (unstyled, zero-width-counting) pad spaces may appear.
	styled := wideFixtures90["styled"]
	got := TruncateToBudget(styled, 46, "\x1b[0m")
	resetIdx := strings.LastIndex(got, "\x1b[0m")
	if resetIdx < 0 {
		t.Fatalf("styled cut lost the reset: %q", got)
	}
	tail := got[resetIdx+len("\x1b[0m"):]
	if !strings.HasSuffix(tail, "…") || strings.TrimSpace(tail) != "…" {
		t.Errorf("between the reset and the ellipsis only pad spaces are allowed: %q (tail %q)", got, tail)
	}
	if gotW := VisibleWidth(got); gotW != 46 {
		t.Errorf("styled cut measures %d, want 46: %q", gotW, got)
	}
}

// TestTruncateLeftExactBudget (item 90 B4): the LEFT cut undershoots the same
// way — TruncateLeft's inner clamp can stop 1 cell early before a 2-cell
// grapheme, composing "…"+tail at max-1 cells. RED at the pre-fix tip
// (probe: 25×U+20000 at max=10 measures 9); GREEN once TruncateLeft pads the
// kept tail up to max-1.
func TestTruncateLeftExactBudget(t *testing.T) {
	cjk := strings.Repeat("𠀋", 25) // 25 two-cell runes, 50 cells
	for max := 1; max <= 52; max++ {
		got := TruncateLeft(cjk, max)
		wantW := max
		if 50 <= max {
			wantW = 50 // no-cut passthrough
		}
		if gotW := VisibleWidth(got); gotW != wantW {
			t.Errorf("left cut max=%d measures %d cells, want exactly %d: %q", max, gotW, wantW, got)
		}
	}
}

// TestPadOrTrimExactBudget (item 90): PadOrTrim's trim arm composes the same
// undershoot (ansi.Truncate stops 1 cell early before a 2-cell grapheme).
// RED at the pre-fix tip; GREEN once the trim arm pads the remainder.
// Contract: pad OR trim to EXACTLY budget (pad arm when width < budget), so
// the sweep expectation is always exactly b.
func TestPadOrTrimExactBudget(t *testing.T) {
	for class, in := range wideFixtures90 {
		w := VisibleWidth(in)
		for b := 1; b <= w+2; b++ {
			if gotW := VisibleWidth(PadOrTrim(in, b)); gotW != b {
				t.Errorf("PadOrTrim class=%s budget=%d measures %d cells, want exactly %d", class, b, gotW, b)
			}
		}
	}
}
