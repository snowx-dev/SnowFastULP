package monitortable

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTableFillsBodyWithSixColumns(t *testing.T) {
	tbl := New()
	i := tbl.Start(1, 12)
	tbl.Finish(i, 1, 12, 123, 45, 6)
	wide := tbl.Render(10, 72)
	for _, width := range []int{72, 66, 62, 61, 52, 24, 23, 16, 14, 8, 7, 72} {
		lines := tbl.Render(10, width)
		for _, line := range lines {
			if got := utf8.RuneCountInString(line); got != width {
				t.Errorf("body %d: line is %d cells: %q", width, got, line)
			}
		}
		if width >= 60 {
			if got := strings.Fields(lines[0]); !slices.Equal(got, []string{"#", "time", "files", "size", "status", "data"}) {
				t.Errorf("body %d: want six headers: %q", width, got)
			}
			if !strings.Contains(lines[2], "DONE 00:00") {
				t.Errorf("body %d: DONE duration absent: %q", width, lines[2])
			}
			dataCol := strings.Index(lines[0], "data")
			for i, text := range []string{"U:123 (71%)", "D:45 (26%)", "R:6 (3%)"} {
				if strings.Index(lines[2+i], text) != dataCol {
					t.Errorf("body %d: %q not in same column as data: %q", width, text, lines[2+i])
				}
			}
		}
		if width == 72 && !slices.Equal(lines, wide) {
			t.Errorf("returning to original width changed geometry: %q vs %q", lines, wide)
		}
	}
}

func TestRunTimeFreezesAtFinish(t *testing.T) {
	tbl := New()
	done := tbl.Start(1, 10)
	// Simulate a 61-second batch without holding the monitor test open.
	tbl.rows[done].started = time.Now().Add(-61 * time.Second)
	live := tbl.Fingerprint()
	tbl.SetPct(done, .25)
	tbl.SetStep(done, "extracting")
	if got := tbl.Fingerprint(); got != live {
		t.Fatal("live progress changed fingerprint")
	}
	tbl.Finish(done, 1, 10, 1, 2, 3)
	frozen := tbl.Fingerprint()
	lines := tbl.Render(10, 0)
	if !strings.HasSuffix(strings.TrimSpace(lines[0]), "data") || !strings.Contains(lines[2], "DONE 01:01") {
		t.Fatalf("frozen duration not in DONE status: %q", lines)
	}
	dataCol := strings.Index(lines[0], "data")
	for _, line := range lines[3:] {
		if len(line) < dataCol || strings.TrimSpace(line[:dataCol]) != "" {
			t.Errorf("identity cells on continuation: %q", line)
		}
	}
	// Simulate a later render without waiting. Changing the start now
	// must not alter the independently stored runtime.
	tbl.rows[done].started = tbl.rows[done].started.Add(-time.Hour)
	if !strings.Contains(tbl.Render(10, 0)[2], "DONE 01:01") {
		t.Fatal("DONE run time advanced after finish")
	}
	if frozen == live {
		t.Fatal("DONE transition did not change fingerprint")
	}
	before := tbl.Fingerprint()
	tbl.rows[done].elapsed++
	if tbl.Fingerprint() == before {
		t.Error("fingerprint did not include stored elapsed")
	}
}

func TestFormatRunTimeBoundaries(t *testing.T) {
	d := 24 * time.Hour
	for _, tc := range []struct {
		elapsed time.Duration
		want    string
	}{
		{-time.Second, "00:00"}, {time.Millisecond, "00:00"}, {time.Second, "00:01"},
		{time.Minute, "01:00"}, {time.Hour - time.Second, "59:59"}, {time.Hour, "01:00:00"},
		{d - time.Second, "23:59:59"}, {d, "01:00:00:00"}, {123*d + 2*time.Hour, "123:02:00:00"},
	} {
		if got := formatRunTime(tc.elapsed); got != tc.want {
			t.Errorf("runtime for %s: got %q, want %q", tc.elapsed, got, tc.want)
		}
	}
}

