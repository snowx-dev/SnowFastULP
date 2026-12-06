package main

import (
	"os"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/termctl"
)

// Lane P3 mirror pin (byte-level: cmd/sfs has no miniTerm screen model).
// close() must append an explicit CUP to the LAST row after DECRC so the
// exit prose prints at the screen bottom — DECRC alone restores the launch
// prompt row, and when that sat near the TOP the prose printed over the
// terminal's prior lines (mirrors the cmd/sfu tuiFrame close fix).
// termHeight is the injected var-seam: pinned to 24 for determinism.
func TestSfsFrameCloseCupsToLastRow(t *testing.T) {
	oldHeight := termHeight
	termHeight = func() int { return 24 }
	t.Cleanup(func() { termHeight = oldHeight })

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

	frame := stderrFrame{tty: true}
	frame.draw([]string{"indexing"})
	frame.close()
	f.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	out := string(raw)
	// Item 83: the tail now also carries the post-leave primary ED2 —
	// close tail ends ?1049l + DECRC + ED2 + CUP(24;1).
	if !strings.HasSuffix(out, termctl.AltScreenLeave+ansiRestoreCursor+"\x1b[2J\x1b[24;1H") {
		t.Fatalf("close stream must end ?1049l + DECRC + ED2 + CUP(24;1), got tail:\n%q", out)
	}
	// Item-64 (d) exit clear mirror (sfu+sfl land the same round): the
	// in-alt-buffer clear (ED2 + CUP-home + SGR reset) must land as a
	// contiguous pair immediately BEFORE the leave. The retained suffix
	// above is the landed contract and stays byte-identical.
	if !strings.Contains(out, "\x1b[2J\x1b[H\x1b[0m"+termctl.AltScreenLeave) {
		t.Fatalf("close stream must carry the in-alt clear (ED2 + home + SGR reset) immediately before ?1049l, got:\n%q", out)
	}

	// No CUP (or any byte) when the alt screen was never entered: the
	// !f.tty || !f.altOn gate must keep legacy consoles and pipes silent.
	g, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatalf("temp: %v", err)
	}
	gpath := g.Name()
	defer os.Remove(gpath)
	os.Stderr = g
	idle := stderrFrame{tty: true} // tty but close() before any draw
	idle.close()
	pipe := stderrFrame{}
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
