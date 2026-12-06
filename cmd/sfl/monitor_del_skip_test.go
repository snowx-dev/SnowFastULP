package main

// First-sight history-skip deletion under -monitor -del: a history hit is
// purged the first time the watcher classifies it as a skip (one-shot
// parity), except sfl conditional password hits which stay kept.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestMonitorDelFirstSightHistoryHitDeleted: a pre-recorded zip under
// -monitor -del is gone after the first skip poll; the skip badge counts.
func TestMonitorDelFirstSightHistoryHitDeleted(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "done.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://done.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	recordIntoHistory(t, cfg, src)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(400 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("first-sight history hit must be deleted under -del (err=%v):\n%s", err, stderr)
	}
	if !strings.Contains(stderr, "Skipped") {
		t.Fatalf("session Σ must count the skip:\n%s", stderr)
	}
}

// TestMonitorDelConditionalPasswordHitKept: a password-tagged history hit
// under -del stays on disk (eviction/heal path must not be stranded).
func TestMonitorDelConditionalPasswordHitKept(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	cfg.Debug = true
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	if err := os.WriteFile(cfg.Password, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(watched, "locked.zip")
	writeEncryptedRunZip(t, source, "fixture-password", "Passwords.txt",
		"URL: locked.example\nUSER: u\nPASS: p\n")
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Poll 1: password miss records with hash. Poll 2: conditional
		// skip under -del must KEEP the file.
		go h.stopBetweenBatches(600 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("conditional password hit must stay under -del: %v\n%s", err, stderr)
	}
	// Quiet-exit (failed+skipped) suppresses the COMPLETE/Skipped box —
	// pin the skip via the session debug log instead.
	matches, err := filepath.Glob(filepath.Join(cfg.OutputDir, "sfl_monitor_debug_*.log"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("one session debug log expected, got %v (err=%v)", matches, err)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "skip: "+source+" (history hit)") {
		t.Fatalf("want a conditional history skip in the debug log:\n%s\nstderr:\n%s", body, stderr)
	}
}

// M-2 (2026-11-29): a deleted-but-undeletable history hit counts exactly
// ONE skip across the skip surfaces. The pre-check arm re-classifies the
// hit EVERY poll while the -del retry stays parked (sfu's skipCounted
// guard idiom, ported); the old unconditional addSkipped inflated the
// header badge, exit summary and session badge by one skip per poll.
func TestMonitorUndeletableHitCountsOneSkip(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	cfg.Debug = true
	src := filepath.Join(watched, "stuck.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://stuck.example\nUSER: u\nPASS: p\n")
	recordIntoHistory(t, cfg, src)
	// The parked retry: the watched dir is not writable, so the delete
	// fails every poll and the hit re-enters the pre-check arm each one.
	if err := os.Chmod(watched, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(watched, 0o755) })
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// No batch ever opens (every poll pre-check-skips), so a timer
		// flip cannot land mid-run; 400ms spans dozens of 20ms polls.
		go h.stopBetweenBatches(400 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130\nstderr:\n%s", code, stderr)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("undeletable hit's file must survive: %v\nstderr:\n%s", err, stderr)
	}
	// Teeth: at least three polls must have re-entered the arm.
	matches, err := filepath.Glob(filepath.Join(cfg.OutputDir, "sfl_monitor_debug_*.log"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("one session debug log expected, got %v (err=%v)", matches, err)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	dbg := string(body)
	if n := strings.Count(dbg, "del: RETRY FAILED"); n < 2 {
		t.Fatalf("want >=2 parked retries (>=3 polls), got %d:\n%s", n, dbg)
	}
	if !regexp.MustCompile(`(?m)Skipped +1\b`).MatchString(stderr) {
		t.Fatalf("session Σ must count the skip exactly once:\nstderr:\n%s\ndebug:\n%s", stderr, dbg)
	}
	if regexp.MustCompile(`(?m)Skipped +[2-9]`).MatchString(stderr) {
		t.Fatalf("skip count inflated across polls:\nstderr:\n%s\ndebug:\n%s", stderr, dbg)
	}
}

// F1 (RV-fix-B): the skip-once guard must hold on EVERY surface that reads
// monitorTotals.skip, not only the exit summary. This pin runs the same
// parked-retry scenario with a session badge enabled and one batch row, so
// the badge's Skipped row is written from the guarded counter: exactly one
// skip per source, stable across the parked retries. The clean unit runs
// once (batch row -> Runs 1 -> the badge gate opens); both units' deletes
// fail in the 0555 watch, so both re-classify every poll.
func TestMonitorSkipOnceSessionBadgeCountsOnce(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	cfg.Debug = true
	badgePath := filepath.Join(watched, "..", t.Name()+"-badge.svg")
	cfg.Badge = badgePath
	// stuck: pre-recorded -> pre-check skip every poll; clean: runs once.
	stuck := filepath.Join(watched, "stuck.zip")
	writeHistoryZip(t, stuck, "Passwords.txt", "URL: https://stuck.example\nUSER: u\nPASS: p\n")
	recordIntoHistory(t, cfg, stuck)
	clean := filepath.Join(watched, "clean.zip")
	writeHistoryZip(t, clean, "Passwords.txt", "URL: https://clean.example\nUSER: v\nPASS: q\n")
	if err := os.Chmod(watched, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(watched, 0o755) })
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// No batch after poll 1 opens a RUN row again (both units end in
		// the parked-retry arms), but the FAILED clean row already made
		// runs=1; a timer flip cannot land mid-run after poll 1 because
		// the retries never run units.
		go h.stopBetweenBatches(400 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130\nstderr:\n%s", code, stderr)
	}
	// Teeth: both sources re-classified at least twice.
	matches, err := filepath.Glob(filepath.Join(cfg.OutputDir, "sfl_monitor_debug_*.log"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("one session debug log expected, got %v (err=%v)", matches, err)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(body), "(history hit)"); n < 4 {
		t.Fatalf("want >=4 parked re-classifications (2 sources x 2 polls), got %d:\n%s", n, string(body))
	}
	// Exit summary: one skip per source, stable.
	if !regexp.MustCompile(`(?m)Skipped +2\b`).MatchString(stderr) {
		t.Fatalf("session Σ must tally one skip per source (2):\nstderr:\n%s", stderr)
	}
	if regexp.MustCompile(`(?m)Skipped +[3-9]`).MatchString(stderr) {
		t.Fatalf("skip count inflated across polls:\nstderr:\n%s", stderr)
	}
	// Session badge surface: the guarded counter, rendered as a row.
	got, err := os.ReadFile(badgePath)
	if err != nil {
		t.Fatalf("session badge not written (Runs gate failed?): %v\nstderr:\n%s", err, stderr)
	}
	text := svgText(string(got))
	if !regexp.MustCompile(`Skipped\D*2(\D|$)`).MatchString(text) {
		t.Fatalf("session badge must tally one skip per source (Skipped 2):\n%s", text)
	}
	if regexp.MustCompile(`Skipped\D*[3-9]`).MatchString(text) {
		t.Fatalf("session badge skip count inflated across polls:\n%s", text)
	}
}

// Rec 5 (deferred RED, written at fix time per the verify round): a parked
// delRetry entry is pruned when its key CEASES to classify as a history hit
// (identity changed), not only on successful deletion. Sequence: poll 1
// parks the deletion (unwritable watched dir), the file is then REWRITTEN
// (new identity), and the next poll must prune the parked entry and re-run
// the unit — the parked results never retry against the replaced file.
func TestMonitorDelRetryPrunedWhenNoLongerAHit(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "replace.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://first.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	cfg.Debug = true
	// The parked retry: the watched dir is not writable, so the delete
	// fails every poll and the hit parks in delRetry.
	if err := os.Chmod(watched, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(watched, 0o755) })
	var loopErr error
	var stderr string
	stderr = captureMonitorStderr(t, func() {
		go func() {
			// Wait for poll 1's parked retry, then restore write access and
			// replace the file: the unit's identity changes, so it stops
			// being a history hit and the parked entry must be pruned.
			logs, _ := filepath.Glob(filepath.Join(cfg.OutputDir, "sfl_monitor_debug_*.log"))
			ok := waitUntil(5*time.Second, func() bool {
				if len(logs) == 0 {
					logs, _ = filepath.Glob(filepath.Join(cfg.OutputDir, "sfl_monitor_debug_*.log"))
					return false
				}
				body, err := os.ReadFile(logs[0])
				return err == nil && strings.Contains(string(body), "del: RETRY FAILED")
			})
			if !ok {
				return
			}
			_ = os.Chmod(watched, 0o755)
			if err := os.WriteFile(src, []byte("byte-different replacement, not a zip"), 0o644); err != nil {
				t.Log(err)
			}
			_ = os.Chmod(watched, 0o555)
			h.stopBetweenBatches(600 * time.Millisecond)
		}()
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130\nstderr:\n%s", code, stderr)
	}
	// Teeth: the parked entry WAS pruned on reclassification — it never
	// retried against the replaced file's identity (that unit re-ran
	// instead), and the replaced file stays (deletion still failing in the
	// 0555 dir; it re-parks under its new identity).
	logs, err := filepath.Glob(filepath.Join(cfg.OutputDir, "sfl_monitor_debug_*.log"))
	if err != nil || len(logs) != 1 {
		t.Fatalf("one session debug log expected, got %v (err=%v)", logs, err)
	}
	body, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	dbg := string(body)
	if n := strings.Count(dbg, "del: RETRY pruned"); n < 1 {
		t.Fatalf("a parked deletion retry must be pruned when its key stops being a history hit:\n%s\nstderr:\n%s", dbg, stderr)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("the replaced file must survive (deletion still failing): %v", err)
	}
}

// A restart-from-scratch re-download passing through the recorded identity
// mid-download must NOT be purged before the ready-composition passes
// (2026-11-30 reviewer fix): the first-sight purge now runs BEFORE the
// ready-check, so the deletion pays the gate while the skip classification
// stays ungated — during the download the purge defers every poll, and it
// lands once the file stops changing.
func TestMonitorDelPurgeWaitsReady(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	cfg.Debug = true
	// The re-download fixture: a raw byte-SPLIT zip set (.zip.001/.002).
	// The structural gate never verdicts a split part (Unknown), so the
	// purge gate rides the stability window — a whole container would
	// bypass it via the Complete arm, which is exactly what must NOT
	// happen mid-download. The engine reassembles a complete split set,
	// so the identity records successfully (deletable).
	tmpZip := filepath.Join(t.TempDir(), "whole.zip")
	writeHistoryZip(t, tmpZip, "Passwords.txt", "URL: https://again.example\nUSER: u\nPASS: p\n")
	zipBytes, err := os.ReadFile(tmpZip)
	if err != nil {
		t.Fatal(err)
	}
	half := len(zipBytes) / 2
	seedDir := t.TempDir()
	seed1 := filepath.Join(seedDir, "seed.zip.001")
	seed2 := filepath.Join(seedDir, "seed.zip.002")
	if err := os.WriteFile(seed1, zipBytes[:half], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed2, zipBytes[half:], 0o600); err != nil {
		t.Fatal(err)
	}
	recordIntoHistory(t, cfg, seed1)
	src := filepath.Join(watched, "again.zip.001")
	if err := os.WriteFile(src, zipBytes[:half], 0o600); err != nil {
		t.Fatal(err)
	}
	src2 := filepath.Join(watched, "again.zip.002")
	if err := os.WriteFile(src2, zipBytes[half:], 0o600); err != nil {
		t.Fatal(err)
	}
	// Keep "writing" the file — same bytes (the identity still matches the
	// record), fresh mtime every few ms, like a download mid-flight through
	// the recorded identity.
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		deadline := time.Now().Add(150 * time.Millisecond)
		for time.Now().Before(deadline) {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Chtimes(src, time.Now(), time.Now())
			time.Sleep(5 * time.Millisecond)
		}
		close(stop)
	}()
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(600 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	<-done
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130:\n%s", code, stderr)
	}
	matches, err := filepath.Glob(filepath.Join(cfg.OutputDir, "sfl_monitor_debug_*.log"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("one session debug log expected, got %v (err=%v)", matches, err)
	}
	dbg, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	text := string(dbg)
	if n := strings.Count(text, "not ready; purge deferred"); n < 1 {
		t.Fatalf("the purge must defer while the file is mid-download (got %d deferrals):\n%s", n, text)
	}
	if !strings.Contains(text, "del: removed "+src) {
		t.Fatalf("the purge must land once the file stops changing:\n%s", text)
	}
	if !strings.Contains(text, "del: removed "+src2) {
		t.Fatalf("the purge must take the whole set:\n%s", text)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("the ready file must be purged (err=%v):\n%s", err, text)
	}
	if _, err := os.Stat(src2); !os.IsNotExist(err) {
		t.Fatalf("the set's second part must be purged too (err=%v):\n%s", err, text)
	}
	if !strings.Contains(text, "skip: "+src+" (history hit)") {
		t.Fatalf("the classified skip must still count once purged:\n%s", text)
	}
}