func TestDoneDurationFitsWholeOrIsAbsent(t *testing.T) {
	tbl := New()
	a := tbl.Start(1, 10)
	tbl.Finish(a, 1, 10, 1, 2, 3)
	tbl.rows[a].elapsed = 12 * 24 * time.Hour
	b := tbl.Start(1, 10)
	tbl.Finish(b, 1, 10, 1, 2, 3)
	tbl.rows[b].elapsed = time.Second
	for _, width := range []int{37, 38, 40, 55, 58, 60, 66, 80, 100, 0} {
		lines := tbl.Render(2, width)
		for i, tc := range []struct {
			clock string
			line  string
			fits  bool
		}{
			{" 00:01", lines[2], width == 0 || width >= 57}, // "DONE 00:01"=10 fits status 11 at 58,
			{" 12:00:00:00", lines[6], width == 0 || width >= 80},
		} {
			_, tail, found := strings.Cut(tc.line, "DONE")
			if !found || strings.HasPrefix(tail, tc.clock) != tc.fits || (!tc.fits && strings.HasPrefix(tail, tc.clock[:3])) {
				t.Errorf("width %d row %d: want DONE with whole clock=%t, got %q", width, i, tc.fits, tc.line)
			}
		}
	}
}

func TestRunningDurationLiveAndFitsWholeOrIsAbsent(t *testing.T) {
	tbl := New()
	i := tbl.Start(1, 10)
	tbl.rows[i].started = time.Now().Add(-61 * time.Second)
	fp := tbl.Fingerprint()
	lines := tbl.Render(10, 0)
	if !strings.Contains(lines[2], "RUNNING 01:01") {
		t.Fatalf("live RUNNING clock missing: %q", lines[2])
	}
	if tbl.Fingerprint() != fp {
		t.Fatal("live RUNNING clock changed Fingerprint")
	}
	tbl.Finish(i, 1, 10, 1, 0, 0)
	if !strings.Contains(tbl.Render(10, 0)[2], "DONE 01:01") {
		t.Fatal("Finish did not lock ~61s into DONE clock")
	}
	// Whole-or-absent on a fresh RUNNING row: "RUNNING 00:00"=13 cells; status=13 at 60–66.
	j := tbl.Start(1, 10)
	tbl.rows[j].started = time.Now()
	for _, width := range []int{59, 60, 66, 70, 80, 0} {
		line := tbl.Render(10, width)[2] // newest-first → RUNNING
		_, tail, found := strings.Cut(line, "RUNNING")
		fits := width == 0 || width >= 60
		if !found || strings.HasPrefix(tail, " 00:00") != fits || (!fits && strings.HasPrefix(tail, " 00")) {
			t.Errorf("width %d: want RUNNING with whole clock=%t, got %q", width, fits, line)
		}
		if width > 0 {
			for _, l := range tbl.Render(10, width) {
				if n := utf8.RuneCountInString(l); n != width {
					t.Errorf("width %d line len %d: %q", width, n, l)
				}
			}
		}
	}
}

func TestFixedColumnStartsAcrossRowsAndResize(t *testing.T) {
	tbl := New()
	const width = 66
	header := tbl.Render(10, width)[0]
	check := func(maxRows, maxLines int, tokens ...string) {
		t.Helper()
		lines := tbl.RenderStyledMaxLines(maxRows, maxLines, width, Styles{})
		if lines[0] != header {
			t.Errorf("viewport reflowed: %q -> %q", header, lines[0])
		}
		for i, token := range tokens {
			if col := strings.Index(header, "data"); col >= 0 && !strings.HasPrefix(lines[2+i][col:], token) {
				t.Errorf("data column moved or truncated: %q (want %q at %d)", lines[2+i], token, col)
			}
		}
	}
	i := tbl.Start(7, 4096)
	check(10, 0, "0.0%")
	tbl.SetPct(i, 1)
	tbl.SetStep(i, "parsing")
	check(10, 0, "100.0% (parsing)")
	tbl.SetStep(i, "upgrading-library")
	check(10, 0, "100.0% (upgrading…")
	tbl.Finish(i, 32768, 1048576000, 123456789, 45345, 6)
	// item 32: comma'd recap. At the 66-cell budget the comma'd 9-digit U
	// cell (20 cells) outgrows the 18-cell data column, so the share drops
	// by the designed degrade order (count first); D/R still carry theirs.
	check(10, 0, "U:123,456,789", "D:45,345 (0%)", "R:6 (0%)")
	j := tbl.Start(5, 8192)
	tbl.Fail(j, 5, 8192, 0, 0, 0, "no lines")
	check(10, 0, "no lines")
	k := tbl.Start(3, 128)
	tbl.Stop(k, 3, 128)
	check(10, 0, "-")
	check(1, 0, "-")
	check(10, 3, "-")
	_ = tbl.Render(10, 25)
	_ = tbl.Render(10, 0) // a wider plain high-water mark must not affect TTY geometry
	check(10, 0, "-")
}

