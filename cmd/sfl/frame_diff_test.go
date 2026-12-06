package main

// RED-first pins for the frame-diff round (twin of cmd/sfu/frame_diff_test.go,
// 2026-12-02 owner report: "slight flashes for some lines now that the run
// table is filling up"). The shared Compose() repaints every row each tick;
// the pins drive the REAL stderrFrame and fail while (a) the second draw
// re-emits an unchanged row's bytes, (b) the frame body is not bracketed by
// the synchronized-update pair, (c) an unchanged tick writes anything at all.
// All compile and fail at the base tip.

import (
	"os"
	"strings"
	"testing"
)

// newSflStderrSwap points the stderrFile var at a fresh temp file and returns
// a reader for everything written to it so far.
func newSflStderrSwap(t *testing.T) (*os.File, func() string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatalf("temp: %v", err)
	}
	old := stderrFile
	stderrFile = f
	t.Cleanup(func() {
		stderrFile = old
		f.Close()
	})
	return f, func() string { return readTempFile(t, f) }
}

func readTempFile(t *testing.T, f *os.File) string {
	t.Helper()
	if err := f.Sync(); err != nil {
		t.Fatalf("sync: %v", err)
	}
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(b)
}

func TestSflFrameSecondDrawSuppressesUnchangedRow(t *testing.T) {
	_, read := newSflStderrSwap(t)
	frame := stderrFrame{tty: true}
	const stable = "STABLE-ROW-UNIQUE-MARKER"
	frame.draw([]string{stable, "FIRST-TICK-MARKER"})
	if out := read(); !strings.Contains(out, stable) || !strings.Contains(out, "FIRST-TICK-MARKER") {
		t.Fatalf("first draw must emit the full frame:\n%q", out)
	}
	frame.draw([]string{stable, "SECOND-TICK-MARKER"})
	out2 := read()
	if !strings.Contains(out2, "SECOND-TICK-MARKER") {
		t.Fatalf("second draw must emit the changed row:\n%q", out2)
	}
	// The unchanged row's bytes appear exactly once in the stream. RED at
	// base: the full repaint re-emits it on every tick.
	if n := strings.Count(out2, stable); n != 1 {
		t.Fatalf("unchanged row re-emitted by the second draw (%d occurrences):\n%q", n, out2)
	}
}

// The synchronized-update pair must bracket exactly the frame body: the
// alt-enter prefix sits BEFORE the BSU, the frame bytes sit between, and
// the ESU closes after the last frame byte — one balanced pair per emitted
// draw. RED at base (no 2026 bytes exist there).
func TestSflFrameDrawBracketsSyncPair(t *testing.T) {
	_, read := newSflStderrSwap(t)
	frame := stderrFrame{tty: true}
	frame.draw([]string{"one", "two"})
	out := read()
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
func TestSflFrameUnchangedTickWritesNothing(t *testing.T) {
	f, _ := newSflStderrSwap(t)
	frame := stderrFrame{tty: true}
	frame.draw([]string{"same", "rows"})
	n1 := fileSize(t, f)
	frame.draw([]string{"same", "rows"})
	if n2 := fileSize(t, f); n2 != n1 {
		t.Fatalf("unchanged tick must write zero bytes (no sync pair either); grew %d → %d bytes", n1, n2)
	}
}

func fileSize(t *testing.T, f *os.File) int64 {
	t.Helper()
	fi, err := f.Stat()
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	return fi.Size()
}
