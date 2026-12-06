package monitortable

import (
	"regexp"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// SetWarn pins (2026-11-30 monitor run-status UX; data shape re-aimed
// 2026-12-05, upstream issue #2): a DONE row tinted orange by a top-level
// archive issue keeps the GREEN data shape — U on the identity data cell,
// D/R/S/C below, styled like a plain DONE row — and the typed reason never
// renders in the table (it lives in the issue log + debug).

func warnTable(t *testing.T) *Table {
	t.Helper()
	tbl := New()
	i := tbl.Start(2, 420)
	tbl.Finish(i, 1, 188, 1, 0, 0)
	tbl.SetWarn(i, "password?")
	tbl.rows[i].elapsed = 0 // deterministic even if the test is descheduled
	return tbl
}

func TestSetWarnKeepsGreenDataShape(t *testing.T) {
	lines := warnTable(t).Render(10, 0)
	out := strings.Join(lines, "\n")
	if !strings.Contains(out, "DONE") {
		t.Fatalf("orange DONE row must render the status token:\n%s", out)
	}
	if strings.Contains(out, "password?") {
		t.Fatalf("the typed reason must not render in the table:\n%s", out)
	}
	// U rides the identity line (warnTable uses width 10, so the identity
	// line is lines[2]); D/R stay as continuation lines.
	if !strings.Contains(lines[2], "U:1 (100%)") {
		t.Fatalf("U must render on the identity line like a green DONE row:\n%s", out)
	}
	for _, cell := range []string{"D:0 (0%)", "R:0 (0%)"} {
		if !strings.Contains(out, cell) {
			t.Fatalf("the dropped reason must not drop the stats:\n%s", out)
		}
	}
	if strings.Contains(out, "FAILED") {
		t.Fatalf("the status token stays DONE:\n%s", out)
	}
}

func TestSetWarnAmberStyledToken(t *testing.T) {
	old := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)
	out := strings.Join(warnTable(t).RenderStyled(10, 0, DefaultStyles()), "\n")
	// The warn token renders in the palette's amber (ANSI 214), not the
	// green DONE tone (82). Probed SGR form (termenv TrueColor keeps the
	// 256-color encoding of AdaptiveColor): \x1b[38;5;214mDONE\x1b[0m.
	if !strings.Contains(out, "\x1b[38;5;214mDONE\x1b[0m") {
		t.Fatalf("orange DONE token must render in the amber color:\n%q", out)
	}
	if regexp.MustCompile(`\x1b\[38;5;82mDONE`).MatchString(out) {
		t.Fatalf("warn token must not render in the green DONE color:\n%q", out)
	}
}

func TestSetWarnStatsStyledLikeDone(t *testing.T) {
	old := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)

	// The owner's fixture numbers: a warn DONE row and a plain DONE row
	// with identical counters must render the U/D/R/S cells with the
	// identical per-letter styles — the amber stays on the status cell
	// never on the stats (the reason no longer renders at all, issue #2).
	build := func(warn bool) []string {
		tbl := New()
		i := tbl.Start(2, 420)
		tbl.Finish(i, 1, 420, 2671, 1216031, 43297, 755)
		if warn {
			tbl.SetWarn(i, "password?")
		}
		tbl.rows[i].elapsed = 0
		return tbl.RenderStyled(10, 0, DefaultStyles())
	}
	// The styled fragment of the first line carrying `tok` (e.g.
	// "2,671 (0%)" or the percent-less "755"): the colored letter plus
	// the plain count text after it.
	frag := func(lines []string, tok string) string {
		re := regexp.MustCompile(`\x1b\[[0-9;]*m[UDRS]\x1b\[0m:` + regexp.QuoteMeta(tok))
		for _, l := range lines {
			if m := re.FindString(l); m != "" {
				return m
			}
		}
		return ""
	}
	plain, warned := build(false), build(true)
	for _, tok := range []string{"2,671 (0%)", "1,216,031 (96%)", "43,297 (3%)", "755"} {
		want := frag(plain, tok)
		if want == "" {
			t.Fatalf("plain DONE row must carry a styled %q cell", tok)
		}
		if got := frag(warned, tok); got != want {
			t.Errorf("warn row %q cell style %q != plain DONE style %q", tok, got, want)
		}
	}
}

func TestSetWarnGuards(t *testing.T) {
	tbl := New()
	tbl.SetWarn(0, "nope")  // out of range: no-op, no panic
	tbl.SetWarn(-1, "nope") // negative: no-op
	i := tbl.Start(1, 10)
	tbl.SetWarn(i, "nope") // RUNNING row: no-op
	if tbl.rows[i].warn {
		t.Fatalf("SetWarn must only tint DONE rows")
	}
	tbl.Stop(i, 1, 10)
	tbl.SetWarn(i, "nope") // STOPPED row: no-op
	if tbl.rows[i].warn {
		t.Fatalf("SetWarn must only tint DONE rows")
	}
}

func TestSetWarnFitsBudgetAndTruncatesNarrow(t *testing.T) {
	// At the 66-cell design budget the U cell (identity line) and every
	// stat render whole; the reason never appears.
	at66 := warnTable(t).Render(10, 66)
	if !strings.Contains(at66[2], "DONE 00:00") || !strings.Contains(at66[2], "U:1 (100%)") {
		t.Fatalf("at the 66-cell budget the identity line carries DONE + U:\n%s", strings.Join(at66, "\n"))
	}
	for _, cell := range []string{"D:0 (0%)", "R:0 (0%)"} {
		if !strings.Contains(strings.Join(at66, "\n"), cell) {
			t.Fatalf("at the 66-cell budget every stat renders:\n%s", strings.Join(at66, "\n"))
		}
	}
	// Narrow terminals never render the reason at all (dropped, issue #2):
	// not once, not truncated, not duplicated.
	narrow := strings.Join(warnTable(t).Render(10, 44), "\n")
	if strings.Count(narrow, "password") != 0 {
		t.Fatalf("the reason must never render, even clipped:\n%s", narrow)
	}
	if !strings.Contains(narrow, "DONE") {
		t.Fatalf("the status token stays DONE even clipped:\n%s", narrow)
	}
}
