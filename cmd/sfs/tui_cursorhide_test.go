package main

import (
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/termctl"
	"github.com/snowx-dev/SnowFastULP/internal/tuiframe"
)

// Per-emission cursor-hide re-assertion (cursor-mirror, item 78): the sfs
// mirror of the landed sfl pin (cmd/sfl/tui_cursorhide_test.go, item 71).
// The Emitter re-lands the cursor with ESC[H + per-changed-row CUP every
// tick, so a renderer that lost the enter-time ?25l mid-session (echoed
// DSR/CPR reply on an ECHO-on pty, a terminal reset, a second viewing
// surface) shows every re-landing as a visible bounce. draw must prefix
// ?25l before EVERY emission's synchronized-update bracket; the stream
// still carries exactly one ?25h (close-only teardown) and the enter block
// keeps its bytes. Fails at 2b283db ("emission 1 not preceded by ?25l"),
// passes at the cursor-mirror tip.
func TestSfsFrameEveryEmissionReassertsCursorHide(t *testing.T) {
	_, read := newSfsStderrSwap(t)
	frame := stderrFrame{tty: true}
	for i := 0; i < 4; i++ { // content changes every draw → fragment ticks
		frame.draw([]string{"extracting", "row " + string(rune('a'+i))})
	}
	frame.close()
	out := read()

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
	rest := out
	for i := 0; i < emissions; i++ {
		at := strings.Index(rest, tuiframe.SyncBegin)
		if at < len(termctl.ANSIHideCursor) ||
			rest[at-len(termctl.ANSIHideCursor):at] != termctl.ANSIHideCursor {
			t.Fatalf("emission %d not preceded by ?25l (context %q)",
				i, rest[max(0, at-16):at+len(tuiframe.SyncBegin)])
		}
		rest = rest[at+len(tuiframe.SyncBegin):]
	}

	// Show-cursor stays close-only: exactly one ?25h in the whole stream.
	if n := strings.Count(out, termctl.ANSIShowCursor); n != 1 {
		t.Fatalf("expected exactly one ?25h (close teardown), saw %d:\n%q", n, out)
	}
	// Close tail byte-exact (item 64 d absorbed tip, sfs shape): the
	// reset-scroll + show-cursor opens the teardown, then the in-alt clear,
	// then the retained leave + DECRC + CUP-to-last-row suffix.
	if !strings.HasSuffix(out, termctl.ANSIResetScroll+termctl.ANSIShowCursor+termctl.AltScreenClear+ansiReset+termctl.AltScreenLeave+ansiRestoreCursor+"\x1b[2J\x1b[24;1H") {
		t.Fatalf("close tail changed:\n%q", out[max(0, len(out)-64):])
	}
}

// Piped-output bytes unchanged: a !tty frame draws nothing and close()
// writes nothing — stderr to a non-TTY stays byte-empty.
func TestSfsFramePipedOutputWritesNothing(t *testing.T) {
	_, read := newSfsStderrSwap(t)
	frame := stderrFrame{tty: false}
	frame.draw([]string{"piped", "rows"})
	frame.close()
	if out := read(); out != "" {
		t.Fatalf("piped stderr must stay byte-empty, got:\n%q", out)
	}
}
