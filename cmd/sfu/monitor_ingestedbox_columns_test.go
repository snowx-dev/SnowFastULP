package main

// Item-64 (c) two-column ingested-list frame pins (2026-12-03 owner ask):
// with MORE than 4 files AND a body >= 26 cells (terminal >= 40) the box's
// slot rows split into two side-by-side columns, NO divider, packing
// row-major left-first; the muted `+ N more` line stays, once, in the last
// slot row. The layout lives in the SHARED engine (internal/tuiframe.
// SplitColumns); these pins drive it through the real frame composition.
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

// ingestedBoxBody extracts the ingested box's body lines from a composed
// frame (the FIRST gradient box block: between its top border and bottom
// border), SGR-stripped.
func ingestedBoxBody(lines []string) []string {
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
			// Strip the indent + left wall + the box's 2-cell inner left
			// pad, and the trailing box pad + right wall — WITHOUT
			// trimming the row's own (right-column) padding.
			ln = ln[strings.Index(ln, "│")+len("│"):]
			ln = strings.TrimPrefix(ln, "  ")
			ln = strings.TrimSuffix(ln, "│")
			ln = strings.TrimSuffix(ln, "  ")
			body = append(body, ln)
		}
	}
	return body
}

func frameWithNames(t *testing.T, w, n int) []string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf("dump%02d.txt", i+1)
	}
	return frameWithNameList(t, w, names)
}

// frameWithNameList composes the frame with an EXPLICIT name list (item 90:
// the wide-rune flushness arm drives the CUT arm in the real frame).
func frameWithNameList(t *testing.T, w int, names []string) []string {
	t.Helper()
	oldH := monTermHeight
	monTermHeight = func() int { return 40 }
	t.Cleanup(func() { monTermHeight = oldH })
	tbl := monitortable.New()
	return ingestPlain(monitorFrameLines(w, tbl, time.Now(), time.Now().Add(30*time.Second), &monTotals{}, false, true, names))
}

// TestMonitorIngestedTwoColumnAtFive: exactly 5 files at a wide body —
// row-major pairs, left cell first (rows: f1|f2, f3|f4, f5|blank).
func TestMonitorIngestedTwoColumnAtFive(t *testing.T) {
	body := ingestedBoxBody(frameWithNames(t, 80, 5))
	if len(body) < 4 {
		t.Fatalf("frame missing the ingested box body:\\n%s", strings.Join(body, "\n"))
	}
	if !strings.Contains(body[1], "dump01.txt") || !strings.Contains(body[1], "dump02.txt") {
		t.Fatalf("slot row 1 must pair file 1 and 2 two-column:\\n%s", strings.Join(body, "\n"))
	}
	if !strings.Contains(body[2], "dump03.txt") || !strings.Contains(body[2], "dump04.txt") {
		t.Fatalf("slot row 2 must pair file 3 and 4:\\n%s", strings.Join(body, "\n"))
	}
	if !strings.Contains(body[3], "dump05.txt") || strings.Contains(body[3], "dump0") && strings.Count(body[3], ".txt") != 1 {
		t.Fatalf("slot row 3 must carry the odd fifth alone:\\n%s", strings.Join(body, "\n"))
	}
}

// TestMonitorIngestedTwoColumnOddLeftExtra: odd usable width (terminal 41
// → body 27) gives the LEFT column the extra cell (colL 14, colR 13) —
// the composed pair row is byte-exact.
func TestMonitorIngestedTwoColumnOddLeftExtra(t *testing.T) {
	body := ingestedBoxBody(frameWithNames(t, 41, 5))
	if len(body) < 2 {
		t.Fatalf("frame missing the ingested box body:\\n%s", strings.Join(body, "\n"))
	}
	// "dump01.txt" (10 cells) pads to 14, "dump02.txt" pads to 13. The
	// box-body extraction trims the box walls AND the row's trailing pad,
	// so compare trimmed.
	want := "dump01.txt" + strings.Repeat(" ", 4) + "dump02.txt"
	if got := strings.TrimRight(body[1], " "); got != want {
		t.Fatalf("odd-width pair row = %q, want %q (left column takes the extra cell)", got, want)
	}
	if n := len(body[1]); n < 27 {
		t.Fatalf("the composed row must still pad to the full 27-cell body, got %d chars", n)
	}
}

