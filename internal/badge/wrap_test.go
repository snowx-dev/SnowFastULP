package badge

// Round 11 wrap pins (2026-11-26): overflow detection, the wrapped-line
// geometry per variant, the frame-height growth, and the truncation clamp.

import (
	"strings"
	"testing"
)

// bigBullet is the user's example: a billions-scale counter whose grey tail
// cannot fit the 700 value column → must wrap.
func bigBullet() Bullet {
	return Bullet{Num: "2,802,595,065", Pct: "60.0%", Text: "in library"}
}

// TestRowOverflowWraps: a row whose rendered value exceeds the value-column
// budget renders multiline (the grey tail on the next line); a row that
// fits renders EXACTLY the legacy single-line bytes.
func TestRowOverflowWraps(t *testing.T) {
	if availW() != 386 {
		t.Fatalf("availW %d, want box right edge − wrapPad = 386 (locked with W=700)", availW())
	}
	if n := len(bulletLines(Bullet{Num: "128,429", Pct: "5.3%", Text: "run dupes"})); n != 1 {
		t.Fatalf("a realistic 7-digit bullet must stay single line, got %d lines", n)
	}
	// Overflow → 2 lines: the counter (num + share) stays on line 1, only
	// the grey text wraps.
	lines := bulletLines(bigBullet())
	if len(lines) != 2 {
		t.Fatalf("big counter: %d lines, want 2", len(lines))
	}
	if got := lines[0].Segs[0].Text; got != "2,802,595,065" || lines[0].Segs[1].Text != " (60.0%) in" {
		t.Errorf("line 1 = %q + %q, want the counter + share + fitting words", got, lines[0].Segs[1].Text)
	}
	if lines[1].Segs[0].Text != "library" || lines[1].Segs[0].Size != mutFont || lines[1].Segs[0].Color != mutSt.color {
		t.Errorf("line 2 = %v, want the grey tail continuation", lines[1].Segs)
	}
	// Byte-stability: a fitting row renders byte-identical to detection
	// being off.
	fit := Data{Tool: "sfu", OK: true, Slug: "s", Rows: []Row{
		{Label: "Removed", Bullets: []Bullet{{Num: "128,429", Pct: "5.3%", Text: "run dupes"}}}}}
	defer func(m string) { wrapMode = m }(wrapMode)
	wrapMode = "A"
	a := string(Render(fit))
	wrapMode = "single"
	b := string(Render(fit))
	if a != b {
		t.Error("a fitting row must be byte-identical to the legacy single-line render")
	}
}

// TestWrapIndentVariants: the wrapped lines' x per variant — A flush with
// the number column, B the wrapIndent child indent, C under the grey tail's
// own line-1 start column. A/B remain as probe geometry; C is the round-13
// LOCKED default (the user's pick, hardened for big numbers).
func TestWrapIndentVariants(t *testing.T) {
	defer func(m string) { wrapMode = m }(wrapMode)
	// Variant C's column: the grey tail's own line-1 start (right after
	// the counter), per-part rounding. A realistic billions counter stays
	// unclamped (tail start < cAnchorX) and reads as C.
	startX := valueX + monoW("2,802,595,065", rowFont) + monoW(" ", mutFont)
	for _, tc := range []struct {
		mode string
		want int
	}{
		{"A", valueX},
		{"B", valueX + wrapIndent},
		{"C", startX},
	} {
		wrapMode = tc.mode
		linesV := bulletLines(bigBullet())
		if len(linesV) != 2 || linesV[1].X != tc.want {
			t.Errorf("variant %s: line 2 x = %d, want %d", tc.mode, linesV[1].X, tc.want)
		}
	}
}

