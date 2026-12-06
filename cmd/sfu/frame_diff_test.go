package main

// RED-first pin for the frame-diff round (2026-12-02 owner report: "slight
// flashes for some lines now that the run table is filling up"). Every tick
// repainted the whole alt-screen frame from scratch: Compose() has no memory,
// so rows whose content did not change were erased-then-rewritten each tick —
// the perceived flash. The pin drives the REAL tuiFrame twice (whatever the
// fix's shape, the diff state must live on the frame, not in stateless
// Compose) and fails while the second draw re-emits an unchanged row's bytes.
// Compiles and fails at the base tip.

import (
	"strings"
	"testing"
)

func TestTuiFrameSecondDrawSuppressesUnchangedRow(t *testing.T) {
	f := &tuiFrame{tty: true}
	const stable = "STABLE-ROW-UNIQUE-MARKER"
	out1 := captureStderr(t, func() { f.draw([]string{stable, "FIRST-TICK-MARKER"}) })
	if !strings.Contains(out1, stable) || !strings.Contains(out1, "FIRST-TICK-MARKER") {
		t.Fatalf("first draw must emit the full frame:\n%q", out1)
	}
	out2 := captureStderr(t, func() { f.draw([]string{stable, "SECOND-TICK-MARKER"}) })
	if !strings.Contains(out2, "SECOND-TICK-MARKER") {
		t.Fatalf("second draw must emit the changed row:\n%q", out2)
	}
	// The unchanged row's bytes appear exactly once across both draws.
	// RED at base: the full repaint re-emits it on every tick.
	if n := strings.Count(out1+out2, stable); n != 1 {
		t.Fatalf("unchanged row re-emitted by the second draw (%d occurrences):\n%q", n, out1+out2)
	}
}

// The synchronized-update pair must bracket exactly the frame body: the
// alt-enter prefix sits BEFORE the BSU, the frame bytes sit between, and
// the ESU closes after the last frame byte — one balanced pair per emitted
// draw. RED at base (no 2026 bytes exist there).
func TestTuiFrameDrawBracketsSyncPair(t *testing.T) {
	f := &tuiFrame{tty: true}
	out := captureStderr(t, func() { f.draw([]string{"one", "two"}) })
	bsu, esu := "\x1b[?2026h", "\x1b[?2026l"
	if strings.Count(out, bsu) != 1 || strings.Count(out, esu) != 1 {
		t.Fatalf("draw must emit exactly one BSU/ESU pair:\n%q", out)
	}
	enter := strings.Index(out, "\x1b[?1049h")
	b, h := strings.Index(out, bsu), strings.Index(out, "\x1b[H")
	j, e := strings.LastIndex(out, "\x1b[J"), strings.LastIndex(out, esu)
	if !(enter < b && b < h && h < j && j < e) {
		t.Fatalf("sync pair must wrap the frame body (enter<BSU<ESC[H<ESC[J<ESU):\n%q", out)
	}
}

// A tick whose frame is unchanged writes NOTHING — not even a sync pair.
// RED at base (the full repaint re-writes everything every tick).
func TestTuiFrameUnchangedTickWritesNothing(t *testing.T) {
	f := &tuiFrame{tty: true}
	captureStderr(t, func() { f.draw([]string{"same", "rows"}) })
	out2 := captureStderr(t, func() { f.draw([]string{"same", "rows"}) })
	if out2 != "" {
		t.Fatalf("unchanged tick must write zero bytes (no sync pair either):\n%q", out2)
	}
}
