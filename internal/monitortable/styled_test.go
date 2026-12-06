package monitortable

import (
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

func probeTable(t *testing.T) *Table {
	t.Helper()
	tbl := New()
	i := tbl.Start(7, 4096)
	tbl.SetPct(i, 0.456)
	j := tbl.Start(9, 1024)
	tbl.Finish(j, 9, 1024, 123, 45, 6)
	tbl.rows[j].elapsed = 0 // deterministic even if the test is descheduled
	k := tbl.Start(3, 512)
	tbl.Stop(k, 3, 512)
	m := tbl.Start(2, 64)
	tbl.Fail(m, 2, 64, 0, 0, 0)
	return tbl
}

// TestRenderStyledZeroMatchesRender pins the zero-value contract: Styles{}
// must render byte-identical to the plain Render path — zero styles add no
// ANSI bytes, and both render paths use the same space gutters.
func TestRenderStyledZeroMatchesRender(t *testing.T) {
	tbl := probeTable(t)
	plain := tbl.Render(10, 0)
	zero := tbl.RenderStyled(10, 0, Styles{})
	if len(plain) != len(zero) {
		t.Fatalf("line count differs: plain %d vs zero %d", len(plain), len(zero))
	}
	for i := range plain {
		if plain[i] != zero[i] {
			t.Errorf("line %d differs:\n plain %q\n  zero %q", i, plain[i], zero[i])
		}
	}
	for _, line := range zero {
		if strings.Contains(line, "\x1b") || strings.Contains(line, "│") {
			t.Errorf("zero Styles leaked styling: %q", line)
		}
	}
}

// TestRenderStyledGrid pins the styled shape: per-status colors all distinct,
// a styled header, muted horizontal rules, and per-letter U/D/R colors.
func TestRenderStyledGrid(t *testing.T) {
	old := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)

	tbl := probeTable(t)
	tbl.rows[0].started = time.Now() // RUNNING 00:00 for the muted-clock pin
	lines := tbl.RenderStyled(10, 0, DefaultStyles())
	// Header/rule, four run blocks (1+1+3+1 lines), three inter-run rules.
	if len(lines) != 11 {
		t.Fatalf("RenderStyled = %d lines, want 11", len(lines))
	}
	for _, i := range []int{3, 5, 9} {
		if lines[i] != lines[1] {
			t.Errorf("line %d is not a complete run separator: %q", i, lines[i])
		}
	}
	if !regexp.MustCompile(`\x1b\[1;`).MatchString(lines[0]) {
		t.Errorf("header not bold/styled: %q", lines[0])
	}

	sgr := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	colors := func(line string) []string {
		var out []string
		for _, s := range sgr.FindAllString(line, -1) {
			if s == "\x1b[0m" { // ignore resets
				continue
			}
			out = append(out, s)
		}
		return out
	}
	eq := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}
	// Rows in render order behind the rule: FAILED, STOPPED, the DONE
	// row's U/D/R lines, RUNNING (newest first). Only each row's first
	// physical line carries the status cell.
	failed, stopped, done, running := colors(lines[2]), colors(lines[4]), colors(lines[6]), colors(lines[10])
	if eq(running, done) || eq(running, failed) || eq(done, failed) || eq(stopped, running) ||
		eq(stopped, done) || eq(stopped, failed) {
		t.Errorf("status colors not distinct per status:\nrunning %v\ndone %v\nfailed %v\nstopped %v",
			running, done, failed, stopped)
	}
	for i, line := range lines {
		if n := strings.Count(line, "│"); n != 0 {
			t.Errorf("line %d has %d separators, want none: %q", i, n, line)
		}
	}
	// DONE row letters each carry their own style on their own physical
	// line; the running row's data cell ("45.6%") must not pick up letter
	// colors. The DONE cell is the new per-counter format, with percents
	// of the row's own U+D+R total.
	if got := stripANSI(lines[6]); !strings.Contains(got, "U:123 (71%)") {
		t.Errorf("DONE row U line not in the per-counter format: %q", got)
	}
	if got := stripANSI(lines[7]); !strings.Contains(got, "D:45 (26%)") {
		t.Errorf("DONE row D line not in the per-counter format: %q", got)
	}
	if got := stripANSI(lines[8]); !strings.Contains(got, "R:6 (3%)") {
		t.Errorf("DONE row R line not in the per-counter format: %q", got)
	}
	if !regexp.MustCompile(`\x1b\[[0-9;]*mU`).MatchString(lines[6]) ||
		!regexp.MustCompile(`\x1b\[[0-9;]*mD`).MatchString(lines[7]) ||
		!regexp.MustCompile(`\x1b\[[0-9;]*mR`).MatchString(lines[8]) {
		t.Errorf("DONE row data letters not individually styled: %q", lines[6:9])
	}
	// Digits, colons, parens, % and spaces render plain: the U fragment
	// closes, then ":123 (71%)" stays unstyled to end of line.
	if !regexp.MustCompile(`mU\x1b\[0m:123 \(71%\)`).MatchString(lines[6]) {
		t.Errorf("DONE data digits not plain (only U/D/R letters styled): %q", lines[6])
	}
	if st := DefaultStyles(); !strings.Contains(lines[6], st.StatusDone.Render("DONE")+st.Sep.Render(" 00:00")) {
		t.Errorf("DONE duration must follow the colored label in muted style: %q", lines[6])
	}
	if st := DefaultStyles(); !strings.Contains(lines[10], st.StatusRunning.Render("RUNNING")+st.Sep.Render(" 00:00")) {
		t.Errorf("RUNNING duration must follow the colored label in muted style: %q", lines[10])
	}
	if got := stripANSI(lines[10]); !strings.Contains(got, "45.6%") {
		t.Errorf("running data cell missing pct: %q", got)
	}
}

