package badge

// Round 13 review-lane A pins (2026-11-26): the geometry-hardening fixes —
// a bare " · " separator never renders at a line start (A2b), a LATER
// counter group never shatters mid-number (A2), clampToW drops a piece
// narrower than even the ellipsis (A1), and wrapped depth folds against
// the canvas bottom instead of clipping the frame/library box (A3).

import (
	"fmt"
	"strings"
	"testing"
)

// laneASepRow: the A2b repro — line 1's break lands ON the " · " seg
// (c1's tail fills within the separator's width of the budget).
func laneASepRow() Row {
	return Row{Label: "Secrets", Segs: []Seg{
		{Text: "1,204,881,913", Kind: "cnt"}, {Text: " files1234567", Kind: "mut"},
		{Text: " · ", Kind: "mut"}, {Text: "88,412,003", Kind: "cnt"}, {Text: " tdata", Kind: "mut"},
	}}
}

// TestWrapSepAtLineStart: the separator at a line start drops (it glues
// forward, never backward) — the wrapped line starts clean with no leading
// "·" glyph, no double space, and the counter stays whole (A2b).
func TestWrapSepAtLineStart(t *testing.T) {
	lines, _ := segRowLines(laneASepRow())
	got := lineTexts(lines)
	if len(got) != 2 || got[0] != "1,204,881,913 files1234567" || got[1] != "88,412,003 tdata" {
		t.Fatalf("lines = %q, want the separator dropped at the break", got)
	}
	if strings.Contains(got[1], "·") {
		t.Errorf("wrapped line starts with the separator: %q", got[1])
	}
	if strings.Contains(got[1], "  ") {
		t.Errorf("wrapped line carries a double space: %q", got[1])
	}
}

// TestWrapSecondCounterNeverShatters: a 3-counter flow whose first break
// lands on the first counter — the SECOND group's counter clamps whole to
// the line cap (never splitFit mid-number), and a separator mid-line glues
// with a single space (A2 + the glue fix).
func TestWrapSecondCounterNeverShatters(t *testing.T) {
	r := Row{Label: "Row", Segs: []Seg{
		{Text: "1,204,881,913", Kind: "cnt"}, {Text: " aaaa", Kind: "mut"},
		{Text: " · ", Kind: "mut"},
		{Text: "12,345,678,901,234,567", Kind: "cnt"}, {Text: " bbbb", Kind: "mut"},
		{Text: " · ", Kind: "mut"},
		{Text: "99,111,222", Kind: "cnt"}, {Text: " cccc", Kind: "mut"},
	}}
	got := lineTexts(mustWrap(t, r))
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "12,345,678,901,234,567") {
		t.Errorf("second counter group shattered: %q", got)
	}
	if strings.Contains(joined, "  ") {
		t.Errorf("double space in the flow: %q", got)
	}
}

// mustWrap returns segRowLines' lines, failing when the row does not wrap.
func mustWrap(t *testing.T, r Row) []lineV {
	t.Helper()
	lines, _ := segRowLines(r)
	if lines == nil {
		t.Fatalf("row %q must wrap", r.Label)
	}
	return lines
}

// TestClampToWDropsBelowEllipsis: a cap narrower than even the ellipsis
// returns "" — the caller drops the piece, never renders stray ink past
// the budget (A1). The share-clamp path: a 24-char counter leaves < 14px
// for the share; the share drops and line 1 stays inside the budget.
func TestClampToWDropsBelowEllipsis(t *testing.T) {
	if got := clampToW(" (60.0%)", 23, 13); got != "" {
		t.Fatalf("clampToW below the ellipsis = %q, want \"\"", got)
	}
	lines := bulletLines(Bullet{Num: "12,345,678,901,234,567,890", Pct: "60.0%", Text: "in library"})
	w1 := 0
	for _, sv := range lines[0].Segs {
		w1 += monoW(unescape(sv.Text), sv.Size)
	}
	if valueX+w1 > valueX+availW() {
		t.Errorf("line 1 right edge %d past the budget %d", valueX+w1, valueX+availW())
	}
}