// TestMonitorIngestedTwoColumnMoreLine: 11 files wide — the END eight stay
// (the more-row consumes one slot row), `+ 3 more` once, names 9-11 absent.
func TestMonitorIngestedTwoColumnMoreLine(t *testing.T) {
	body := ingestedBoxBody(frameWithNames(t, 80, 11))
	joined := strings.Join(body, "\n")
	if !strings.Contains(joined, "+ 3 more") {
		t.Fatalf("eleven files wide must render `+ 3 more` in the last slot row:\\n%s", joined)
	}
	for _, gone := range []string{"dump01.txt", "dump02.txt", "dump03.txt"} {
		if strings.Contains(joined, gone) {
			t.Fatalf("eleven files wide must crop past capacity 8, but %q is shown:\\n%s", gone, joined)
		}
	}
	for _, want := range []string{"dump04.txt", "dump08.txt", "dump11.txt"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("eleven files wide must keep the END eight, missing %q:\\n%s", want, joined)
		}
	}
}

// TestMonitorIngestedBoundary4vs5: the 4/5 boundary (regression, green at
// base AND tip) — 4 files keep the single-column layout (one name per
// slot row, no pair row, no more line) byte-identical to base.
func TestMonitorIngestedBoundary4vs5(t *testing.T) {
	body := ingestedBoxBody(frameWithNames(t, 80, 4))
	if len(body) < 5 {
		t.Fatalf("frame missing the ingested box body:\\n%s", strings.Join(body, "\n"))
	}
	for i := 1; i <= 4; i++ {
		want := fmt.Sprintf("dump%02d.txt", i)
		if got := strings.TrimSpace(body[i]); got != want {
			t.Fatalf("four files: slot row %d = %q, want single-column %q (byte-identical to base)", i, got, want)
		}
	}
	if strings.Contains(strings.Join(body, "\n"), "more") {
		t.Fatalf("four files must never render a more line:\\n%s", strings.Join(body, "\n"))
	}
}

// TestMonitorIngestedSingleColumnNarrowFallback: below the fit threshold
// (terminal < 40, here 28) the two-column layout falls back to the landed
// single-column bytes — END four + `+ 2 more` for six files, no pair row.
// green-guard at base BY DESIGN (base is the single-column shape); the
// guarded wrong shape is a two-column render at 28 cols (engine ignoring
// TwoColumnMinBody), reconstructable by stub overlay only.
func TestMonitorIngestedSingleColumnNarrowFallback(t *testing.T) {
	body := ingestedBoxBody(frameWithNames(t, 28, 6))
	joined := strings.Join(body, "\n")
	for _, want := range []string{"dump03.txt", "dump04.txt", "dump05.txt", "dump06.txt", "+ 2 more"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("six files at 28 cols must keep the landed single-column crop, missing %q:\\n%s", want, joined)
		}
	}
	for _, gone := range []string{"dump01.txt", "dump02.txt"} {
		if strings.Contains(joined, gone) {
			t.Fatalf("six files at 28 cols must crop the OLDEST, but %q is shown:\\n%s", gone, joined)
		}
	}
	for _, ln := range body {
		if strings.Count(ln, ".txt") > 1 {
			t.Fatalf("28 cols must render single-column (no pair rows), got %q:\\n%s", ln, joined)
		}
	}
}

// TestMonitorIngestedTwoColumnWideRuneFlush (item 90): long wide-rune names
// force the CUT arm inside the real frame — every slot row must measure
// EXACTLY bodyW cells. The pre-fix undershoot (TruncateRight(s, w-1)+"…"
// landing 1 cell short when the cut leaves 1 cell before a 2-cell grapheme)
// rendered the ragged right edge the owner's visual signature class flags.
func TestMonitorIngestedTwoColumnWideRuneFlush(t *testing.T) {
	names := []string{
		"cjk 漢字テスト名前テスト名前テスト名前テスト名前テスト名前テスト名前.txt",
		"fam 👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦.txt",
		"Obsidian Ulps Free Bonus🪻.txt plus filler text so this name overruns the cell budget",
		"a-very-long-credential-dump-filename-that-overflows-the-cell-budget-fully.txt",
		"café-décor-notes-extremely-long-combining-marks-fixture-file-name-overruns.txt",
		"pw.txt",
	}
	body := ingestedBoxBody(frameWithNameList(t, 80, names))
	if len(body) < 4 {
		t.Fatalf("frame missing the ingested box body:\n%s", strings.Join(body, "\n"))
	}
	bodyW := contentWidth(80) - 6 // the width the engine packs into
	for i, ln := range body {
		if got := tuiVisibleWidth(ln); got != bodyW {
			t.Fatalf("slot row %d measures %d cells, want exactly %d (bodyW): %q", i, got, bodyW, ln)
		}
	}
	if !strings.Contains(strings.Join(body, "\n"), "…") {
		t.Fatalf("wide-rune names must actually exercise the cut arm:\n%s", strings.Join(body, "\n"))
	}
}