// TestWrapCClampMonster: variant C's big-number hardening — a counter one
// magnitude past the user's stress (16+ digits) pushes the grey tail's
// line-1 start past cAnchorX; the anchor clamps left so the wrap column
// keeps ~8 muted chars, line 1 never pastes ink past the budget (the share
// clamps, the number stays whole), and the tail still fits.
func TestWrapCClampMonster(t *testing.T) {
	defer func(m string) { wrapMode = m }(wrapMode)
	wrapMode = "C"
	lines := bulletLines(Bullet{Num: "12,345,678,901,234,567", Pct: "60.0%", Text: "in library"})
	if lines[1].X != cAnchorX() {
		t.Errorf("monster bullet: line 2 x = %d, want the clamped anchor %d", lines[1].X, cAnchorX())
	}
	w1 := 0
	for _, sv := range lines[0].Segs {
		w1 += monoW(unescape(sv.Text), sv.Size)
	}
	if valueX+w1 > valueX+availW() {
		t.Errorf("monster bullet line 1 runs past the value budget (%d > %d)", valueX+w1, valueX+availW())
	}
	if got := lineTexts(lines); !strings.Contains(strings.Join(got, "|"), "12,345,678,901,234,567") {
		t.Errorf("monster counter must stay whole: %q", got)
	}
}

// TestWrappedBulletGrowsFrameH: the frame height grows by EXACTLY the
// wrapped line count × rowH (+ inter-line gaps) — the round-9 rhythm math
// is line-slot based, so wrap only adds slots.
func TestWrappedBulletGrowsFrameH(t *testing.T) {
	single := frameHof([]Row{{Label: "Removed", Bullets: []Bullet{{Num: "128,429", Pct: "5.3%", Text: "run dupes"}}}})
	wrapped := frameHof([]Row{{Label: "Removed", Bullets: []Bullet{bigBullet()}}})
	if wrapped-single != rowH+bulletGap {
		t.Errorf("wrapped bullet grew frameH by %d, want exactly rowH+bulletGap = %d", wrapped-single, rowH+bulletGap)
	}
}

func frameHof(rows []Row) int {
	h := boxPadTop + hdrFontH + hdrGap
	for i, r := range rows {
		if i > 0 {
			h += rowGap
		}
		h += rowHeight(r)
	}
	return h + boxPadBot + 2*frameBorder
}

// TestWrapTruncationClamp: degenerate content (a tail that cannot fit even
// maxExtraLines lines) clamps: at most 1+maxExtraLines lines, the last
// ending with an ellipsis. Never overlap, never fail.
func TestWrapTruncationClamp(t *testing.T) {
	long := strings.Repeat("word ", 60)
	lines := bulletLines(Bullet{Num: "2,802,595,065", Pct: "60.0%", Text: long})
	if len(lines) != 1+maxExtraLines {
		t.Fatalf("%d lines, want 1+maxExtraLines = %d", len(lines), 1+maxExtraLines)
	}
	last := lines[len(lines)-1].Segs
	if !strings.HasSuffix(last[len(last)-1].Text, "…") {
		t.Errorf("last line %q must end with the truncation ellipsis", last[len(last)-1].Text)
	}
}

// TestSegRowWrap: a plain segs row (label + styled segs) overflows the same
// way — the tail segs wrap with their styles preserved.
func TestSegRowWrap(t *testing.T) {
	r := Row{Label: "Input", Segs: []Seg{
		{Text: "37", Kind: "cnt"},
		{Text: " archives · " + strings.Repeat("nested ", 12) + "deep", Kind: "mut"},
	}}
	lines, glow := segRowLines(r)
	if lines == nil {
		t.Fatal("overflowing segs row must wrap")
	}
	if glow {
		t.Error("no ok seg → no glow")
	}
	// Round 13: the default variant is C — line 2 anchors under the grey
	// tail's line-1 start (the " archives" mut seg's own x).
	if len(lines) < 2 || lines[1].X != valueX+monoW("37", rowFont) {
		t.Errorf("line 2 x = %d, want the mut-tail's line-1 start (variant C)", lines[1].X)
	}
	// A fitting row → nil (legacy path, byte-stable).
	fit := Row{Label: "Input", Segs: []Seg{{Text: "37", Kind: "cnt"}, {Text: " archives", Kind: "mut"}}}
	if l2, _ := segRowLines(fit); l2 != nil {
		t.Error("fitting segs row must not wrap")
	}
}