// TestRenderStyledTruncatesByDisplayWidth pins that styled output respects
// width in display cells: ANSI bytes never count toward the cut.
func TestRenderStyledTruncatesByDisplayWidth(t *testing.T) {
	old := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)

	tbl := probeTable(t)
	for _, line := range tbl.RenderStyled(10, 30, DefaultStyles()) {
		if got := stripANSI(line); len([]rune(got)) > 30 {
			t.Errorf("styled line display width %d exceeds 30: %q", len([]rune(got)), got)
		}
	}
	// Zero styles: same plain truncation as Render (width is display
	// cells — the header rule is multibyte).
	for _, line := range tbl.RenderStyled(10, 30, Styles{}) {
		if n := utf8.RuneCountInString(line); n > 30 {
			t.Errorf("zero-styled line %q exceeds width 30 (%d cells)", line, n)
		}
	}
}

// TestFingerprintExcludesLivePctStaysStable pins the pipe change-detection
// key: SetPct must never change the Fingerprint (styling lives outside it).
func TestFingerprintExcludesLivePctStaysStable(t *testing.T) {
	tbl := New()
	i := tbl.Start(1, 1)
	before := tbl.Fingerprint()
	tbl.SetPct(i, 0.9)
	if got := tbl.Fingerprint(); got != before {
		t.Errorf("SetPct changed Fingerprint: %q -> %q", before, got)
	}
}

func TestFailedReasonRendersPlainAndFingerprintTracksIt(t *testing.T) {
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)
	tbl := New()
	i := tbl.Start(1, 0)
	tbl.Fail(i, 1, 0, 0, 0, 0, "no ULP")
	fp := tbl.Fingerprint()
	st := DefaultStyles()
	for _, width := range []int{0, 49, 47} {
		plain, styled := tbl.Render(1, width)[2], tbl.RenderStyled(1, width, st)[2]
		// Strip-parity holds at every width; the reason is visible in full
		// only where the row fits (the elapsed suffix legitimately narrows
		// the reason's truncated tail at the pinned narrow widths).
		if stripANSI(styled) != plain {
			t.Errorf("width %d: reason should stay plain: %q vs %q", width, styled, plain)
		}
		if width == 0 && (!strings.Contains(styled, "no U") ||
			!strings.HasSuffix(strings.TrimRight(plain, " "), "FAILED 00:00  no ULP")) {
			t.Errorf("failed reason and status cells are misaligned: %q", plain)
		}
	}
	tbl.Fail(i, 1, 0, 0, 0, 0, "bad archive")
	if tbl.Fingerprint() == fp {
		t.Fatal("reason absent from stable fingerprint")
	}
	tbl.Stop(i, 1, 0)
	if row := tbl.Render(1, 0)[2]; strings.Contains(row, "bad archive") {
		t.Errorf("STOPPED row got a failure reason: %q", row)
	}
}

func stripANSI(s string) string {
	return regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`).ReplaceAllString(s, "")
}

// The styled grid is width-neutral versus the plain grid: every styled line
// strips to EXACTLY its plain line. A styled join wider than the plain
// two-space join (" │ " = 3 cells) made styled grids 5 cells wider than the
// box budget computed for the plain shape and truncated the DONE cell's tail
// (sfl's 66-cell box) — this pin is the invariant lock against a recurrence.
func TestStyledGridWidthNeutralVersusPlain(t *testing.T) {
	// Force a real profile so the comparison exercises styled output.
	old := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)
	tbl := New()
	tbl.Start(2, 4096)
	tbl.Finish(0, 2, 4096, 1234, 567, 56)
	tbl.Start(1, 10)
	tbl.SetPct(1, 0.456)
	tbl.SetStep(1, "deduping")
	plain := tbl.Render(10, 66)
	styled := tbl.RenderStyled(10, 66, DefaultStyles())
	if len(plain) != len(styled) {
		t.Fatalf("styled grid has %d lines, plain %d", len(styled), len(plain))
	}
	for i := range plain {
		if got := stripANSI(styled[i]); got != plain[i] {
			t.Errorf("line %d styled geometry differs:\n got %q\nwant %q", i, got, plain[i])
		}
	}
}
