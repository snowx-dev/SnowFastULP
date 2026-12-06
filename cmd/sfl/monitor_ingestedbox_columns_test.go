package main

// Item-64 (c) two-column ingested-list frame pins (sfl twin of cmd/sfu's
// columns file): with MORE than 4 files AND a body >= 26 cells (terminal
// >= 40) the box's slot rows split into two side-by-side columns, NO
// divider, packing row-major left-first; the muted `+ N more` line stays,
// once, in the last slot row. The layout lives in the SHARED engine
// (internal/tuiframe.SplitColumns).
//
// RED shape: at base the body was always single-column — the two-column
// arms (AtFive, OddLeftExtra, MoreLine) fail at base on the missing pair
// shape; Boundary4vs5's 4-file arm and SingleColumnNarrowFallback are
// regression/green-guard pins that must pass at base AND tip.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
)

// sflIngestedBoxBody extracts the ingested box's body lines from a composed
// frame (the FIRST gradient box block), SGR-stripped, preserving the row's
// own (right-column) padding.
func sflIngestedBoxBody(lines []string) []string {
	var body []string
	inBox := false
	for _, ln := range lines {
		if strings.Contains(ln, "╭") {
			if len(body) > 0 || inBox {
				break // second box: the table
			}
			inBox = true
			continue
		}
		if inBox {
			if strings.Contains(ln, "╰") {
				inBox = false
				break
			}
			ln = ln[strings.Index(ln, "│")+len("│"):]
			ln = strings.TrimPrefix(ln, "  ")
			ln = strings.TrimSuffix(ln, "│")
			ln = strings.TrimSuffix(ln, "  ")
			body = append(body, ln)
		}
	}
	return body
}

func sflFrameWithNames(t *testing.T, w, n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("dump%02d.zip", i+1)
	}
	return sflFrameWithNameList(t, w, names)
}

// sflFrameWithNameList composes the frame with an EXPLICIT name list (item
// 90: the wide-rune flushness arm drives the CUT arm in the real frame).
func sflFrameWithNameList(t *testing.T, w int, names []string) []string {
	t.Helper()
	oldH := monitorTermHeight
	monitorTermHeight = func() int { return 40 }
	t.Cleanup(func() { monitorTermHeight = oldH })
	oldW := termWidthFull
	termWidthFull = func() int { return w }
	t.Cleanup(func() { termWidthFull = oldW })
	tbl := monitortable.New()
	return ingestedPlain(monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", names, false))
}

// TestMonitorIngestedTwoColumnAtFiveSfl: exactly 5 files at a wide body —
// row-major pairs, left cell first (rows: f1|f2, f3|f4, f5|blank).
func TestMonitorIngestedTwoColumnAtFiveSfl(t *testing.T) {
	body := sflIngestedBoxBody(sflFrameWithNames(t, 80, 5))
	if len(body) < 4 {
		t.Fatalf("frame missing the ingested box body:\n%s", strings.Join(body, "\n"))
	}
	if !strings.Contains(body[1], "dump01.zip") || !strings.Contains(body[1], "dump02.zip") {
		t.Fatalf("slot row 1 must pair file 1 and 2 two-column:\n%s", strings.Join(body, "\n"))
	}
	if !strings.Contains(body[2], "dump03.zip") || !strings.Contains(body[2], "dump04.zip") {
		t.Fatalf("slot row 2 must pair file 3 and 4:\n%s", strings.Join(body, "\n"))
	}
	if !strings.Contains(body[3], "dump05.zip") || strings.Count(body[3], ".zip") != 1 {
		t.Fatalf("slot row 3 must carry the odd fifth alone:\n%s", strings.Join(body, "\n"))
	}
}

// TestMonitorIngestedTwoColumnOddLeftExtraSfl: odd usable width (terminal
// 41 → boxInner 27) gives the LEFT column the extra cell (colL 14, colR 13).
func TestMonitorIngestedTwoColumnOddLeftExtraSfl(t *testing.T) {
	body := sflIngestedBoxBody(sflFrameWithNames(t, 41, 5))
	if len(body) < 2 {
		t.Fatalf("frame missing the ingested box body:\n%s", strings.Join(body, "\n"))
	}
	want := "dump01.zip" + strings.Repeat(" ", 4) + "dump02.zip"
	if got := strings.TrimRight(body[1], " "); got != want {
		t.Fatalf("odd-width pair row = %q, want %q (left column takes the extra cell)", got, want)
	}
	if n := len(body[1]); n < 27 {
		t.Fatalf("the composed row must still pad to the full 27-cell body, got %d chars", n)
	}
}

// TestMonitorIngestedTwoColumnMoreLineSfl: 11 files wide — the END eight
// stay (the more-row consumes one slot row), `+ 3 more` once, names 1-3
// cropped.
func TestMonitorIngestedTwoColumnMoreLineSfl(t *testing.T) {
	body := sflIngestedBoxBody(sflFrameWithNames(t, 80, 11))
	joined := strings.Join(body, "\n")
	if !strings.Contains(joined, "+ 3 more") {
		t.Fatalf("eleven files wide must render `+ 3 more` in the last slot row:\n%s", joined)
	}
	for _, gone := range []string{"dump01.zip", "dump02.zip", "dump03.zip"} {
		if strings.Contains(joined, gone) {
			t.Fatalf("eleven files wide must crop past capacity 8 (END eight stay), but %q is shown:\n%s", gone, joined)
		}
	}
	for _, want := range []string{"dump04.zip", "dump08.zip", "dump11.zip"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("eleven files wide must keep the END eight, missing %q:\n%s", want, joined)
		}
	}
}

