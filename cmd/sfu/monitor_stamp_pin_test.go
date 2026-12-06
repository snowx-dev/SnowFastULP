package main

// sfu seen-stamp pin (Scrutizer audit 3 twin, 2026-12-01): a SAME-SIZE
// replacement (fresh mtime, equal byte count, different bytes) of an
// ingested file must re-open and re-run — the base seenSize-only filter left
// it seen for the whole session.

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMonitorSeenStampSameSizeReplacementReruns(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	seed := writeMonitorFixture(t, watch, "same.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-debug")
	p.waitStderr(t, "DONE", 15*time.Second)

	// Same-size replacement: equal byte count, different secret, fresh mtime.
	orig, err := os.ReadFile(seed)
	if err != nil {
		t.Fatal(err)
	}
	repl := append([]byte(nil), orig...)
	repl[len(repl)-2]++ // same length, different bytes
	if err := os.WriteFile(seed, repl, 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(seed, future, future); err != nil {
		t.Fatal(err)
	}

	// The stamp delta re-opens the file (the resume debug line) and the
	// re-run ingests the replacement — a second output.
	waitDebugLog(t, dir, "resume: "+seed, 15*time.Second)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if len(sfuOutputs(t, dir)) >= 2 {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if got := len(sfuOutputs(t, dir)); got < 2 {
		t.Fatalf("same-size replacement must re-run: outputs=%d", got)
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130", code)
	}
}
