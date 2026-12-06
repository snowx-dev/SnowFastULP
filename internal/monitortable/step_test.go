package monitortable

import (
	"regexp"
	"strings"
	"testing"
)

func TestSetStepRendersBesidePct(t *testing.T) {
	tbl := New()
	i := tbl.Start(2, 2048) // RUNNING row
	tbl.SetPct(i, 0.61)
	tbl.SetStep(i, "deduping")
	joined := strings.Join(tbl.Render(10, 120), "\n")
	if !strings.Contains(joined, "61.0% (deduping)") {
		t.Fatalf("RUNNING row must render pct with step label:\n%s", joined)
	}
	// step on a fresh RUNNING row without any SetPct: label renders with the zero pct
	j := tbl.Start(1, 512)
	tbl.SetStep(j, "extracting")
	if joined = strings.Join(tbl.Render(10, 120), "\n"); !strings.Contains(joined, "0.0% (extracting)") {
		t.Fatalf("step label must render beside a zero pct:\n%s", joined)
	}
}

func TestSetStepNoopAfterFinish(t *testing.T) {
	tbl := New()
	i := tbl.Start(1, 512)
	tbl.Finish(i, 1, 512, 3, 1, 0)
	tbl.SetStep(i, "deduping") // must be a no-op on a DONE row
	tbl.SetPct(i, 0.9)         // must not resurrect a pct
	joined := strings.Join(tbl.Render(10, 120), "\n")
	if regexp.MustCompile(`\d+\.\d%`).MatchString(joined) {
		t.Fatalf("DONE row must render the per-counter cell, never a live pct/step:\n%s", joined)
	}
	// The DONE cell is 3 physical lines, one per counter, space before
	// each paren.
	for _, want := range []string{"U:3 (75%)", "D:1 (25%)", "R:0 (0%)"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("DONE row data missing %q:\n%s", want, joined)
		}
	}
}

func TestSetStepNoopOutOfRangeAndClears(t *testing.T) {
	tbl := New()
	tbl.SetStep(5, "deduping") // no rows: no panic, no-op
	tbl.SetStep(-1, "deduping")
	i := tbl.Start(1, 512)
	tbl.SetStep(i, "checking-history")
	if !strings.Contains(strings.Join(tbl.Render(10, 120), "\n"), "checking-history") {
		t.Fatal("step label missing before clear")
	}
	tbl.SetStep(i, "")
	if joined := strings.Join(tbl.Render(10, 120), "\n"); strings.Contains(joined, "checking-history") {
		t.Fatalf("empty step must clear the label:\n%s", joined)
	}
}