// TestMonitorIngestedBoundary4vs5Sfl: the 4/5 boundary (regression, green
// at base AND tip) — 4 files keep the single-column layout byte-identical.
func TestMonitorIngestedBoundary4vs5Sfl(t *testing.T) {
	body := sflIngestedBoxBody(sflFrameWithNames(t, 80, 4))
	if len(body) < 5 {
		t.Fatalf("frame missing the ingested box body:\n%s", strings.Join(body, "\n"))
	}
	for i := 1; i <= 4; i++ {
		want := fmt.Sprintf("dump%02d.zip", i)
		if got := strings.TrimSpace(body[i]); got != want {
			t.Fatalf("four files: slot row %d = %q, want single-column %q (byte-identical to base)", i, got, want)
		}
	}
	if strings.Contains(strings.Join(body, "\n"), "more") {
		t.Fatalf("four files must never render a more line:\n%s", strings.Join(body, "\n"))
	}
}

// TestMonitorIngestedSingleColumnNarrowFallbackSfl: below the fit threshold
// (terminal < 40, here 28) the two-column layout falls back to the landed
// single-column bytes — END four + `+ 2 more` for six files, no pair row.
// sfl's boxInner 24-cell clamp makes this arm LAYOUT-ONLY (the box
// overflows a 28-col terminal today, the frame trim clips it — pre-existing
// geometry). green-guard at base BY DESIGN.
func TestMonitorIngestedSingleColumnNarrowFallbackSfl(t *testing.T) {
	body := sflIngestedBoxBody(sflFrameWithNames(t, 28, 6))
	joined := strings.Join(body, "\n")
	for _, want := range []string{"dump03.zip", "dump04.zip", "dump05.zip", "dump06.zip", "+ 2 more"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("six files at 28 cols must keep the landed single-column crop, missing %q:\n%s", want, joined)
		}
	}
	for _, gone := range []string{"dump01.zip", "dump02.zip"} {
		if strings.Contains(joined, gone) {
			t.Fatalf("six files at 28 cols must crop the OLDEST, but %q is shown:\n%s", gone, joined)
		}
	}
	for _, ln := range body {
		if strings.Count(ln, ".zip") > 1 {
			t.Fatalf("28 cols must render single-column (no pair rows), got %q:\n%s", ln, joined)
		}
	}
}
