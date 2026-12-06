package tuiframe

import (
	"strings"
	"testing"
)

// Item-64 (c) two-column engine pins. RED shape: the engine is NEW — these
// pins compile only with it (compile-level RED by construction, documented
// per the two-file RED split rule; the behavioral REDs live at the cmd
// frame level, both binaries' columns test files).
//
// Fixture set (boss critique #29, pinned as data):
//   - width-2 emoji: "🎉dump.txt" (2 cells for the rune), "🚀x.txt"
//   - ZWJ family sequence: "👨‍👩‍👧‍👦family.txt" (cluster measures 2)
//   - combining mark: "e\u0301cole.txt" (the mark is 0 cells)
//   - CJK width-2: "账单_dump.txt", "データ.txt"
//   - SGR-styled name: sanitized away by the cmds BEFORE the engine — the
//     engine never sees SGR (asserted by the zero-SGR pin below; the
//     sanitize pipeline is the cmds' contract, not this engine's)
//   - C1/invalid-UTF-8 residual: "raw\x90c1.txt" measures SHORT (the
//     sanitizer passes C1 through and VisibleWidth stops counting at a C1
//     byte) — documented residual, asserted as the recorded shape, NOT a
//     must-pass flushness arm.

func TestSplitColumnsCellWidthClasses(t *testing.T) {
	fixtures := []string{
		"🎉dump.txt",
		"🚀x.txt",
		"👨‍👩‍👧‍👦family.txt",
		"e\u0301cole.txt",
		"账单_dump.txt",
		"データ.txt",
		"a-very-long-credential-dump-filename-that-overflows.txt",
		// item 90: LONG wide-rune names force the CUT arm — the class the
		// flushness pin never exercised before (its wide fixtures were all
		// short, so every cut row was ASCII). RED at the pre-fix tip: the
		// remainder-1 cut rows measure colW-1 (the undershoot).
		"cjk 漢字テスト名前テスト名前テスト名前テスト名前テスト名前テスト名前テスト名前.txt",
		"fam 👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦.txt",
		"Obsidian Ulps Free Bonus🪻.txt plus filler text so this name overruns the cell budget by far",
	}
	// Legal two-column bodies: >= 26 cells (colW >= 13). The guard keeps
	// narrower bodies single-column (pinned in TestSplitColumnsLayoutArms).
	for _, colW := range []int{36, 18, 14, 13} {
		lines, moreRow := SplitColumns(fixtures, 2*colW, 5)
		for i, line := range lines {
			if line == "" || i == moreRow {
				continue // blank slots + the `+ N more` row (item 90: 10 fixtures exceed capacity 8)
			}
			if got := VisibleWidth(line); got != 2*colW {
				t.Fatalf("colW %d row %d measures %d cells, want exactly %d: %q", colW, i, got, 2*colW, line)
			}
		}
	}
	// Cluster safety: every truncated cell ends with the ellipsis after a
	// full cluster — the cut never splits a wide rune or combining
	// sequence, so the overflowing long-name cell carries "…" and the
	// wide-rune cells keep their full clusters (item 90: 10 fixtures —
	// the crop keeps the END 8, so the kept ZWJ fixture anchors this).
	for _, colW := range []int{18, 14, 13} {
		lines, _ := SplitColumns(fixtures, 2*colW, 5)
		ell := false
		for _, line := range lines {
			if strings.Contains(line, "…") {
				ell = true
			}
		}
		if !ell {
			t.Fatalf("colW %d: the overflowing long name's cell must end with the ellipsis:\n%s", colW, strings.Join(lines, "\n"))
		}
		if !strings.Contains(lines[0], "👨‍👩‍👧‍👦") {
			t.Fatalf("colW %d: the ZWJ cell must keep its full cluster (never split): %q", colW, lines[0])
		}
	}
	// Odd split: left column takes the extra cell.
	lines, _ := SplitColumns(fixtures, 27, 5)
	if got := VisibleWidth(lines[0]); got != 27 {
		t.Fatalf("odd body 27 row measures %d, want 27", got)
	}
}

