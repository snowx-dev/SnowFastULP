package main

// F2 (RV-fix-B, 2026-11-29): sfu's late-hit (drift) arm must insert into
// skipCounted exactly like the pre-check arm — a late hit whose -del delete
// fails parks delRetry unmarked, re-classifies through the pre-check arm on
// the next poll, and without the insert the SAME unit's skip is counted
// twice (sfl counts once; cross-binary mirror duty).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMonitorLateHitFailedDeleteCountsSkipOnce: a genuine drift late hit
// (the bytes change to an already-recorded identity between the batch
// pre-check and the run's own check, with size and mtime preserved so the
// approval stays valid) whose -del delete fails must tally ONE skip — the
// next poll's pre-check re-entry is suppressed by the guard.
func TestMonitorLateHitFailedDeleteCountsSkipOnce(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged user")
	}
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed content B OUTSIDE the watch: an already-recorded identity.
	// A and B are the same size, so a rewrite that restores the original
	// mtime keeps the approval's stat identity (unchanged() passes) while
	// the run's own history check sees B's fingerprint — the drift the
	// late-hit arm exists for.
	const a = "https://late-a.example:u:pw\n"
	const b = "https://late-b.example:u:pw\n"
	if len(a) != len(b) {
		t.Fatal("fixture contents must be the same size")
	}
	seed := filepath.Join(dir, "seedB.txt")
	if err := os.WriteFile(seed, []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runMonitorOnce(t, dir, "-history", seed); code != 0 {
		t.Fatalf("seed record run exited %d", code)
	}
	if err := os.Remove(seed); err != nil {
		t.Fatal(err)
	}
	// Pacer: a large all-reject unit whose parse spans the rewrite window
	// (it fails, never records, never authorizes a delete — it only keeps
	// the batch open after the pre-check has sampled target's A bytes).
	target := filepath.Join(watch, "a-pacer.txt")
	var pacer strings.Builder
	for i := 0; i < 400000; i++ {
		pacer.WriteString("garbage line: not a credential at all\n")
	}
	if err := os.WriteFile(target, []byte(pacer.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	// Target: content A (unrecorded) — pre-check approves it.
	tgt := filepath.Join(watch, "z-target.txt")
	if err := os.WriteFile(tgt, []byte(a), 0o644); err != nil {
		t.Fatal(err)
	}

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-del", "-debug")
	// Wait for the batch to OPEN — the pre-check has sampled target's A
	// bytes by then (prepareHistory runs before the batch row) — then
	// drift target to the recorded B identity with size + mtime preserved
	// (the approval stat stays valid: unchanged() passes), and make the
	// watch un-writable so the late hit's delete parks. The pacer's run
	// keeps the batch open well past the rewrite.
	deadline := time.Now().Add(30 * time.Second)
	var dbg string
	opened := false
	for time.Now().Before(deadline) {
		if dbg == "" {
			hits, _ := filepath.Glob(filepath.Join(dir, "sfu-monitor-debug-*.log"))
			if len(hits) == 0 {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			dbg = hits[0]
		}
		body, _ := os.ReadFile(dbg)
		if strings.Contains(string(body), "batch: start") {
			opened = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !opened {
		t.Fatalf("batch never started:\n%s", readDebug(dbg))
	}
	info, err := os.Stat(tgt)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(watch, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(watch, 0o755) })
	if err := os.WriteFile(tgt, []byte(b), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(tgt, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	// The late-hit arm must have fired: its delete attempt logs
	// "del: FAILED <target>" (the poll-2+ pre-check re-entries log the
	// RETRY form — the non-retry form is the drift arm's own attempt).
	p.waitStderr(t, "sfu: -monitor: del", 30*time.Second)
	body, _ := os.ReadFile(dbg)
	if n := strings.Count(string(body), "del: FAILED "+tgt); n != 1 {
		t.Fatalf("late-hit delete attempt count = %d, want 1:\n%s", n, string(body))
	}
	// ...and the parked retry must re-enter the pre-check arm (the
	// double-count site) at least twice before the interrupt.
	retries := 0
	deadline = time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		body, _ = os.ReadFile(dbg)
		retries = strings.Count(string(body), "del: RETRY FAILED")
		if retries >= 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if retries < 2 {
		t.Fatalf("only %d parked retries; need >=2 polls of re-entry:\n%s", retries, string(body))
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	out := p.stderr.String()
	// The pacer never records and never skips; the tally is the target
	// alone — exactly one, despite >=2 polls of parked-retry re-entry.
	if strings.Contains(out, "2 files skipped") {
		t.Fatalf("one late hit's parked retries double-counted the skip:\n%s", out)
	}
	if !strings.Contains(out, "1 file skipped") {
		t.Fatalf("the late hit must tally exactly one skip, got:\n%s", out)
	}
}

func readDebug(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}
