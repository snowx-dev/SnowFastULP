package monitortable

import (
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDefaultInterval(t *testing.T) {
	if DefaultInterval != 30*time.Second {
		t.Errorf("DefaultInterval = %v, want 30s", DefaultInterval)
	}
}

func TestStatusString(t *testing.T) {
	for _, c := range []struct {
		s    Status
		want string
	}{
		{StatusRunning, "RUNNING"},
		{StatusDone, "DONE"},
		{StatusStopped, "STOPPED"},
		{StatusFailed, "FAILED"},
	} {
		if got := c.s.String(); got != c.want {
			t.Errorf("Status(%d).String() = %q, want %q", uint8(c.s), got, c.want)
		}
	}
}

func TestStartReturnsIndex(t *testing.T) {
	tbl := New()
	for want := 0; want < 3; want++ {
		if got := tbl.Start(0, 0); got != want {
			t.Fatalf("Start() = %d, want %d", got, want)
		}
	}
}

func TestStartCarriesFilesAndSize(t *testing.T) {
	tbl := New()
	tbl.Start(7, 4096)
	lines := tbl.Render(10, 0)
	// A DONE row renders as 3 physical lines (U/D/R one per counter); every
	// other row stays single-line, and a muted ─ rule sits under the header.
	// RUNNING-only table: header + rule + 1 row.
	if len(lines) != 3 {
		t.Fatalf("Render = %v, want header + rule + 1 row", lines)
	}
	// Observed grid: floors 2/8/5/6/7/14 (#, time, files, size, status, data);
	// unbounded grow-only widens status to 13 for live RUNNING MM:SS.
	tbl.rows[0].started = time.Now() // keep live clock at 00:00 for the pin
	lines = tbl.Render(10, 0)
	if lines[0] != " #  time      files    size  status         data          " {
		t.Errorf("header = %q", lines[0])
	}
	// The continuous header rule fills cells and gutters.
	rule := strings.Repeat("─", utf8.RuneCountInString(lines[0]))
	if lines[1] != rule {
		t.Errorf("header rule = %q, want %q", lines[1], rule)
	}
	if !strings.HasSuffix(lines[2], "RUNNING 00:00  0.0%          ") {
		t.Errorf("running row = %q, want grid-aligned files/size/status/data", lines[2])
	}
}

func TestFinishRendersUDR(t *testing.T) {
	tbl := New()
	i := tbl.Start(0, 0)
	tbl.Finish(i, 7, 2048, 123, 45, 6)
	tbl.rows[i].elapsed = 0
	lines := tbl.Render(10, 0)
	// Header + rule + the DONE row's 3 physical lines (U/D/R one per
	// counter, space before the clock).
	if len(lines) != 5 {
		t.Fatalf("Render = %d lines, want header + rule + 3 DONE lines", len(lines))
	}
	if lines[0] != " #  time      files    size  status      data          " {
		t.Errorf("header = %q", lines[0])
	}
	rule := strings.Repeat("─", utf8.RuneCountInString(lines[0]))
	if lines[1] != rule {
		t.Errorf("header rule = %q, want %q", lines[1], rule)
	}
	row := lines[2]
	// Grid alignment: files center and size right-align; the data column is
	// left-aligned; the U line fills its column and the D/R continuation
	// lines carry blank identity cells (padded to the same grid).
	if !strings.HasSuffix(row, "DONE 00:00  U:123 (71%)   ") {
		t.Errorf("DONE row not grid-aligned: %q", row)
	}
	blank := strings.Repeat(" ", 41) // blank padded identity cells + joins
	if lines[3] != blank+"D:45 (26%)    " {
		t.Errorf("D continuation line not grid-aligned: %q", lines[3])
	}
	if lines[4] != blank+"R:6 (3%)      " {
		t.Errorf("R continuation line not grid-aligned: %q", lines[4])
	}
	for _, want := range []string{"2.0 KB", "DONE"} {
		if !strings.Contains(row, want) {
			t.Errorf("row %q missing %q", row, want)
		}
	}
	// The old guard was "no %% at all"; the per-counter cell now carries
	// integer percents by design, so the guard is "no live one-decimal
	// percentage" (a SetPct resurrection would render like "45.6%").
	if regexp.MustCompile(`\d+\.\d%`).MatchString(strings.Join(lines, "\n")) {
		t.Errorf("finished row %q still shows a live percentage", row)
	}
}

func TestFinishRendersOptionalSecrets(t *testing.T) {
	tbl := New()
	i := tbl.Start(0, 0)
	// S carries no percentage: U/D/R pcts divide by U+D+R only. 9 of 9
	// (U-only) renders 100%, not 90% — the values separate the two
	// bases.
	tbl.Finish(i, 7, 2048, 9, 0, 0, 1)
	tbl.rows[i].elapsed = 0
	lines := tbl.Render(10, 0)
	// Header + rule + 4 physical lines: U/D/R plus the optional S: line
	// (secrets captured); U/D/R pcts are shares of U+D+R (S excluded).
	if len(lines) != 6 {
		t.Fatalf("Render = %d lines, want header + rule + 4 DONE lines", len(lines))
	}
	if got := strings.TrimRight(lines[2], " "); !strings.HasSuffix(got, "U:9 (100%)") {
		t.Errorf("U data line: %q, want pct of U+D+R only", lines[2])
	}
	if trimmed := strings.TrimRight(lines[5], " "); !strings.HasSuffix(trimmed, "S:1") || strings.Contains(trimmed, "%") {
		t.Errorf("S continuation line: %q", lines[5])
	}
}

func TestFingerprintCoversSecrets(t *testing.T) {
	tbl := New()
	i := tbl.Start(0, 0)
	tbl.Finish(i, 1, 2, 3, 4, 5, 6)
	with := tbl.Fingerprint()
	tbl.Finish(i, 1, 2, 3, 4, 5, 0)
	if tbl.Fingerprint() == with {
		t.Fatal("Fingerprint ignores the secrets count")
	}
}

func TestStopRendersDash(t *testing.T) {
	tbl := New()
	i := tbl.Start(0, 0)
	tbl.Stop(i, 3, 512)
	// Row renders at index 2: the header rule sits under the header.
	row := tbl.Render(10, 0)[2]
	for _, want := range []string{"512 B", "STOPPED"} {
		if !strings.Contains(row, want) {
			t.Errorf("row %q missing %q", row, want)
		}
	}
	if !strings.HasSuffix(row, "STOPPED  -             ") {
		t.Errorf("stopped row not grid-aligned: %q", row)
	}
	if strings.Contains(row, "U1") {
		t.Errorf("stopped row %q shows U/D/R counters", row)
	}
}

func TestFailRendersFailed(t *testing.T) {
	tbl := New()
	i := tbl.Start(5, 8192)
	tbl.Fail(i, 5, 8192, 0, 0, 0)
	row := tbl.Render(10, 0)[2] // index 2: rule sits under the header
	for _, want := range []string{"8.0 KB", "FAILED", " 00:00 "} {
		if !strings.Contains(row, want) {
			t.Errorf("row %q missing %q", row, want)
		}
	}
	// FAILED carries elapsed like DONE (2026-11-30 owner feedback): the run
	// time sits in the status cell, the typed reason stays in the data cell.
	if !strings.HasSuffix(row, "FAILED 00:00  -             ") {
		t.Errorf("failed row not grid-aligned: %q", row)
	}
	// A failed row must not resurrect a live percentage either.
	tbl.SetPct(i, 0.5)
	if row = tbl.Render(10, 0)[2]; regexp.MustCompile(`\d+\.\d%`).MatchString(row) {
		t.Errorf("failed row %q shows a percentage after SetPct", row)
	}
}

func TestFailWithDataRendersUDR(t *testing.T) {
	// Glass-half-full (2026-11-30 owner): a FAILED batch that published data
	// renders its U/D/R cells like DONE under the FAILED status + reason.
	tbl := New()
	i := tbl.Start(2, 4096)
	tbl.Fail(i, 2, 4096, 300, 100, 4, "no lines")
	rows := tbl.Render(10, 0)
	first := rows[2]
	for _, want := range []string{"FAILED", "no lines", "00:00"} {
		if !strings.Contains(first, want) {
			t.Errorf("failed-with-data row %q missing %q", first, want)
		}
	}
	// One counter per continuation line, identity cells blank.
	cont := []string{rows[3], rows[4], rows[5]}
	for j, want := range []string{"U:300 (74%)", "D:100 (25%)", "R:4 (1%)"} {
		if strings.TrimSpace(cont[j]) != want {
			t.Errorf("failed-with-data continuation %d = %q, want %q", j, strings.TrimSpace(cont[j]), want)
		}
	}
	if len(rows) != 6 {
		t.Errorf("failed-with-data row = %d lines, want 6 (header+rule+4): %q", len(rows), rows)
	}
	// Zero-data FAILED keeps the bare reason shape (no U/D/R lines).
	tbl2 := New()
	k := tbl2.Start(5, 8192)
	tbl2.Fail(k, 5, 8192, 0, 0, 0, "no lines")
	z := tbl2.Render(10, 0)[2]
	if strings.Contains(strings.Join(tbl2.Render(10, 0)[3:], ","), "U:0") {
		t.Errorf("zero-data failed row grew U/D/R lines: %q", z)
	}
	if !strings.Contains(z, "no lines") {
		t.Errorf("zero-data failed row lost reason: %q", z)
	}
}

func TestRunningRendersPct(t *testing.T) {
	tbl := New()
	i := tbl.Start(0, 0)
	tbl.SetPct(i, 0.456)
	row := tbl.Render(10, 0)[2] // index 2: rule sits under the header
	if !strings.Contains(row, "RUNNING") || !strings.Contains(row, "45.6%") {
		t.Errorf("row %q missing RUNNING/45.6%%", row)
	}
}

func TestSetPctClamps(t *testing.T) {
	tbl := New()
	i := tbl.Start(0, 0)
	tbl.SetPct(i, 1.5)
	if got := tbl.Render(10, 0)[2]; !strings.Contains(got, "100.0%") {
		t.Errorf("pct 1.5 rendered %q, want 100.0%%", got)
	}
	tbl.SetPct(i, -0.2)
	if got := tbl.Render(10, 0)[2]; !strings.Contains(got, "0.0%") {
		t.Errorf("pct -0.2 rendered %q, want 0.0%%", got)
	}
}

func TestSetPctAfterFinishIsNoop(t *testing.T) {
	tbl := New()
	i := tbl.Start(0, 0)
	tbl.Finish(i, 1, 10, 1, 1, 1)
	tbl.SetPct(i, 0.5)          // must not resurrect a live percentage or flip status
	row := tbl.Render(10, 0)[2] // index 2: rule sits under the header
	if !strings.Contains(row, "DONE") || regexp.MustCompile(`\d+\.\d%`).MatchString(row) {
		t.Errorf("SetPct after Finish changed row: %q", row)
	}
}

func TestBadIndexIsNoop(t *testing.T) {
	tbl := New()
	tbl.Finish(99, 1, 1, 1, 1, 1) // no rows yet: must not panic
	tbl.Stop(-1, 1, 1)
	tbl.Fail(99, 1, 1, 0, 0, 0)
	tbl.SetPct(5, 0.5)
	if lines := tbl.Render(10, 0); len(lines) != 2 {
		t.Errorf("Render after bad-index calls = %v, want header + rule", lines)
	}
}

func TestRenderTruncatesNewestFirst(t *testing.T) {
	tbl := New()
	// 5 sessions; file count = start order so rows are distinguishable.
	for f := 0; f < 5; f++ {
		i := tbl.Start(0, 0)
		tbl.Finish(i, f, int64(f), int64(f), int64(f), int64(f))
	}
	lines := tbl.Render(2, 0)
	if len(lines) != 9 { // header + rule + 2 DONE rows x 3 lines + inter-run rule
		t.Fatalf("Render(2) = %d lines, want 9", len(lines))
	}
	if lines[5] != lines[1] || lines[8] == lines[1] {
		t.Fatalf("run rule missing or trailing: %q", lines)
	}
	// Newest (files=4) first, then 3; the oldest rows 0..2 are clipped.
	// Centered files values 4 and 3 land under the header's files
	// column. The rows are batches 5 and 4 (Start order), newest first.
	// Rows sit behind the rule; each DONE row is 3 physical lines and
	// only its first carries the identity cells.
	if !strings.Contains(lines[2], "  4  ") || !strings.Contains(lines[6], "  3  ") {
		t.Errorf("newest-first grid rows = %q / %q, want files=4 then files=3", lines[2], lines[6])
	}
	if !strings.HasPrefix(lines[2], " 5  ") || !strings.HasPrefix(lines[6], " 4  ") {
		t.Errorf("run numbers not newest-first batch order: %q / %q", lines[2], lines[6])
	}
}

// TestRunNumbersAreAbsolute pins the # column: a 1-based absolute counter
// of the batches in this monitor session. The display is newest-first and
// clipped to maxRows, so the OLDEST visible row must still show its true
// number — 47 batches with 12 visible shows 36..47, not 1..12.
func TestRunNumbersAreAbsolute(t *testing.T) {
	tbl := New()
	for b := 1; b <= 47; b++ {
		i := tbl.Start(b, int64(b))
		tbl.Finish(i, b, int64(b), int64(b), 0, 0)
	}
	lines := tbl.Render(12, 0)
	if len(lines) != 49 { // header + rule + 12 DONE rows x 3 lines + 11 rules
		t.Fatalf("Render(12) = %d lines, want 49", len(lines))
	}
	if !strings.HasPrefix(lines[0], " #  ") {
		t.Errorf("header missing the # column: %q", lines[0])
	}
	if !strings.HasPrefix(lines[2], "47  ") || !strings.HasPrefix(lines[46], "36  ") { // rows behind the rule, 4 lines each including separator
		t.Errorf("run numbers not absolute: newest %q, oldest visible %q", lines[2], lines[46])
	}
	// Beyond the floor: 101 batches push the column to width 3 and the
	// clip keeps the true numbers (101, 100, 99).
	tbl2 := New()
	for b := 1; b <= 101; b++ {
		i := tbl2.Start(b, int64(b))
		tbl2.Finish(i, b, int64(b), int64(b), 0, 0)
	}
	lines = tbl2.Render(3, 0)
	if len(lines) != 13 { // header + rule + 3 DONE rows x 3 lines + 2 rules
		t.Fatalf("Render(3) = %d lines, want 13", len(lines))
	}
	if !strings.HasPrefix(lines[2], "101 ") || !strings.HasPrefix(lines[10], " 99 ") {
		t.Errorf("3-digit run numbers not absolute: newest %q, oldest visible %q", lines[2], lines[10])
	}
}

// TestFinishZeroTotalRendersZeroPcts pins the 0% guard: a DONE row with
// U+D+R == 0 shows 0% in all three percents instead of dividing by zero.
func TestFinishZeroTotalRendersZeroPcts(t *testing.T) {
	tbl := New()
	i := tbl.Start(1, 1)
	tbl.Finish(i, 1, 1, 0, 0, 0)
	lines := tbl.Render(10, 0) // row renders at index 2: rule sits under the header
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"U:0 (0%)", "D:0 (0%)", "R:0 (0%)"} {
		if !strings.Contains(joined, want) {
			t.Errorf("zero-total DONE row = %q, missing %q", joined, want)
		}
	}
}

