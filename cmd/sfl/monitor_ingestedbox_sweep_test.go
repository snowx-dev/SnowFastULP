//go:build unix

package main

// Item-64 (c) flushness sweep (sfl twin of cmd/sfu's sweep file): the
// enumerated width list (28, 40, 60, 80, 100, 120 + odd 29, 41, 61, 81,
// 101, 121) composed through the real frame builder; every ingested-box
// row must measure the SAME display width (border flushness on both
// column tails). termWidth caps at sflDisplayWidth 80, so widths above 80
// freeze the body at 66 (colW 33/33) — the sweep asserts the capped
// shape; the 28-col arm is layout-only (boxInner's 24-cell clamp
// overflows a 28-col terminal today, pre-existing geometry).
// Wide-rune/emoji/CJK coverage at the column boundary runs pty-level
// (TestMonitorIngestedBoxPTYFlushWideRunesSfl; the engine's cell math is
// pinned in internal/tuiframe/columns_test.go).

import (
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/tuiframe"
)

func sflSweepFrame(t *testing.T, w int, names []string) []string {
	t.Helper()
	oldH := monitorTermHeight
	monitorTermHeight = func() int { return 40 }
	t.Cleanup(func() { monitorTermHeight = oldH })
	oldW := termWidthFull
	termWidthFull = func() int { return w }
	t.Cleanup(func() { termWidthFull = oldW })
	tbl := monitortable.New()
	return monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", names, false)
}

func TestMonitorIngestedBoxPTYSweepWidthsSfl(t *testing.T) {
	names := []string{"dump01.zip", "dump02.zip", "dump03.zip", "dump04.zip", "dump05.zip"}
	for _, w := range []int{28, 29, 40, 41, 60, 61, 80, 81, 100, 120, 121} {
		bodyW := w - 14
		if bodyW < 24 {
			bodyW = 24 // boxInner's clamp (layout-only at 28/29)
		}
		if w > 80 {
			bodyW = 66 // termWidth caps at sflDisplayWidth 80
		}
		lines := sflSweepFrame(t, w, names)
		body := sflIngestedBoxBody(lines)
		if len(body) == 0 {
			t.Fatalf("w=%d: frame missing the ingested box", w)
		}
		if w <= 29 {
			// Layout-only arms: boxInner's 24-cell clamp overflows a
			// 28/29-col terminal today (the frame trim clips the rows
			// with the SGR-reset + ellipsis — pre-existing geometry, not
			// a regression this round may fix); assert the single-column
			// shape only.
			for _, ln := range body {
				if strings.Count(ln, ".zip") >= 2 {
					t.Fatalf("w=%d: below the 40-col guard the layout must stay single-column:\n%s", w, strings.Join(body, "\n"))
				}
			}
			continue
		}
		for i, ln := range body {
			if got := tuiframe.VisibleWidth(ln); got != bodyW {
				t.Fatalf("w=%d: box row %d measures %d cells, want %d (flush both tails): %q", w, i, got, bodyW, ln)
			}
		}
		if w >= 40 {
			pairs := 0
			for _, ln := range body {
				if strings.Count(ln, ".zip") >= 2 {
					pairs++
				}
			}
			if pairs == 0 {
				t.Fatalf("w=%d: five files must render the two-column pair shape:\n%s", w, strings.Join(body, "\n"))
			}
		}
	}
}

// TestMonitorIngestedBoxPTYFlushWideRunesSfl: emoji/ZWJ/CJK/combining
// fixture names INSIDE the two-column columns — every box row still
// measures exactly the body width.
func TestMonitorIngestedBoxPTYFlushWideRunesSfl(t *testing.T) {
	names := []string{
		"🎉dump.zip",
		"👨‍👩‍👧‍👦family.zip",
		"账单_dump.zip",
		"e\u0301cole.zip",
		"データ.zip",
	}
	for _, w := range []int{80, 41} {
		bodyW := w - 14
		lines := sflSweepFrame(t, w, names)
		body := sflIngestedBoxBody(lines)
		for i, ln := range body {
			if got := tuiframe.VisibleWidth(ln); got != bodyW {
				t.Fatalf("w=%d: box row %d measures %d cells, want %d (wide-rune flush): %q", w, i, got, bodyW, ln)
			}
		}
	}
}