// TestCanvasGrowsInsteadOfFolding: the round-13 A3 clamp is superseded for
// shapes within the round-19 adaptive cap — the former round-13 pathological
// worst (7 plain rows + lib, bottom 588 > the base threshold 579) GROWS the
// canvas to H 930 (PNG 980x1302) and renders the QR at clearance 10, with no
// fold. Byte-shape: light shapes keep H=920 (viewBox 920).
func TestCanvasGrowsInsteadOfFolding(t *testing.T) {
	var rows []Row
	for i := 0; i < 7; i++ {
		rows = append(rows, Row{Label: "X", Segs: []Seg{{Text: "1", Kind: "cnt"}}})
	}
	d := Data{Tool: "sfs", OK: true, Slug: "s", Rows: rows, Library: &Library{Value: "1", Mut: "lines"},
		QR: &QR{Files: []string{"/tmp/in/a.txt"}}}
	bottom := contentBottom(rows, true)
	H := fitCanvasH(bottom)
	if H != 930 { // bottom 588 + 341 = 929 → round up 930
		t.Fatalf("fitCanvasH(%d) = %d, want 930", bottom, H)
	}
	out := string(Render(d))
	frH, ok := firstInt(out, `<rect x="46" y="60" width="608" height="(\d+)"`)
	if !ok {
		t.Fatal("frame rect not found")
	}
	libBottom := frameTop + frH + libGap + libFrameH
	if libBottom != bottom {
		t.Errorf("rendered libBottom %d, want the unfolded %d (the canvas must grow, not fold)", libBottom, bottom)
	}
	if !strings.Contains(out, fmt.Sprintf(`viewBox="0 0 %d %d"`, canvasW, H)) {
		t.Errorf("grown shape must carry the adaptive viewBox height %d", H)
	}
	// The collision rule on the ACTUAL geometry: libBottom 588 clears
	// qrTopAt(930) 598 by 10 ≥ qrMarginMin — the QR renders.
	if c := qrTopAt(H) - libBottom; c != 10 {
		t.Errorf("grown clearance %d, want 10 (qrTop %d)", c, qrTopAt(H))
	}
	if !strings.Contains(out, `fill="#f3f5f2"`) {
		t.Error("the grown shape must render the QR (that is what the growth is for)")
	}
}

// TestCanvasFoldBeyondCap: the round-13 A3 fold survives as the safety net
// BEYOND the adaptive cap — a shape whose unfolded content still collides on
// the max canvas folds (trailing ellipsis) so the frame + library never run
// past the inner card bottom, and the QR collision invariant holds on the
// render's actual geometry (omits when it cannot clear).
func TestCanvasFoldBeyondCap(t *testing.T) {
	var rows []Row
	for i := 0; i < maxRows; i++ {
		rows = append(rows, Row{Label: "Search", Segs: []Seg{{Text: longQuery, Kind: "plain"}}})
	}
	d := Data{Tool: "sfs", OK: true, Slug: "s", Rows: rows, Library: &Library{Value: "1", Mut: "lines"},
		QR: &QR{Files: []string{"/tmp/in/a.txt"}}}
	bottom := contentBottom(rows, true)
	H := fitCanvasH(bottom)
	if H != canvasHMax {
		t.Fatalf("fitCanvasH(%d) = %d, want the cap %d", bottom, H, canvasHMax)
	}
	out := string(Render(d))
	frH, ok := firstInt(out, `<rect x="46" y="60" width="608" height="(\d+)"`)
	if !ok {
		t.Fatal("frame rect not found")
	}
	libBottom := frameTop + frH + libGap + libFrameH
	if libBottom > canvasHMax-borderInset {
		t.Errorf("library bottom %d runs past the inner card bottom %d", libBottom, canvasHMax-borderInset)
	}
	if libBottom >= bottom {
		t.Errorf("rowsH %d unfolded — the fold clamp did not fire beyond the cap (bottom %d)", libBottom, bottom)
	}
	if !strings.Contains(out, "…</tspan>") {
		t.Error("the beyond-cap clamp must fold with a trailing ellipsis")
	}
	// The collision rule on the ACTUAL geometry.
	if libBottom+qrMarginMin <= qrTopAt(H) {
		t.Errorf("libBottom %d clears qrTop %d — this shape should not need the safety net", libBottom, qrTopAt(H))
	} else if strings.Contains(out, `fill="#f3f5f2"`) {
		t.Error("QR renders although the clamped content collides with its slot")
	}
}