func TestRenderNewestFirstWithoutTruncation(t *testing.T) {
	tbl := New()
	a, b := tbl.Start(0, 0), tbl.Start(0, 0)
	tbl.Finish(a, 1, 1, 1, 1, 1)
	tbl.SetPct(b, 0.5)
	lines := tbl.Render(10, 0)
	// b was started after a, so it renders first even untruncated.
	if !strings.Contains(lines[2], "RUNNING") || !strings.Contains(lines[4], "DONE") { // rows sit behind the rule
		t.Errorf("untruncated render not newest-first: %v", lines)
	}
}

func TestRenderWidthTruncates(t *testing.T) {
	tbl := New()
	tbl.Start(0, 0)
	tbl.SetPct(0, 0.5)
	for _, line := range tbl.Render(10, 12) {
		if n := utf8.RuneCountInString(line); n > 12 {
			t.Errorf("line %q exceeds width 12 (%d cells)", line, n)
		}
	}
}

func TestRenderNilTableAndBadMaxRows(t *testing.T) {
	var tbl *Table
	if lines := tbl.Render(5, 80); lines != nil {
		t.Errorf("nil Table Render = %v, want nil", lines)
	}
	if lines := New().Render(0, 80); lines != nil {
		t.Errorf("Render(0) = %v, want nil", lines)
	}
}