// TestSplitColumnsNoSGRInTwoColRows: the engine's output is plain text —
// zero SGR in ANY two-column body row (the cmds style whole lines after
// slicing; no span can leak across a column boundary by construction).
func TestSplitColumnsNoSGRInTwoColRows(t *testing.T) {
	items := []string{"a.txt", "🎉b.txt", "账单c.txt", "e\u0301d.txt", "🚀e.txt", "long-name-that-overflowssssssss.txt"}
	lines, moreRow := SplitColumns(items, 66, 5)
	for i, line := range lines {
		if strings.ContainsRune(line, '\x1b') {
			t.Fatalf("two-column row %d carries an escape byte (SGR must never cross a column): %q", i, line)
		}
	}
	_ = moreRow
}

// TestSplitColumnsNoDivider: a two-column row is cellL + cellR with the
// shared boundary as plain spaces — NO interior border/divider rune ever.
func TestSplitColumnsNoDivider(t *testing.T) {
	items := []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt", "f.txt"}
	lines, _ := SplitColumns(items, 66, 5)
	for i, line := range lines {
		for _, r := range line {
			if r == '│' || r == '┃' || r == '║' || r == '├' || r == '┤' {
				t.Fatalf("two-column row %d carries an interior divider rune %q: %q", i, r, line)
			}
		}
	}
}

// TestSplitColumnsC1Residual documents the known off-grid class: a raw C1
// byte measures SHORT (VisibleWidth stops counting at it) while a terminal
// renders ~1 cell — the sanitizer passes C1 through by design, so such a
// name pads short and the column's right border renders k cells off-grid.
// This is the pre-existing single-column divergence too (the sanctioned fix
// shape, rewriting invalid bytes as U+FFFD, belongs to a sanitize round).
// Asserted as the recorded residual shape so a later sanitize fix updates
// this pin deliberately.
func TestSplitColumnsC1Residual(t *testing.T) {
	items := []string{"raw\x90c1.txt", "b.txt", "c.txt", "d.txt", "e.txt", "f.txt"}
	lines, _ := SplitColumns(items, 66, 5)
	if got := VisibleWidth(lines[0]); got >= 66 {
		t.Fatalf("the C1 name must measure SHORT (documented residual), row measures %d", got)
	}
	if !strings.Contains(lines[0], "raw") || !strings.Contains(lines[0], "c1.txt") {
		t.Fatalf("the C1 name's visible tail must survive: %q", lines[0])
	}
}