func TestFixedNumericOverflowKeepsFullPlainValues(t *testing.T) {
	tbl := New()
	tbl.rows = make([]row, 9999)
	i := tbl.Start(1000000, math.MaxInt64)
	tbl.Finish(i, 1000000, math.MaxInt64, 1000000000000000000, 0, 0)
	for _, tc := range []struct {
		width int
		want  []string
	}{
		{66, []string{"   …", "  …  ", "       …", "U:… (100%)"}},
		{0, []string{"10000", "1000000", "8192.0 PB", "U:1,000,000,000,000,000,000 (100%)"}},
	} {
		row := tbl.Render(1, tc.width)[2]
		for _, token := range tc.want {
			if !strings.Contains(row, token) {
				t.Errorf("width %d: missing %q: %q", tc.width, token, row)
			}
		}
	}
}

func TestFilesCenteredAndSizeRightAligned(t *testing.T) {
	for _, tc := range []struct {
		width int
		want  []string
	}{
		{66, []string{"  1  ", " 22  ", " 333 ", "4444 ", "55555"}},
		{0, []string{"  1   ", "  22  ", " 333  ", " 4444 ", "55555 "}},
	} {
		tbl := New()
		if tc.width == 0 {
			tbl.Start(600000, 999)
			_ = tbl.Render(1, 0) // grow the plain files budget to an even six cells
		}
		for i, files := range []int{1, 22, 333, 4444, 55555} {
			idx := tbl.Start(files, 12)
			tbl.Finish(idx, files, 12, 1, 0, 0)
			lines := tbl.Render(1, tc.width)
			hdr, row := lines[0], lines[2]
			start := strings.Index(hdr, "files")
			sizeRight := strings.Index(hdr, "size") + len("size")
			end := start + len(tc.want[i])
			if len(row) < end || row[start:end] != tc.want[i] {
				t.Errorf("width %d files %d: cells %q want %q", tc.width, files, row, tc.want[i])
			}
			if want := fmt.Sprintf("%*s", sizeRight-end-2, "12 B"); row[end+2:sizeRight] != want {
				t.Errorf("width %d size right edge: %q want %q", tc.width, row[end+2:sizeRight], want)
			}
			if strings.TrimSpace(lines[3][start:end]) != "" {
				t.Errorf("files on continuation: %q", lines[3])
			}
		}
	}
}

// N2 (2026-11-29): a single oversized DONE row (U/D/R+S+C = 5 data lines)
// must clip its OLDEST continuation lines down to the line budget instead
// of rendering whole — the box must never push the footer off a tiny
// terminal (the whole-row clip can't help; one row always renders).
func TestRenderStyledMaxLinesClipsSingleOversizedRow(t *testing.T) {
	tbl := New()
	i := tbl.Start(2, 700)
	tbl.Finish(i, 2, 700, 2, 1, 0)
	tbl.rows[i].s = 2
	tbl.rows[i].ck = 2
	// maxLines 6 = hdr + rule + identity + D/R/S: C clips first.
	lines := tbl.RenderStyledMaxLines(10, 6, 66, DefaultStyles())
	if n := len(lines); n != 6 {
		t.Fatalf("maxLines 6: got %d physical lines, want 6:\n%s", n, strings.Join(lines, "\n"))
	}
	if strings.Contains(strings.Join(lines, "\n"), "C:2") {
		t.Errorf("C:2 must clip before the footer at maxLines 6:\n%s", strings.Join(lines, "\n"))
	}
	if !strings.Contains(lines[5], "S:2") {
		t.Errorf("S:2 must survive the maxLines 6 clip:\n%s", strings.Join(lines, "\n"))
	}
	// maxLines 4 = hdr + rule + identity + D: R/S/C all clip.
	lines = tbl.RenderStyledMaxLines(10, 4, 66, DefaultStyles())
	if n := len(lines); n != 4 {
		t.Fatalf("maxLines 4: got %d physical lines, want 4:\n%s", n, strings.Join(lines, "\n"))
	}
	for _, gone := range []string{"R:", "S:", "C:"} {
		if strings.Contains(strings.Join(lines, "\n"), gone) {
			t.Errorf("%s line must clip at maxLines 4:\n%s", gone, strings.Join(lines, "\n"))
		}
	}
}