func TestTimestampFormat(t *testing.T) {
	tbl := New()
	tbl.Start(0, 0)
	row := tbl.Render(10, 0)[2] // row behind the rule
	// HH:MM:SS column after the run-number column (" #  " is 4 cells).
	if !hhmmss(row[4:12]) {
		t.Errorf("row %q does not carry an HH:MM:SS timestamp after the # column", row)
	}
}

func hhmmss(s string) bool {
	if len(s) < 8 {
		return false
	}
	for i, c := range []byte(s[:8]) {
		switch i {
		case 2, 5:
			if c != ':' {
				return false
			}
		default:
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

// TestConcurrentSetPctAndRender exercises the intended -monitor shape —
// SetPct/Finish from a poll goroutine while Render runs on a ticker — and
// only matters under -race.
func TestConcurrentSetPctAndRender(t *testing.T) {
	tbl := New()
	n := 8
	for i := 0; i < n; i++ {
		tbl.Start(0, 0)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() { // poll goroutine
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			for i := 0; i < n; i++ {
				tbl.SetPct(i, float64(i)/float64(n))
			}
		}
	}()
	for tick := 0; tick < 200; tick++ {
		for _, line := range tbl.Render(3, 40) {
			if utf8.RuneCountInString(line) > 40 {
				t.Fatalf("line %q exceeds width", line)
			}
		}
	}
	close(stop)
	wg.Wait()
}

// TestRenderStyledMaxLinesDropsWholeOldestRows pins the physical-line
// budget: newest rows win, whole oldest rows are dropped (never a partial
// DONE row), at least one row always survives, and the absolute run
// numbers of what survives stay true, including the inter-run rule cost.
func TestRenderStyledMaxLinesDropsWholeOldestRows(t *testing.T) {
	tbl := New()
	for b := 1; b <= 3; b++ {
		i := tbl.Start(b, int64(b))
		tbl.Finish(i, b, int64(b), int64(b), 0, 0)
	}
	// Each additional DONE row costs four lines including its leading rule.
	// A budget below the minimum keeps the newest row's identity line: a
	// single oversized row clips its oldest continuation lines (N2) rather
	// than letting the box push the footer off the terminal.
	for _, c := range []struct{ maxLines, wantLines int }{
		{7, 5}, {8, 5}, {9, 9}, {12, 9}, {13, 13}, {3, 3},
	} {
		lines := tbl.RenderStyledMaxLines(10, c.maxLines, 0, Styles{})
		if len(lines) != c.wantLines {
			t.Fatalf("maxLines %d: RenderStyledMaxLines = %d lines, want %d", c.maxLines, len(lines), c.wantLines)
		}
	}
	// The survivors are the NEWEST rows with their true numbers.
	lines := tbl.RenderStyledMaxLines(10, 10, 0, Styles{})
	if !strings.HasPrefix(lines[2], " 3  ") || !strings.HasPrefix(lines[6], " 2  ") {
		t.Errorf("line budget dropped the wrong rows: %q / %q", lines[2], lines[6])
	}
}

func TestStabilityGateFlips(t *testing.T) {
	g := NewStabilityGate(50 * time.Millisecond)
	mt := time.Now()

	if g.Ready("a.log", 10, mt) {
		t.Fatal("first sighting must be false")
	}
	if g.Ready("a.log", 10, mt) {
		t.Fatal("unchanged but inside the window must be false")
	}
	time.Sleep(60 * time.Millisecond)
	if !g.Ready("a.log", 10, mt) {
		t.Fatal("unchanged and past the window must be true")
	}

	// Changed size resets the window even after a previous stable point.
	if g.Ready("a.log", 11, mt) {
		t.Fatal("changed size must reset to false")
	}
	time.Sleep(20 * time.Millisecond)
	if g.Ready("a.log", 11, mt) {
		t.Fatal("new size must restart its own window (still inside it)")
	}
	time.Sleep(60 * time.Millisecond)
	if !g.Ready("a.log", 11, mt) {
		t.Fatal("new pair stable past window must be true")
	}

	// Changed mtime resets likewise.
	mt2 := mt.Add(time.Second)
	if g.Ready("a.log", 11, mt2) {
		t.Fatal("changed mtime must reset to false")
	}

	// Forget makes the next sighting a first sighting again.
	g.Forget("a.log")
	if g.Ready("a.log", 11, mt2) {
		t.Fatal("after Forget the next Ready must be a first sighting (false)")
	}
	g.Forget("unknown.log") // not pending: no-op
	time.Sleep(60 * time.Millisecond)
	if !g.Ready("a.log", 11, mt2) {
		t.Fatal("re-observed pair must stabilize again after the window")
	}
}

func TestStabilityGateConcurrent(t *testing.T) {
	g := NewStabilityGate(10 * time.Millisecond)
	mt := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				g.Ready("shared.log", 10, mt)
				g.Ready("own.log", int64(w), mt)
			}
		}(w)
	}
	wg.Wait()
	g.Forget("shared.log")
}

