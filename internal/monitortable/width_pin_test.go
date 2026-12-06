package monitortable

// Worst-case-width pins for the comma'd multiline recap (item 32, 2026-12-03):
// 7-digit counters must render their full comma'd value wherever the bare
// value rendered today, the physical-line split must not move when commas
// widen the data column, and a squeezed column must degrade the COMMAS before
// the value — never the value itself (no mid-value ellipsis where the bare
// count still fit).

import (
	"strings"
	"testing"
)

// commaWorstRow returns a table with one DONE row whose U counter is the
// 7-digit worst case (D/R sub-threshold, so the pin isolates the widened U
// cell); status and counters mirror the plain-recap fixtures.
func commaWorstRow() *Table {
	tbl := New()
	i := tbl.Start(3, 128)
	tbl.Finish(i, 3, 128, 1234567, 0, 0)
	return tbl
}

// The comma'd recap renders its full value unbounded, at the design budget
// (66) and on wide viewports — on every DONE arm (plain, FAILED-with-data,
// warn) — and never degrades to "U:…" where the count fits.
func TestWorstCaseWidthKeepsFullCommaCounts(t *testing.T) {
	tbl := commaWorstRow()
	for _, tc := range []struct {
		name  string
		width int
		want  string
	}{
		{"unbounded", 0, "U:1,234,567 (100%)"},
		{"design budget", 66, "U:1,234,567"},
		{"wide", 100, "U:1,234,567 (100%)"},
	} {
		joined := strings.Join(tbl.Render(10, tc.width), "\n")
		if !strings.Contains(joined, tc.want) {
			t.Errorf("%s (w=%d): missing %q:\n%s", tc.name, tc.width, tc.want, joined)
		}
		if strings.Contains(joined, "U:…") {
			t.Errorf("%s (w=%d): count degraded to an ellipsis:\n%s", tc.name, tc.width, joined)
		}
	}

	fail := New()
	j := fail.Start(3, 128)
	fail.Fail(j, 3, 128, 1234567, 0, 0, "partial parse")
	joined := strings.Join(fail.Render(10, 100), "\n")
	if !strings.Contains(joined, "U:1,234,567 (100%)") || strings.Contains(joined, "U:…") {
		t.Errorf("FAILED-with-data arm: comma'd recap lost:\n%s", joined)
	}

	warn := New()
	k := warn.Start(3, 128)
	warn.Finish(k, 3, 128, 1234567, 0, 0)
	warn.SetWarn(k, "top-level archive issue")
	joined = strings.Join(warn.Render(10, 100), "\n")
	if !strings.Contains(joined, "U:1,234,567 (100%)") || strings.Contains(joined, "U:…") {
		t.Errorf("warn DONE arm: comma'd recap lost:\n%s", joined)
	}
}

// Commas widen the data column but must not move the physical-line split:
// every maxLines/maxRows budget renders the SAME line count for a comma'd
// 7-digit table as for its sub-threshold twin of identical row shape.
func TestCommaWidthDoesNotMoveLineSplit(t *testing.T) {
	build := func(u, d, r int64) *Table {
		tbl := New()
		for k := 0; k < 3; k++ {
			i := tbl.Start(3, 128)
			tbl.Finish(i, 3, 128, u, d, r)
		}
		return tbl
	}
	wide, small := build(1234567, 0, 0), build(123, 45, 6)
	// Uncapped: header + rule + 3 rows x 3 lines + 2 inter-row rules = 13.
	if got := len(wide.RenderStyledMaxLines(10, 0, 80, Styles{})); got != 13 {
		t.Fatalf("uncapped comma'd table renders %d lines, want 13", got)
	}
	for ml := 1; ml <= 15; ml++ {
		wl := len(wide.RenderStyledMaxLines(10, ml, 80, Styles{}))
		sl := len(small.RenderStyledMaxLines(10, ml, 80, Styles{}))
		if wl != sl {
			t.Fatalf("maxLines %d: comma'd table renders %d lines, bare twin %d", ml, wl, sl)
		}
	}
	for mr := 1; mr <= 10; mr++ {
		wl := len(wide.RenderStyledMaxLines(mr, 0, 80, Styles{}))
		sl := len(small.RenderStyledMaxLines(mr, 0, 80, Styles{}))
		if wl != sl {
			t.Fatalf("maxRows %d: comma'd table renders %d lines, bare twin %d", mr, wl, sl)
		}
	}
}

// Squeezed-column degradation order: from width 51 up (where the bare 7-digit
// count fit before commas), the recap keeps the FULL value — comma'd where it
// fits, bare otherwise — and never mid-value "U:…". Widths ≤ 50 already
// ellipsized the bare count at base, so they stay out of the sweep.
func TestSqueezedColumnDegradesCommasBeforeValues(t *testing.T) {
	tbl := commaWorstRow()
	for w := 51; w <= 100; w++ {
		joined := strings.Join(tbl.Render(10, w)[2:], "\n")
		if strings.Contains(joined, "U:…") {
			t.Errorf("width %d: count degraded to an ellipsis where the bare value fit:\n%s", w, joined)
		}
		if !strings.Contains(joined, "U:1,234,567") && !strings.Contains(joined, "U:1234567") {
			t.Errorf("width %d: full value absent (comma'd or bare fallback):\n%s", w, joined)
		}
	}
}
