package main

// Idle ingested-box waiting text (item 40, 2026-12-03 owner pick): the
// empty idle box keeps item 31's `Waiting for next ingest…` swap but with
// ONE static fg color — the breathing animation (hue travel + brightness
// envelope) is removed. RED-first pins: the across-elapsed byte-identity
// and static-color assertions FAIL at tip ee0a586 while the color
// breathes; the item-31 semantics guards stay true by design (swap only
// when EMPTY idle; running arms byte-identical to the plain body; standing
// names keep the list). Every color-byte assertion forces the TrueColor
// profile — under `go test` termenv auto-detects Ascii and styled helpers
// render NO escape codes, so color pins would pass vacuously.

import (
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/lucasb-eyer/go-colorful"
	"github.com/muesli/termenv"
)

// nearHex asserts got within tol (max per-channel, 0-255) of want.
func nearHex(t *testing.T, got colorful.Color, want string, tol int) {
	t.Helper()
	w, err := colorful.Hex(want)
	if err != nil {
		t.Fatalf("bad want hex %q: %v", want, err)
	}
	dr := int(math.Abs(got.R*255 - w.R*255))
	dg := int(math.Abs(got.G*255 - w.G*255))
	db := int(math.Abs(got.B*255 - w.B*255))
	if dr > tol || dg > tol || db > tol {
		t.Fatalf("color out of tolerance: got %s, want %s (d=%d,%d,%d tol %d)",
			got.Hex(), want, dr, dg, db, tol)
	}
}

// fgColor24 extracts the row's leading 24-bit fg SGR as a colorful.Color.
// The idle title carries exactly one fg span + text + reset; anything else
// fails the pin, not the parse.
func fgColor24(t *testing.T, row string) (colorful.Color, bool) {
	t.Helper()
	m := regexp.MustCompile(`^\x1b\[38;2;(\d+);(\d+);(\d+)m`).FindStringSubmatch(row)
	if m == nil {
		return colorful.Color{}, false
	}
	var ch [3]float64
	for i := 1; i <= 3; i++ {
		v, err := strconv.Atoi(m[i])
		if err != nil {
			t.Fatalf("bad SGR channel %q: %v", m[i], err)
		}
		ch[i-1] = float64(v) / 255
	}
	return colorful.Color{R: ch[0], G: ch[1], B: ch[2]}, true
}

func TestMonitorIdleWaitingTextSwapsAtIdle(t *testing.T) {
	// The empty idle box shows the waiting text instead of a dead muted
	// Ingested (item 31 swap, kept by item 40).
	body := monitorIngestedBodyIdle(nil, false, 66)
	if len(body) != monitorIngestedSlots+1 {
		t.Fatalf("body must stay %d lines, got %d", monitorIngestedSlots+1, len(body))
	}
	plain := ansi.Strip(body[0])
	if !strings.Contains(plain, "Waiting for next ingest…") {
		t.Fatalf("idle-empty box must show the waiting text, got %q", plain)
	}
	if strings.Contains(plain, "Ingested") {
		t.Fatalf("idle-empty box must drop the Ingested title, got %q", plain)
	}
	for i, ln := range body[1:] {
		if s := ansi.Strip(ln); s != "" {
			t.Fatalf("slot %d must stay blank, got %q", i+1, s)
		}
	}
	// Names standing between batches keep the Ingested list (item 22/28
	// persistence): no waiting text, no swap.
	kept := monitorIngestedBodyIdle([]string{"a.txt"}, false, 66)
	keptPlain := ansi.Strip(kept[0])
	if !strings.Contains(keptPlain, "Ingested") || strings.Contains(keptPlain, "Waiting") {
		t.Fatalf("standing names must keep the Ingested list, got %q", keptPlain)
	}
	if !strings.Contains(ansi.Strip(kept[1]), "a.txt") {
		t.Fatalf("standing names must stay listed, got %q", ansi.Strip(kept[1]))
	}
	// The swap is clock-free (item 40): the title is exactly ONE static
	// render — monitorIdleWaitingStyle's bytes, byte-identical every call.
	// RED-first proven at tip ee0a586 in the pre-change 3-arg shape: the
	// same identity asserted across elapsed values failed there naming the
	// breathing colors (the TrueColor profile is REQUIRED for color-byte
	// assertions — under `go test` the default Ascii profile strips the
	// escapes and the identity passed vacuously).
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)
	want := monitorIdleWaitingStyle.Render(monitorIdleWaitingText)
	if got := monitorIngestedBodyIdle(nil, false, 66)[0]; got != want {
		t.Fatalf("idle waiting title must be the one static render, got %q want %q", got, want)
	}
}

