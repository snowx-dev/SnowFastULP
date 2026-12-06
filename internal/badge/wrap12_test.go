package badge

// Round 12 wrap pins (2026-11-26, user: "all-rows multiline readiness" for
// sfl Unique/Secrets/Removed/Input and sfs Search query): the plain-segs
// engine's per-row-kind behavior — same rule as round 11's bullets (value
// on line 1, tails wrap, ellipsis clamp, fitting rows byte-stable), the
// query breaks anywhere (a pattern, not prose), a bare " · " separator
// never strands at a line end, and wrapped lines start clean (no leading
// glue space).

import (
	"strings"
	"testing"
)

func lineTexts(lines []lineV) []string {
	var out []string
	for _, l := range lines {
		var parts []string
		for _, sv := range l.Segs {
			parts = append(parts, unescape(sv.Text))
		}
		out = append(out, strings.Join(parts, ""))
	}
	return out
}

// secretsRow is the sfl Secrets stress shape: 10-digit files + tdata counts.
func secretsRow() Row {
	return Row{Label: "Secrets", Segs: []Seg{
		{Text: "1,204,881,913", Kind: "cnt"}, {Text: " files", Kind: "mut"},
		{Text: " · ", Kind: "mut"},
		{Text: "88,412,003", Kind: "cnt"}, {Text: " tdata", Kind: "mut"},
	}}
}

// TestWrapSecretsRow: the second counter+tail wraps together; no stranded
// separator, no double space, the first counter stays on line 1. Round 13:
// the default variant is C — line 2 anchors under the grey tail's line-1
// start, CLAMPED left by the counter-integrity floor until the whole
// "88,412,003 tdata" group fits the wrap column (a colored counter never
// breaks mid-number).
func TestWrapSecretsRow(t *testing.T) {
	lines, glow := segRowLines(secretsRow())
	if glow {
		t.Error("no ok seg → no glow")
	}
	got := lineTexts(lines)
	if len(got) != 2 || got[0] != "1,204,881,913 files" || got[1] != "88,412,003 tdata" {
		t.Fatalf("Secrets lines = %q, want [1,204,881,913 files 88,412,003 tdata]", got)
	}
	if strings.Contains(got[0], "·") {
		t.Error("line 1 must not end with a stranded · separator")
	}
	wantX := valueX + availW() - (monoW("88,412,003", rowFont) + monoW(" tdata", mutFont))
	if len(lines) != 2 || lines[1].X != wantX {
		t.Errorf("line 2 x = %d, want the group-floored C anchor %d (counter whole)", lines[1].X, wantX)
	}
}

// TestWrapUniquePct: a Unique value too wide for its share wraps the muted
// pct to line 2, trimmed (no leading glue space).
func TestWrapUniquePct(t *testing.T) {
	r := Row{Label: "Unique", Segs: []Seg{
		{Text: "123,456,789,012,345", Kind: "cnt"}, {Text: " (60.0%)", Kind: "mut"},
	}}
	lines, _ := segRowLines(r)
	got := lineTexts(lines)
	if len(got) != 2 || got[0] != "123,456,789,012,345" || got[1] != "(60.0%)" {
		t.Fatalf("Unique lines = %q, want [123,456,789,012,345 (60.0%%)]", got)
	}
	if strings.HasPrefix(got[1], " ") {
		t.Error("wrapped line must start clean (no leading glue space)")
	}
}

// TestWrapSflInputTail: the nested-archive tail wraps whole; line 2 starts
// clean.
func TestWrapSflInputTail(t *testing.T) {
	r := Row{Label: "Input", Segs: []Seg{
		{Text: "128,429", Kind: "cnt"}, {Text: " archives", Kind: "mut"},
		{Text: " · ", Kind: "mut"}, {Text: "12,481", Kind: "cnt"}, {Text: " nested", Kind: "mut"},
	}}
	lines, _ := segRowLines(r)
	got := lineTexts(lines)
	if len(got) != 2 || got[1] != "nested" || strings.HasPrefix(got[1], " ") {
		t.Fatalf("Input lines = %q, want line 2 = 'nested' (clean start)", got)
	}
}

