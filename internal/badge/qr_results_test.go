package badge

// Round 10 (2026-11-26) pins: the sfs badge QR payload is the run's RESULT
// LINES (supersedes basenames-only for sfs; sfu/sfl keep Files). Payload =
// the FIRST result lines up to the byte budget (head), "+N more" marker
// when the run wrote more lines than the payload carries, over-budget
// single line truncated in itself (no marker) — never fail the run.

import (
	"fmt"
	"strings"
	"testing"
)

// qrResultsBudget is the round-9 box's max-version payload budget (v11,
// 251 bytes — the same budget qrBlock feeds).
func qrResultsBudget() int { return 251 }

// TestQRResultsPayloadHead pins the head+marker shape: the first lines in
// write order, "+N more" counting EVERY line written (Total), no marker
// when the payload carries all of them.
func TestQRResultsPayloadHead(t *testing.T) {
	lines := []string{"user1:pass@example.com", "user2:pass@example.com", "user3:pass@example.com"}
	got, ok := qrLinesPayload(lines, 3, qrResultsBudget())
	if !ok {
		t.Fatal("3 short lines must fit")
	}
	if want := strings.Join(lines, "\n"); got != want {
		t.Errorf("full-fit payload:\ngot  %q\nwant %q", got, want)
	}
}

// TestQRResultsPayloadCap pins the cap case: 12 uniform 30-byte lines
// (keep=12 → 371B, keep=11+marker → 348B, keep=8+marker → 255B all over the
// 251 budget; keep=7+marker = 224B) → exactly the first 7 lines + "+5 more".
func TestQRResultsPayloadCap(t *testing.T) {
	lines := make([]string, 12)
	for i := range lines {
		lines[i] = fmt.Sprintf("%030d", i) // 30 bytes each
	}
	got, ok := qrLinesPayload(lines, 12, qrResultsBudget())
	if !ok {
		t.Fatal("cap case must truncate, never fail")
	}
	want := strings.Join(lines[:7], "\n") + "\n+5 more"
	if got != want {
		t.Errorf("cap payload:\ngot  %q\nwant %q", got, want)
	}
	if len(got) > qrResultsBudget() {
		t.Errorf("payload %d exceeds budget %d", len(got), qrResultsBudget())
	}
}

// TestQRResultsPayloadSanitize pins the line sanitation: result lines are
// arbitrary archive bytes — control bytes (CR, NUL, tab, DEL) are stripped,
// invalid UTF-8 becomes U+FFFD, printable UTF-8 passes verbatim.
func TestQRResultsPayloadSanitize(t *testing.T) {
	raw := "user:\x00pass\r\nexample.\tcom\xff\xfe" + string([]rune{'é'}) + "\x7f"
	got, ok := qrLinesPayload([]string{raw}, 1, qrResultsBudget())
	if !ok {
		t.Fatal("one line must fit")
	}
	want := "user:passexample.com\ufffdé" // \xff\xfe is one invalid run → one U+FFFD
	if got != want {
		t.Errorf("sanitized payload:\ngot  %q\nwant %q", got, want)
	}
}

// TestQRResultsPayloadOversizeLine pins the never-fail floor: a single
// over-budget line truncates IN THE LINE (251 bytes, no marker) instead of
// omitting or erroring; the cut never splits a rune.
func TestQRResultsPayloadOversizeLine(t *testing.T) {
	long := strings.Repeat("é", 200) // 400 bytes of 2-byte runes
	got, ok := qrLinesPayload([]string{long}, 1, qrResultsBudget())
	if !ok {
		t.Fatal("oversize line must truncate, never fail")
	}
	if strings.Contains(got, "more") {
		t.Error("oversize-line truncation must carry no +N more marker")
	}
	// The cut is on a rune boundary: 251 would split the 126th 2-byte rune,
	// so the result is 125 runes (250 bytes) of valid UTF-8.
	if len(got) != 250 || len([]rune(got)) != 125 {
		t.Errorf("cut = %d bytes / %d runes, want 250 bytes / 125 runes", len(got), len([]rune(got)))
	}
}

// TestQRResultsNoSourceNoBlock: no lines (or Total 0) → the caller omits
// the QR block; the Files mode is untouched by the Lines check.
func TestQRResultsNoSourceNoBlock(t *testing.T) {
	if _, ok := qrLinesPayload(nil, 0, qrResultsBudget()); ok {
		t.Error("no lines must report ok=false")
	}
	d := sampleQRData()
	d.QR = &QR{Lines: nil, Total: 0}
	if qrHasSource(d) {
		t.Error("nil Lines with Total 0 must not be a payload source")
	}
	d.QR = &QR{Lines: []string{"x"}, Total: 0}
	if qrHasSource(d) {
		t.Error("Lines with Total 0 must not be a payload source")
	}
	d.QR = &QR{Files: []string{"/tmp/in/a.txt"}}
	if !qrHasSource(d) {
		t.Error("Files mode must remain a payload source (sfu/sfl unchanged)")
	}
}

// TestQRBlockResultsMode pins qrBlock end to end on a results badge: the QR
// renders at the FIXED slot (unchanged by the payload mode) and decodes to
// the results payload — covered by TestOpenCVPadBadgeDecodeRoundTrip's
// results-3lines / results-cap cases.
func TestQRBlockResultsMode(t *testing.T) {
	d := sampleQRData()
	d.QR = &QR{Lines: []string{"user1:pass@example.com", "user2:pass@example.com"}, Total: 2}
	bottom := 367
	q := qrBlock(d, bottom, canvasH)
	if q == nil {
		t.Fatal("results-mode QR must render on the light shape")
	}
	if q.X != (canvasW-qrBox)/2 || q.Y != qrTop() || q.Pad != qrBox {
		t.Errorf("results-mode QR at (X=%d Y=%d Pad=%d), want the fixed slot", q.X, q.Y, q.Pad)
	}
}
