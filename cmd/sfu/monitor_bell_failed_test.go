package main

// Verdict follow-up item 9 (2026-11-30 owner): one bell ring per FINISHED
// batch — a FAILED batch rings zero times. The ring sits behind
// `cleanBatch && files > 0` at the UDR commit; this pin locks the FAILED
// side (the clean-side 1-ring pin is TestMonitorCoalesceOneRunOneBellOneRow).

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestMonitorBellSilentOnFailedBatch: a poll whose only file is all-rejected
// garbage runs, exits 4, and renders the FAILED row — the bell stays silent.
func TestMonitorBellSilentOnFailedBatch(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// Every line rejected → the batch's run exits 4 → FAILED row.
	if err := os.WriteFile(filepath.Join(watch, "broken.txt"), []byte("garbage one\ngarbage two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ringLog := filepath.Join(dir, "rings.log")
	fakePaplayDir(t, ringLog)

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-debug", "-bell")
	p.waitStderr(t, "FAILED", 30*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	if got := ringCount(t, ringLog); got != 0 {
		t.Fatalf("bell rings on a FAILED batch = %d, want 0", got)
	}
}
