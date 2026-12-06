package main

import (
	"os"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/termctl"
	"github.com/snowx-dev/SnowFastULP/internal/tuiframe"
)

// Per-emission cursor-hide re-assertion (sfl-cursor-fix, item 71): the Emitter
// re-lands the cursor with ESC[H + per-changed-row CUP every tick, so a
// renderer that lost the enter-time ?25l mid-session (echoed DSR/CPR reply on
// an ECHO-on pty, a terminal reset, a second viewing surface) shows every
// re-landing as a visible bounce. draw must prefix ?25l before EVERY
// emission's synchronized-update bracket; the stream still carries exactly
// one ?25h (close-only teardown) and the enter block keeps its bytes.
func TestSflFrameEveryEmissionReassertsCursorHide(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatalf("temp: %v", err)
	}
	path := f.Name()
	defer os.Remove(path)

	old := stderrFile
	stderrFile = f
	t.Cleanup(func() {
		stderrFile = old
		f.Close()
	})

	frame := stderrFrame{tty: true}
	for i := 0; i < 4; i++ { // content changes every draw → fragment ticks
		frame.draw([]string{"extracting", "row " + string(rune('a'+i))})
	}
	frame.close()
	f.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	out := string(raw)

	// Enter block bytes unchanged: DECSC + ?1049h + ?25l, in order, first.
	enter := ansiSaveCursor + termctl.AltScreenEnter + termctl.ANSIHideCursor
	if !strings.HasPrefix(out, enter) {
		t.Fatalf("enter block changed, got head:\n%q", out[:min(len(out), 64)])
	}

	// The Emitter must have emitted more than the initial full repaint, or
	// the pin proves nothing about fragment ticks.
	emissions := strings.Count(out, tuiframe.SyncBegin)
	if emissions < 3 {
		t.Fatalf("expected >=3 emissions, saw %d:\n%q", emissions, out)
	}

	// Every synchronized-update bracket is immediately preceded by ?25l.
	for i := 0; i < emissions; i++ {
		at := strings.Index(out, tuiframe.SyncBegin)
		if at < len(termctl.ANSIHideCursor) ||
			out[at-len(termctl.ANSIHideCursor):at] != termctl.ANSIHideCursor {
			t.Fatalf("emission %d not preceded by ?25l (context %q)",
				i, out[max(0, at-16):at+len(tuiframe.SyncBegin)])
		}
		out = out[at+len(tuiframe.SyncBegin):]
	}

	// Show-cursor stays close-only: exactly one ?25h in the whole stream.
	if n := strings.Count(string(raw), termctl.ANSIShowCursor); n != 1 {
		t.Fatalf("expected exactly one ?25h (close teardown), saw %d:\n%q", n, out)
	}
	// Item-64 (d) absorbed tip: the close tail now carries the in-alt
	// clear (ED2 + CUP-home + SGR reset) between the show-cursor and the
	// leave — the show-cursor still opens the teardown, the retained
	// suffix (leave + DECRC + CUP) is unchanged.
	if !strings.HasSuffix(string(raw), termctl.ANSIShowCursor+termctl.AltScreenClear+ansiReset+termctl.AltScreenLeave+ansiRestoreCursor+"\x1b[2J\x1b[24;1H") {
		t.Fatalf("close tail changed:\n%q", string(raw)[max(0, len(raw)-64):])
	}
}
