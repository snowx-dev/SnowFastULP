package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The Badge row is the ONE footer that must show the badge's FULL path: a
// bare/relative -badge target resolves under the CWD, where the sibling
// footers' pathdisp.ForDisplay CWD-relative shortening collapses the row to
// the bare file name (owner ask, 2026-12-02). Pins the -monitor session exit
// summary and the one-shot footer helper (the one-shot summary composes
// inside run() with no unit seam; TestBadgeBareDefaultsToCWD exercises it
// end-to-end but green-by-skips on rasterizer-less boxes — Scrutizer fold,
// 2026-12-02: this pin keeps the one-shot surface gated everywhere).

func TestBadgeFooterShowsFullPathOneShotFooter(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	rel := "badge-sfl-20261202_mn78op.png"
	want := filepath.Join(dir, rel)
	out := strings.Join(renderSflBadgeFooter([]string{rel}, sflByteStyle, sflMutedStyle), "\n")
	// A long temp CWD wraps the row on '/'; a newline plus the next row's
	// leading inset is the only break artifact, so flatten with it (same
	// fallback as TestBadgeBareDefaultsToCWD).
	if !strings.Contains(out, want) && !strings.Contains(newlinePadRe.ReplaceAllString(out, ""), want) {
		t.Fatalf("one-shot Badge footer must name the badge's full path %q:\n%s", want, out)
	}
}

func TestBadgeFooterShowsFullPathMonitorExitSummary(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	rel := "badge-sfl-20261202_ij56kl.png"
	want := filepath.Join(dir, rel)
	var totals monitorTotals
	totals.addRun("logs.zip", 12, 45, 6, envStats{}, cookieStats{})
	var lines []string
	for _, ln := range totals.summaryLines(95*time.Second, 80, 1, rel, "") {
		lines = append(lines, monitorANSIRe.ReplaceAllString(ln, ""))
	}
	out := strings.Join(lines, "\n")
	// A long temp CWD wraps the row on '/'; a newline plus the next row's
	// leading inset is the only break artifact, so flatten with it — the
	// join then reproduces the path exactly.
	if !strings.Contains(out, want) && !strings.Contains(newlinePadRe.ReplaceAllString(out, ""), want) {
		t.Fatalf("monitor exit summary must name the badge's full path %q:\n%s", want, out)
	}
}
