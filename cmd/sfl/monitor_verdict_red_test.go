package main

// RED pin for the incoming-features verdict round (2026-11-30), DO-IT 1
// (High): a FAILED source's history hit authorizes -del deletion.
//
// Mechanism at base 358f029: a source that fails to parse still records
// history-complete (engine.go:824/857 set ok=false but historyComplete=true;
// historyRecordable never checks OK — history.go:99), so on the NEXT poll
// the monitor's history-hit pre-check arm (monitor.go:1400-1433) classifies
// the unchanged file as a hit and calls deleteParsedSources on results the
// engine constructed with OK:true meaning "seen", never "successfully
// processed" (engine.go:640). The owner's standing direction: -del must
// never delete data that was not successfully processed.
//
// Acceptance criterion: a FAILED source whose fingerprint matches its
// recorded history entry must NOT be deleted by a subsequent poll's hit
// classification. This test must FAIL at base (the file IS deleted).

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVerdict1_failed_source_hit_not_deleted(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "bad.zip")
	// Garbage bytes with a .zip name: the unit runs FAILED (bad archive)
	// but fingerprints and records history-complete like any source
	// (TestMonitorDelDeletesCleanUnitKeepsFailedUnit pins poll 1 keeping it).
	if err := os.WriteFile(src, []byte("definitely not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Poll 1 runs the unit FAILED; poll 2's pre-check sees the history
		// hit. Several polls fit inside the window at the 20ms interval.
		go h.stopBetweenBatches(600 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("a FAILED source's history hit must not authorize deletion — the unprocessed file was deleted under -del (err=%v):\n%s", err, stderr)
	}
}
