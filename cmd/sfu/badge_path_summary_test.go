package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// The Badge row is the ONE footer that must show the badge's FULL path: a
// bare/relative -badge target resolves under the CWD, where the sibling
// footers' pathdisp.ForDisplay CWD-relative shortening collapses the row to
// the bare file name (owner ask, 2026-12-02). Pin BOTH badge exit surfaces —
// the one-shot summary and the -monitor session exit summary — against a
// CWD-resolved badge path.

func TestBadgeFooterShowsFullPathOneShotSummary(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	rel := "badge-sfu-20261202_ab12cd.png"
	want := filepath.Join(dir, rel)
	out := strings.Join(renderFinalStdoutSummary(
		time.Second, &ulpengine.Metrics{}, &ulpengine.Resolved{}, 86, nil, rel, ""), "\n")
	// A long temp CWD wraps the row on '/'; a newline plus the next row's
	// leading inset is the only break artifact, so flatten with it — the
	// join then reproduces the path exactly.
	if !strings.Contains(out, want) && !strings.Contains(newlinePadRe.ReplaceAllString(out, ""), want) {
		t.Fatalf("one-shot summary must name the badge's full path %q:\n%s", want, out)
	}
}

func TestBadgeFooterShowsFullPathMonitorExitSummary(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	rel := "badge-sfu-20261202_ef34gh.png"
	want := filepath.Join(dir, rel)
	tot := &monTotals{}
	tot.addBatch()
	tot.addRun("/tmp/in/a.txt", 2, 1, 0)
	tot.addClean(0, false, nil)
	out := strings.Join(monitorExitSummaryLines(
		tot, 75*time.Second, tuiDisplayWidth, rel, "", false, ""), "\n")
	// A long temp CWD wraps the row on '/'; a newline plus the next row's
	// leading inset is the only break artifact, so flatten with it — the
	// join then reproduces the path exactly.
	if !strings.Contains(out, want) && !strings.Contains(newlinePadRe.ReplaceAllString(out, ""), want) {
		t.Fatalf("monitor exit summary must name the badge's full path %q:\n%s", want, out)
	}
}