// TestWrapQueryBreaksAnywhere: the sfs Search query (plain kind) wraps
// itself across the 1+maxExtraLines budget, breaking anywhere (a pattern,
// not prose): line 1 non-empty, the joined lines reproduce the pattern
// verbatim while it fits the budget, every line stays within cap.
func TestWrapQueryBreaksAnywhere(t *testing.T) {
	q := longQuery
	r := Row{Label: "Search", Segs: []Seg{{Text: q, Kind: "plain"}}}
	lines, _ := segRowLines(r)
	if len(lines) < 2 {
		t.Fatalf("long query must wrap, got %d lines", len(lines))
	}
	if lines[0].X != valueX {
		t.Errorf("line 1 x = %d, want valueX", lines[0].X)
	}
	got := lineTexts(lines)
	joined := strings.Join(got, "")
	if joined != q {
		t.Errorf("query fragments %q do not reassemble the pattern %q", got, q)
	}
	cap := availW()
	for i, l := range lines {
		w := 0
		for _, sv := range l.Segs {
			w += monoW(unescape(sv.Text), sv.Size)
		}
		if w > cap {
			t.Errorf("line %d width %d > cap %d", i+1, w, cap)
		}
	}
	// Degenerate: a pattern wider than the whole budget clamps at
	// 1+maxExtraLines with a trailing ellipsis.
	lines, _ = segRowLines(Row{Label: "Search", Segs: []Seg{{Text: strings.Repeat("x", 200), Kind: "plain"}}})
	if len(lines) != 1+maxExtraLines {
		t.Fatalf("%d lines, want 1+maxExtraLines = %d", len(lines), 1+maxExtraLines)
	}
	last := lineTexts(lines)[len(lines)-1]
	if !strings.HasSuffix(last, "…") {
		t.Errorf("last line %q must end with the truncation ellipsis", last)
	}
}

// TestColoredCounterNeverBreaks: an oversized colored counter clamps in
// place with an ellipsis — a counter never breaks across lines.
func TestColoredCounterNeverBreaks(t *testing.T) {
	r := Row{Label: "Hits", Segs: []Seg{{Text: strings.Repeat("9", 30), Kind: "cnt"}}}
	lines, _ := segRowLines(r)
	got := lineTexts(lines)
	if len(got) != 1 || !strings.HasSuffix(got[0], "…") {
		t.Fatalf("oversized colored counter = %q, want one clamped line ending …", got)
	}
}

// TestRowHeightCountsWrappedPlainLines: rowHeight grows with wrapped plain
// lines exactly like round 11's bullets (rowH + bulletGap per extra line).
func TestRowHeightCountsWrappedPlainLines(t *testing.T) {
	if h := rowHeight(secretsRow()); h != 2*rowH+bulletGap {
		t.Errorf("Secrets rowHeight %d, want 2 lines = %d", h, 2*rowH+bulletGap)
	}
	q := Row{Label: "Search", Segs: []Seg{{Text: longQuery, Kind: "plain"}}}
	if h := rowHeight(q); h != 3*rowH+2*bulletGap {
		t.Errorf("query rowHeight %d, want 3 lines = %d", h, 3*rowH+2*bulletGap)
	}
}

// TestNoInkPastFrameEdge: the round-12 clip pin — every realistic/stress
// shape renders with ZERO solid ink past the value budget (646) into the
// frame's right stroke (651). Skips without a rasterizer like the other
// rasterized pins.
func TestNoInkPastFrameEdge(t *testing.T) {
	scale := float64(outW) / float64(canvasW)
	for _, sh := range auditMatrix() {
		img, _ := rasterizeData(t, sh.d)
		bands := rowsBand(sh.d.Rows)
		for i, r := range sh.d.Rows {
			maxX, ok := inkMaxX(img, scale, bands[i][0]+6, bands[i][1]-6, 651)
			if ok && maxX > 650 {
				t.Errorf("%s row %s: solid ink at x=%d past the 646 budget (650 limit)", sh.name, r.Label, maxX)
			}
		}
	}
}
