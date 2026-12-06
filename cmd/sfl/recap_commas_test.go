package main

import (
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// Item-32 comma-parity fold (sfl exit recap): the exit-recap counters must
// render comma-grouped through the SHARED monitortable.FormatCount — the same
// formatter every multiline monitor recap cell uses. sfl's local copy had
// grouped since v0.3 (536cc3b) but drifted from the shared helper on
// negatives (formatInt(-999) rendered "-,999"); routing closes that drift.

// TestFormatIntMatchesSharedFormatCount pins the routing itself: sfl's
// formatInt must be byte-identical to the shared formatter over the whole
// magnitude/sign range (the -999 arm was RED at the pre-routing base).
func TestFormatIntMatchesSharedFormatCount(t *testing.T) {
	for _, n := range []int{
		-1234567890123, -1234567890, -12345678, -1234567, -1234, -999, -100, -1,
		0, 1, 12, 123, 999, 1000, 1234, 123456, 1234567, 12345678, 1234567890, 1234567890123,
	} {
		if got, want := formatInt(n), monitortable.FormatCount(int64(n)); got != want {
			t.Fatalf("formatInt(%d) = %q, shared FormatCount = %q — sfl exit-recap counts must render through the shared formatter", n, got, want)
		}
	}
	if got := formatInt(1234567); got != "1,234,567" {
		t.Fatalf("formatInt(1234567) = %q, want comma-grouped \"1,234,567\"", got)
	}
	if got := formatInt(-999); got != "-999" {
		t.Fatalf("formatInt(-999) = %q, want %q", got, "-999")
	}
	// formatLibraryCount's sub-compact band (<1M) delegates to formatInt, so
	// it inherits the routing; the shared-formatter band boundary keeps its
	// compact form above.
	if got := formatLibraryCount(999_999); got != "999,999" {
		t.Fatalf("formatLibraryCount(999999) = %q, want comma-grouped \"999,999\"", got)
	}
}

// TestRecapCountRowsCommaGrouped7Digit pins the one-shot exit-recap rows:
// 7-digit counts render comma-grouped, never bare.
func TestRecapCountRowsCommaGrouped7Digit(t *testing.T) {
	stats := sflog.ExtractStats{
		ArchivesScanned: 1234567,
		Credentials:     2345678,
		Emitted:         1234567,
		Duplicates:      12,
	}
	plain := stripANSI(strings.Join(recapCountRows(stats, 1234567, nil, nil), "\n"))
	for _, want := range []string{"1,234,567 archives", "2,345,678 parsed", "1,234,567", "entries"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("recap missing comma-grouped %q:\n%s", want, plain)
		}
	}
	// The Unique row interleaves the share paren between count and noun:
	// "1,234,567 (52.6%) entries" — pin the exact row shape, not the phrase.
	if !strings.Contains(plain, "1,234,567 (52.6%) entries") {
		t.Fatalf("Unique row shape drifted:\n%s", plain)
	}
	if strings.Contains(plain, "1234567") || strings.Contains(plain, "2345678") {
		t.Fatalf("recap carries a bare 7-digit count:\n%s", plain)
	}
}

// TestLibraryTotalBoxCommaGrouped7Digit pins the standalone library headline
// box: the 7-digit line total renders comma-grouped inside the box.
func TestLibraryTotalBoxCommaGrouped7Digit(t *testing.T) {
	plain := stripANSI(strings.Join(libraryTotalBox(1234567, 80), "\n"))
	if !strings.Contains(plain, "1,234,567") || !strings.Contains(plain, "lines in library") {
		t.Fatalf("library total box missing comma-grouped 7-digit total:\n%s", plain)
	}
	if strings.Contains(plain, "1234567") {
		t.Fatalf("library total box carries a bare 7-digit count:\n%s", plain)
	}
}

// TestMonitorSummaryLinesCommaGrouped7Digit pins the monitor session's exit
// summary box (summaryLines): 7-digit session counters render comma-grouped.
func TestMonitorSummaryLinesCommaGrouped7Digit(t *testing.T) {
	prevCookies := cookieRecapActive
	cookieRecapActive = false
	defer func() { cookieRecapActive = prevCookies }()
	totals := &monitorTotals{}
	totals.addRun("a.zip", 1234567, 12, 3, envStats{}, cookieStats{})
	plain := stripANSI(strings.Join(totals.summaryLines(95*time.Second, 80, 1, "", ""), "\n"))
	for _, want := range []string{"Unique", "1,234,567", "15 lines", "3 rejected"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("monitor summary missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "1234567") {
		t.Fatalf("monitor summary carries a bare 7-digit count:\n%s", plain)
	}
}

// TestRecap7DigitRowsFitBoxWidth is the worst-case-width pin: a recap whose
// every count is 7 digits renders FULL at the 80-col recap width (the +2
// columns the commas add never reach the trim band — boxInner(80) = 70 vs a
// 30-col worst row). The pinch arm documents the observed narrow-width
// behavior: sfl's recap box has NO comma-drop fallback (item 32's rule lives
// in the monitortable layout); its box machinery ellipsizes over-wide rows
// (trim is item 23/25/31/40 territory — pinned here as-is, not changed).
func TestRecap7DigitRowsFitBoxWidth(t *testing.T) {
	stats := sflog.ExtractStats{
		ArchivesScanned: 1234567,
		Credentials:     1234567,
		Emitted:         1234567,
		Duplicates:      12,
	}
	body := recapCountRows(stats, 1234567, nil, nil)
	full := stripANSI(strings.Join(sflGradientBox(body, 80, gradStart, gradEnd), "\n"))
	if strings.Contains(full, "…") {
		t.Fatalf("7-digit recap row ellipsized at the 80-col recap width:\n%s", full)
	}
	if !strings.Contains(full, "1,234,567 parsed") {
		t.Fatalf("7-digit recap value lost at the recap width:\n%s", full)
	}
	pinch := stripANSI(strings.Join(sflGradientBox(body, 28, gradStart, gradEnd), "\n"))
	if !strings.Contains(pinch, "…") {
		t.Fatalf("pinch-width arm expected the box's ellipsis trim (no comma-drop fallback exists):\n%s", pinch)
	}
}