func TestMonitorIdleWaitingStaticColor(t *testing.T) {
	// The waiting text renders ONE static fg color, the pair's midpoint at
	// full brightness (sfu: gradStart.BlendLuv(gradEnd, 0.5) = #ae61ea, the
	// lighter purple the travel peaked at — the value the owner already saw
	// and accepted through the item-31 review). RED-first proven at tip
	// ee0a586 in the pre-change 3-arg shape: sampling two elapsed values
	// failed there because the colors differed.
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)
	row := monitorIngestedBodyIdle(nil, false, 66)[0]
	got, ok := fgColor24(t, row)
	if !ok {
		t.Fatalf("idle title carries no 24-bit fg SGR: %q", row)
	}
	nearHex(t, got, "#ae61ea", 2)
}

func TestMonitorIdleWaitingTextAbsentWhileRunning(t *testing.T) {
	// A run in flight keeps today's exact bytes — the waiting swap must
	// never render (and its color machinery must never run) while running.
	if got, want := monitorIngestedBodyIdle(nil, true, 66), monitorIngestedBody(nil, true, 66); !reflect.DeepEqual(got, want) {
		t.Fatalf("running box must equal the plain body:\n got %q\nwant %q", got, want)
	}
	if got, want := monitorIngestedBodyIdle([]string{"a.txt"}, true, 66), monitorIngestedBody([]string{"a.txt"}, true, 66); !reflect.DeepEqual(got, want) {
		t.Fatalf("running box with names must equal the plain body")
	}
}

func TestMonitorBoxNamesSanitized(t *testing.T) {
	// Lane B (item 31 round): a raw basename can legally carry
	// cursor-mutating escapes (CUB/CUP/CR/BS) that tuiVisibleWidth counts
	// as 0 cells while a terminal EXECUTES them — the row's border then
	// renders cells left of the others (tmux-proven at tip: CUB-4 name
	// row border at column 78 vs the title's 82). The box must never emit
	// any non-SGR escape: every row carries SGR + printable text only.
	names := []string{"ab\x1b[4Dcd.txt", "x\ry.txt", "z\x08b.txt", "档案.txt"}
	body := monitorIngestedBody(names, true, 66)
	box := gradientBox(body, contentWidth(86), gradStart, gradEnd)
	for i, row := range strings.Split(box, "\n") {
		plain := stripSGR(row)
		for _, bad := range []byte{0x1b, 0x0d, 0x08, 0x07, 0x09, 0x0b, 0x0c} {
			if strings.IndexByte(plain, bad) >= 0 {
				t.Fatalf("row %d carries a non-SGR escape/control byte 0x%02x: %q", i, bad, plain)
			}
		}
		if w := tuiVisibleWidth(row); w != 78 {
			t.Fatalf("row %d must measure 78 box cells (terminal must agree), got %d", i, w)
		}
	}
	// The escape name still displays its readable form; unicode names
	// survive untouched.
	if !strings.Contains(ansi.Strip(body[1]), "abcd.txt") {
		t.Fatalf("escape name must sanitize to its readable form, got %q", ansi.Strip(body[1]))
	}
	if !strings.Contains(ansi.Strip(body[4]), "档案.txt") {
		t.Fatalf("unicode name must survive untouched, got %q", ansi.Strip(body[4]))
	}
}

func stripSGR(s string) string {
	return regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`).ReplaceAllString(s, "")
}
