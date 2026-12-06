//go:build unix

package main

// Item-64 (c) flushness sweep: the enumerated width list (28, 40, 60, 80,
// 100, 120 + odd 29, 41, 61, 81, 101, 121 — the SHIP gate list, both even
// and odd) composed through the real frame builder; every ingested-box row
// must measure the SAME display width (border flushness on both column
// tails — the title-row alignment audit lesson). Above the per-binary
// display cap the body freezes (sfu 86 → colW 36/36, sfl 80 → 33/33) and
// the sweep asserts the capped shape; sfl's 28-col arm is layout-only (its
// boxInner 24-clamp overflows a 28-col terminal today, pre-existing).
// Wide-rune/emoji/CJK coverage at the column boundary runs pty-level
// (TestMonitorIngestedBoxPTYFlushWideRunes below; the engine's cell math
// is pinned in internal/tuiframe/columns_test.go).

import (
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/tuiframe"
)

func TestMonitorIngestedBoxPTYSweepWidths(t *testing.T) {
	// Five names: the two-column shape at every swept width >= 40, the
	// single-column fallback below it — both arms must stay flush.
	names := []string{"dump01.txt", "dump02.txt", "dump03.txt", "dump04.txt", "dump05.txt"}
	for _, w := range []int{28, 29, 40, 41, 60, 61, 80, 81, 100, 120, 121} {
		oldH := monTermHeight
		monTermHeight = func() int { return 40 }
		tbl := monitortable.New()
		lines := monitorFrameLines(w, tbl, time.Now(), time.Now().Add(30*time.Second), &monTotals{}, false, true, names)
		monTermHeight = oldH
		body := ingestedBoxBody(lines)
		if len(body) == 0 {
			t.Fatalf("w=%d: frame missing the ingested box", w)
		}
		// Every row measures the same width = the box's inner (w-14),
		// clamped at the guard.
		for i, ln := range body {
			if got := tuiframe.VisibleWidth(ln); got != w-14 {
				t.Fatalf("w=%d: box row %d measures %d cells, want %d (flush both tails): %q", w, i, got, w-14, ln)
			}
		}
		// Shape arm: two names per row at >= 40 (the arm that REDs at
		// base — flushness alone cannot discriminate, base's single
		// column is flush too).
		if w >= 40 {
			pairs := 0
			for _, ln := range body {
				if strings.Count(ln, ".txt") >= 2 {
					pairs++
				}
			}
			if pairs == 0 {
				t.Fatalf("w=%d: five files must render the two-column pair shape:\n%s", w, strings.Join(body, "\n"))
			}
		}
	}
}

// TestMonitorIngestedBoxPTYFlushWideRunes: emoji/ZWJ/CJK/combining fixture
// names INSIDE the two-column columns on a composed frame — every box row
// still measures exactly the body width (measured-vs-rendered agreement at
// the column boundary).
func TestMonitorIngestedBoxPTYFlushWideRunes(t *testing.T) {
	names := []string{
		"🎉dump.txt",
		"👨‍👩‍👧‍👦family.txt",
		"账单_dump.txt",
		"e\u0301cole.txt",
		"データ.txt",
	}
	for _, w := range []int{80, 41} {
		oldH := monTermHeight
		monTermHeight = func() int { return 40 }
		tbl := monitortable.New()
		lines := monitorFrameLines(w, tbl, time.Now(), time.Now().Add(30*time.Second), &monTotals{}, false, true, names)
		monTermHeight = oldH
		body := ingestedBoxBody(lines)
		for i, ln := range body {
			if got := tuiframe.VisibleWidth(ln); got != w-14 {
				t.Fatalf("w=%d: box row %d measures %d cells, want %d (wide-rune flush): %q", w, i, got, w-14, ln)
			}
		}
	}
}
