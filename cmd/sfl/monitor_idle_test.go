package main

// Idle ingested-box waiting text (item 40, 2026-12-03 owner pick; sfl twin
// of cmd/sfu/monitor_idle_test.go). The empty idle box keeps item 31's
// `Waiting for next ingest…` swap but with ONE static fg color — the
// breathing animation (hue travel + brightness envelope) is removed, and
// with it the owner's item-31 "steer away from warning red" cap ruling is
// subsumed by the static pick itself: a lightened wine
// (gradStart.BlendLuv(white, 0.30) = #bc7796, Luv hue 342.3° — the wine
// hue exactly, never the red side; no in-pair blend point is simultaneously
// lighter, wine-hued, and clear of the red end, so lightening is the
// sanctioned operation). RED-first pins: the across-elapsed byte-identity
// and static-color assertions FAIL at tip ee0a586 while the color breathes;
// the item-31 semantics guards stay true by design. Every color-byte
// assertion forces the TrueColor profile — under `go test` termenv
// auto-detects Ascii and styled helpers render NO escape codes, so color
// pins would pass vacuously.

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

func nearHexSfl(t *testing.T, got colorful.Color, want string, tol int) {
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

// fgColor24Sfl extracts the row's leading 24-bit fg SGR as a colorful.Color
// (sfl twin of cmd/sfu/monitor_idle_test.go's fgColor24).
func fgColor24Sfl(t *testing.T, row string) (colorful.Color, bool) {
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
	// The waiting text renders ONE static fg color — the wine member
	// lightened only (#bc7796, hue 342.3°, iso-light with the muted title
	// it replaces). RED-first proven at tip ee0a586 in the pre-change
	// 3-arg shape: sampling two elapsed values failed there because the
	// colors differed.
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(prev)
	row := monitorIngestedBodyIdle(nil, false, 66)[0]
	got, ok := fgColor24Sfl(t, row)
	if !ok {
		t.Fatalf("idle title carries no 24-bit fg SGR: %q", row)
	}
	nearHexSfl(t, got, "#bc7796", 2)
	// The static pick inherits the item-31 anti-red ruling at the value
	// level: it stays farther from the warning-red end (#DD2E44) than the
	// old travel cap point (#c63358) did.
	end, _ := colorful.Hex("#DD2E44")
	capPoint, _ := colorful.Hex("#c63358")
	capDist := rgbDistSfl(capPoint, end)
	pick, _ := colorful.Hex("#bc7796")
	if d := rgbDistSfl(pick, end); d < capDist {
		t.Fatalf("static pick sits closer to the warning-red end (%d) than the old cap point (%d)", d, capDist)
	}
}

func TestMonitorIdleWaitingTextAbsentWhileRunning(t *testing.T) {
	// A run in flight keeps today's exact bytes — the waiting swap must
	// never render (and its color machinery must never run) while running.
	if got, want := monitorIngestedBodyIdle(nil, true, 66), monitorIngestedBody(nil, true, 66); !reflect.DeepEqual(got, want) {
		t.Fatalf("running box must equal the plain body")
	}
	if got, want := monitorIngestedBodyIdle([]string{"a.txt"}, true, 66), monitorIngestedBody([]string{"a.txt"}, true, 66); !reflect.DeepEqual(got, want) {
		t.Fatalf("running box with names must equal the plain body")
	}
}

func rgbDistSfl(a, b colorful.Color) int {
	dr := int(math.Abs(a.R*255 - b.R*255))
	dg := int(math.Abs(a.G*255 - b.G*255))
	db := int(math.Abs(a.B*255 - b.B*255))
	return dr + dg + db
}

func TestMonitorBoxNamesSanitized(t *testing.T) {
	// Lane B (item 31 round): a raw basename can legally carry
	// cursor-mutating escapes (CUB/CUP/CR/BS) that tuiVisibleWidth counts
	// as 0 cells while a terminal EXECUTES them — the row's border then
	// renders cells left of the others. The box must never emit any
	// non-SGR escape: every row carries SGR + printable text only.
	names := []string{"ab\x1b[4Dcd.txt", "x\ry.txt", "z\x08b.txt", "档案.txt"}
	body := monitorIngestedBody(names, true, 66)
	box := sflGradientBox(body, 80, gradStart, gradEnd)
	for i, row := range box {
		plain := stripSGRSfl(row)
		for _, bad := range []byte{0x1b, 0x0d, 0x08, 0x07, 0x09, 0x0b, 0x0c} {
			if strings.IndexByte(plain, bad) >= 0 {
				t.Fatalf("row %d carries a non-SGR escape/control byte 0x%02x: %q", i, bad, plain)
			}
		}
		if w := tuiVisibleWidth(row); w != 76 {
			t.Fatalf("row %d must measure 76 box cells incl. indent (terminal must agree), got %d", i, w)
		}
	}
	if !strings.Contains(ansi.Strip(body[1]), "abcd.txt") {
		t.Fatalf("escape name must sanitize to its readable form, got %q", ansi.Strip(body[1]))
	}
	if !strings.Contains(ansi.Strip(body[4]), "档案.txt") {
		t.Fatalf("unicode name must survive untouched, got %q", ansi.Strip(body[4]))
	}
}

func stripSGRSfl(s string) string {
	return regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`).ReplaceAllString(s, "")
}