// The C: cookies segment mirrors S: — only when > 0, no percentage, one
// plain continuation line after the S: line.
func TestSetCookiesRendersOptionalSegment(t *testing.T) {
	tbl := New()
	i := tbl.Start(7, 2048)
	tbl.Finish(i, 7, 2048, 9, 0, 0, 1)
	tbl.SetCookies(i, 3)
	tbl.rows[i].elapsed = 0
	lines := tbl.Render(10, 0)
	if len(lines) != 7 { // header + rule + U/D/R + S: + C:
		t.Fatalf("Render = %d lines, want header + rule + 5 DONE lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if got := strings.TrimRight(lines[5], " "); !strings.HasSuffix(got, "S:1") {
		t.Errorf("S continuation line: %q", lines[5])
	}
	if trimmed := strings.TrimRight(lines[6], " "); !strings.HasSuffix(trimmed, "C:3") || strings.Contains(trimmed, "%") {
		t.Errorf("C continuation line: %q", lines[6])
	}
}

// A zero cookie count never renders C:; a cookie count alone (no secrets)
// still renders C:; a bad index is a no-op.
func TestSetCookiesZeroAndBadIndex(t *testing.T) {
	tbl := New()
	i := tbl.Start(0, 0)
	tbl.Finish(i, 1, 2, 3, 0, 0, 0)
	tbl.SetCookies(i, 0)
	tbl.rows[i].elapsed = 0
	if lines := tbl.Render(10, 0); strings.Contains(strings.Join(lines, "\n"), "C:") {
		t.Fatalf("zero cookie count must not render C:\n%s", strings.Join(lines, "\n"))
	}
	j := tbl.Start(0, 0)
	tbl.Finish(j, 1, 2, 3, 0, 0, 0)
	tbl.SetCookies(j, 12)
	tbl.rows[j].elapsed = 0
	last := tbl.Render(10, 0)
	joined := strings.Join(last, "\n")
	if !strings.Contains(joined, "C:12") {
		t.Fatalf("cookie-only row must still render C:\n%s", joined)
	}
	tbl.SetCookies(99, 5) // out of range: no-op, no panic
}

func TestFingerprintCoversCookies(t *testing.T) {
	tbl := New()
	i := tbl.Start(0, 0)
	tbl.Finish(i, 1, 2, 3, 4, 5, 0)
	tbl.SetCookies(i, 2)
	with := tbl.Fingerprint()
	tbl.SetCookies(i, 0)
	if tbl.Fingerprint() == with {
		t.Fatal("Fingerprint ignores the cookie count")
	}
}

// TestCount: Count() is the total run-row count — every Start, including
// rows the render clips off (render-time dropping clips a copy; the #
// column numbers rows absolutely). The exit summary's Runs row and the
// session badge read this, so it must equal what the table counts.
func TestCount(t *testing.T) {
	tbl := New()
	if tbl.Count() != 0 {
		t.Fatalf("empty table Count = %d, want 0", tbl.Count())
	}
	for i := 0; i < 25; i++ {
		tbl.Start(1, 64)
	}
	if got := tbl.Count(); got != 25 {
		t.Fatalf("Count after 25 Starts = %d, want 25", got)
	}
	// A clipped render must not remove rows: maxRows 20 over 25 rows.
	if lines := tbl.Render(20, 0); len(lines) == 0 {
		t.Fatal("clipped render produced no lines")
	}
	if got := tbl.Count(); got != 25 {
		t.Fatalf("Count after clipped render = %d, want 25", got)
	}
}