// TestSplitColumnsLayoutArms pins the arms table: 4 files = single column
// at ANY width (byte-identical to the pre-(c) body), 5 files = two columns
// at body >= 26, the 40-col guard, and the odd-left-extra split.
func TestSplitColumnsLayoutArms(t *testing.T) {
	four := []string{"a.txt", "b.txt", "c.txt", "d.txt"}
	lines, moreRow := SplitColumns(four, 66, 5)
	for i, want := range []string{"a.txt", "b.txt", "c.txt", "d.txt", ""} {
		if lines[i] != want {
			t.Fatalf("4 files wide: slot %d = %q, want %q (single-column, byte-identical)", i, lines[i], want)
		}
	}
	if moreRow != -1 {
		t.Fatalf("4 files wide must have no more row, got %d", moreRow)
	}
	// 5 files at body 25 (terminal 39): single column — the guard.
	lines, _ = SplitColumns([]string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"}, 25, 5)
	for i, want := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"} {
		if lines[i] != want {
			t.Fatalf("5 files at body 25 must stay single-column, slot %d = %q want %q", i, lines[i], want)
		}
	}
	// 5 files at body 26 (terminal 40): two columns, exact switch point.
	lines, _ = SplitColumns([]string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"}, 26, 5)
	if got := VisibleWidth(lines[0]); got != 26 {
		t.Fatalf("5 files at body 26 must go two-column, row measures %d", got)
	}
}

// --- item 90 exact-budget pins (engine cut seam: PadOrTrimCell) ---

// TestPadOrTrimCellExactBudget: THE item 90 property pin — every CUT cell
// measures exactly its budget (VisibleWidth == w for every fixture class x
// budget; w <= 0 → ""). RED at the pre-fix tip on the 66 remainder-1 cells
// (cjk/styled-cjk b=6..48 step 2, zwj b=6..46 step 2, emoji b=26): the
// composition TruncateRight(s, w-1)+"…" lands at w-1 cells when the cut
// leaves 1 budget cell before a 2-cell grapheme.
func TestPadOrTrimCellExactBudget(t *testing.T) {
	cells := map[string]string{
		"ascii":      "TELEGRAM- @DEMO_TEST_LINES_652_8000000.txt a very long ascii name over budget",
		"emoji":      "Obsidian Ulps Free Bonus🪻.txt plus filler text so this name overruns the cell budget",
		"zwj":        "fam 👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦.txt",
		"combining":  "café-décor-notes-extremely-long-combining-marks-fixture-file-name-overruns.txt",
		"cjk":        "cjk 漢字テスト名前テスト名前テスト名前テスト名前.txt",
		"styled-cjk": "\x1b[38;2;255;100;100m" + "cjk 漢字テスト名前テスト名前テスト名前テスト名前.txt" + "\x1b[0m",
		"short":      "pw.txt",
		"empty":      "",
	}
	for class, in := range cells {
		w := VisibleWidth(in)
		for b := 0; b <= w+2; b++ {
			if got := PadOrTrimCell(in, b); VisibleWidth(got) != b {
				t.Errorf("class=%s budget=%d cell measures %d cells, want exactly %d: %q", class, b, VisibleWidth(got), b, got)
			}
		}
	}
}

// TestCellCutEllipsisWithinBudget: every CUT cell ends in the ellipsis and
// the pre-ellipsis content measures exactly w-1.
func TestCellCutEllipsisWithinBudget(t *testing.T) {
	in := "cjk 漢字テスト名前テスト名前テスト名前テスト名前.txt"
	for _, w := range []int{13, 26, 46} {
		got := PadOrTrimCell(in, w)
		if !strings.HasSuffix(got, "…") {
			t.Errorf("w=%d cut cell must end with the ellipsis: %q", w, got)
		}
		if pre := VisibleWidth(strings.TrimSuffix(got, "…")); pre != w-1 {
			t.Errorf("w=%d pre-ellipsis content measures %d, want exactly %d", w, pre, w-1)
		}
	}
}

// TestCellNoCutByteIdentity: exact-width and shorter inputs pass through
// byte-identical (or gain only trailing pad spaces).
func TestCellNoCutByteIdentity(t *testing.T) {
	if got := PadOrTrimCell("exact12", 7); got != "exact12" {
		t.Errorf("exact-width input must pass through: %q", got)
	}
	if got := PadOrTrimCell("ab", 5); got != "ab   " {
		t.Errorf("short input pads verbatim: %q", got)
	}
	if got := PadOrTrimCell("x", 0); got != "" {
		t.Errorf("budget 0 yields empty: %q", got)
	}
	if got := PadOrTrimCell("x", -3); got != "" {
		t.Errorf("negative budget yields empty: %q", got)
	}
}

// TestCellStyledNoColorBleed: a styled CUT cell keeps the SGR reset, carries
// no SGR after it, and still measures exactly w.
func TestCellStyledNoColorBleed(t *testing.T) {
	in := "\x1b[38;2;255;100;100m" + "cjk 漢字テスト名前テスト名前テスト名前テスト名前.txt" + "\x1b[0m"
	got := PadOrTrimCell(in, 46)
	if !strings.Contains(got, "\x1b[0m") {
		t.Fatalf("styled cut cell lost the SGR reset: %q", got)
	}
	tail := got[strings.LastIndex(got, "\x1b[0m")+len("\x1b[0m"):]
	if strings.ContainsRune(tail, '\x1b') {
		t.Errorf("SGR bytes after the reset (color bleed into the pad/ellipsis): %q", got)
	}
	if gotW := VisibleWidth(got); gotW != 46 {
		t.Errorf("styled cut cell measures %d, want 46", gotW)
	}
}

// TestCellNeverSplitsGrapheme: no U+FFFD replacement ever enters a cut cell
// and every wide cluster stays whole.
func TestCellNeverSplitsGrapheme(t *testing.T) {
	fam := "fam 👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦.txt"
	for _, w := range []int{13, 26, 46} {
		for _, got := range []string{PadOrTrimCell(fam, w), PadOrTrimCell("🪻long-emoji-name-that-overruns-the-cell-budget-fully.txt", w)} {
			if strings.ContainsRune(got, '\uFFFD') {
				t.Errorf("w=%d cell carries U+FFFD (split grapheme): %q", w, got)
			}
		}
	}
}
