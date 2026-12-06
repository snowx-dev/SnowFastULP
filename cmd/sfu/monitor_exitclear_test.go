package main

import (
	"os"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/termctl"
)

// Item-64 (d) exit clear: close() must blank the live alt-screen buffer
// (ED2 + CUP-home + SGR reset) BEFORE leaving it, so a terminal whose ?1049
// is a plain single-buffer switch (or a wrapper that leaks the alt contents)
// shows only the final summary after exit, never the last live frame. The
// retained suffix (leave + DECRC + CUP last row) is the landed contract and
// must stay byte-identical. Byte-level pin: swap stderr for a plain file so
// termHeight() falls back to 24 deterministically (the sfl/sfs close-pin
// idiom — cmd/sfu had no byte-suffix pin before this round).
func TestMonitorExitClearInAltBuffer(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatalf("temp: %v", err)
	}
	path := f.Name()
	defer os.Remove(path)

	old := os.Stderr
	os.Stderr = f
	t.Cleanup(func() {
		os.Stderr = old
		f.Close()
	})

	frame := tuiFrame{tty: true}
	frame.draw([]string{"ingesting"})
	frame.close()
	f.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	out := string(raw)
	// Item 83 (owner: NO post-exit residue): after ?1049l + DECRC the
	// teardown clears the RESTORED primary's visible pane (ED2) before the
	// final CUP, so post-exit the pane shows only the summary — the
	// restored shell lines above it are wiped (scrollback keeps them). The
	// in-alt clear before the leave is unchanged; the retained prefix
	// (reset-scroll + show-cursor + in-alt clear + leave + DECRC) is the
	// landed contract, byte-unchanged; this pin's tail gains the ED2.
	want := termctl.ANSIResetScroll + termctl.ANSIShowCursor +
		"\x1b[2J\x1b[H" + ansiReset + // the in-alt-buffer clear, before the leave
		termctl.AltScreenLeave + ansiRestoreCursor + // retained prefix end
		"\x1b[2J" + // the post-leave primary clear (item 83)
		"\x1b[24;1H"
	if !strings.HasSuffix(out, want) {
		t.Fatalf("close stream must end reset-scroll + show-cursor + ED2 + home + SGR reset + ?1049l + DECRC + CUP(24;1), got tail:\n%q", out)
	}

	// No byte when the alt screen was never entered: the !tty || !altOn
	// gate must keep a tty-but-never-drawn frame and a pipe silent.
	g, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatalf("temp: %v", err)
	}
	gpath := g.Name()
	defer os.Remove(gpath)
	os.Stderr = g
	idle := tuiFrame{tty: true} // tty but close() before any draw
	idle.close()
	pipe := tuiFrame{}
	pipe.draw([]string{"never enters"})
	pipe.close()
	g.Close()
	gone, err := os.ReadFile(gpath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(gone) != 0 {
		t.Fatalf("close without an entered alt screen wrote bytes:\n%q", string(gone))
	}
}
