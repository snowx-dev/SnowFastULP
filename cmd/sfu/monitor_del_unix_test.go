//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Recheck pins under the COALESCED cadence (2026-11-30 owner decision): one
// run per poll-batch, so the per-unit approval recheck is now a per-batch
// recheck that runs BEFORE the row starts — a file that changed while it was
// pending re-gates and runs with its CURRENT bytes; a change that lands
// mid-run is caught fail-closed by the commit revalidation + the post-run
// growth veto (nothing marked, nothing deleted, retry/re-gate next poll).

func TestMonitorRechecksApprovedFiles(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	first := writeHistoryInput(t, watch, "01-first.txt", "https://first.example:alice:dummy\n")
	second := writeHistoryInput(t, watch, "02-rewrite.txt", "https://other.example:alice:dummy\n")
	third := writeHistoryInput(t, watch, "03-replace.txt", "https://third.example:alice:dummy\n")
	// The three files sit pending through their first stability window.
	// Rewrite second (content + mtime) and replace third (inode + identity)
	// DURING that window, so the batch's approval recheck stats the files
	// fresh and the run ingests exactly the CURRENT bytes — a pending
	// change never sneaks a stale copy into the coalesced run. Wait for the
	// session debug log first (the child creates it at startup; the glob
	// fatals on a missing file).
	p := startMonitorSession(t, dir, "-del", "-debug", "-monitor", "1s", watch)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if hits, _ := filepath.Glob(filepath.Join(dir, "sfu-monitor-debug-*.log")); len(hits) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := os.WriteFile(second, []byte("https://later.example:alice:dummy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	replacement := writeHistoryInput(t, dir, "replacement.txt", "https://newer.example:alice:dummy\n")
	if err := os.Rename(replacement, third); err != nil {
		t.Fatal(err)
	}
	waitGone(t, first, 30*time.Second)
	waitGone(t, second, 30*time.Second)
	waitGone(t, third, 30*time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("monitor exit = %d, want 130:\n%s", code, p.stderr.String())
	}
	dbg := mustRead(t, findSessionDebugLog(t, dir))
	for _, want := range []string{
		"del: removed " + first,
		"del: removed " + second,
		"del: removed " + third,
	} {
		if !strings.Contains(dbg, want) {
			t.Fatalf("missing %q:\n%s", want, dbg)
		}
	}
	// The rewrites reset the changed files' stability windows, so they
	// re-gate into a later coalesced batch — the recheck working as
	// designed: they run with their CURRENT bytes, never a stale copy (a
	// stale copy would fail the commit revalidation → a FAILED row).
	if out := p.stderr.String(); strings.Contains(out, "FAILED") || !strings.Contains(out, "3 files ingested") {
		t.Fatalf("expected three clean ingests with current bytes:\n%s", out)
	}
	t.Log("rewritten files re-gated and ran with their current bytes; all three deleted")
}

func TestMonitorDelKeepsRegatedHistoryHit(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	const seeded = "https://seed.example:alice:dummy\n"
	seed := writeHistoryInput(t, dir, "seed.txt", seeded)
	if _, stderr, code := runMonitorOnce(t, dir, "-history", seed); code != 0 {
		t.Fatalf("seed run exited %d:\n%s", code, stderr)
	}
	first := writeHistoryInput(t, watch, "01-first.txt", "https://first.example:alice:dummy\n")
	second := writeHistoryInput(t, watch, "02-second.txt", "https://second.example:alice:dummy\n")

	// After batch approval, rewrite the second file to the recorded seed
	// identity. Under the coalesced cadence the rewrite lands mid-run: the
	// run's own history check catches it as a late hit, the post-run veto
	// defers its skip (the approval went stale), and the NEXT poll's
	// precheck — with a fresh approval — takes the skip arm and purges it.
	// The stale approval must never reach runOnce again.
	t.Setenv("SNOWFAST_TEST_FP_READ_PAUSE_MS", "600")
	p := monitorCmd(t, dir, "-del", "-debug", "-monitor", "1s", watch)
	p.waitStderr(t, "RUNNING", 30*time.Second)
	waitDebugLog(t, dir, "batch: start files=2", 10*time.Second)
	if err := os.WriteFile(second, []byte(seeded), 0o600); err != nil {
		t.Fatal(err)
	}
	// The rewrite lands mid-batch. Under the coalesced cadence the outcome
	// is fail-closed in BOTH interleavings: the run's commit revalidation
	// fails the whole batch (exit 1, nothing marked, nothing deleted, all
	// retry), or the post-run growth veto defers the member (re-gates).
	// Either way the rewritten file is re-classified on a fresh approval
	// as the already-recorded seed hit, skipped, and purged — never re-run.
	waitDebugLog(t, dir, "skip: "+second+" already completed (history)", 30*time.Second)
	waitGone(t, second, 15*time.Second)
	// History-first (2026-11-30 tail-gate round) purges the rewritten hit
	// at the precheck — one poll earlier than the old gate-first order —
	// so the clean member's run+delete now overlaps the purge window:
	// wait for its delete event too before interrupting (the debug
	// anchor, never os.Stat — a staged delete's transient absence would
	// interrupt mid-staging and strand the retry).
	waitDebugLog(t, dir, "del: removed "+first, 30*time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("monitor exit = %d, want 130:\n%s", code, p.stderr.String())
	}
	dbg := mustRead(t, findSessionDebugLog(t, dir))
	for _, want := range []string{
		"batch: start files=2",
		"del: removed " + first,
		"skip: " + second + " already completed (history)",
	} {
		if !strings.Contains(dbg, want) {
			t.Fatalf("missing %q:\n%s", want, dbg)
		}
	}
	// Only ONE batch ever contained second: the re-gated hit is classified
	// at the precheck, never reaching runOnce again.
	if got := strings.Count(dbg, "batch: start files=2"); got != 1 {
		t.Fatalf("re-gated history hit must never reach runOnce:\n%s", dbg)
	}
	// The seed run's output plus at least one batch output; a commit-failed
	// first batch still committed its output before the failure, so the
	// exact count depends on the interleaving — pin the floor only.
	if got := len(sfuOutputs(t, dir)); got < 2 {
		t.Fatalf("output count = %d, want the seed and at least one batch output", got)
	}
	if got := mustRead(t, seed); got != seeded {
		t.Fatalf("external seed changed: %q", got)
	}
	if _, err := os.Stat(second); !os.IsNotExist(err) {
		t.Fatalf("re-gated history hit still present under -monitor -del: %v\n%s", err, dbg)
	}
	t.Log("first member clean and deleted; mid-run rewrite re-gated, skipped and purged; seed intact; monitor exit 130")
}

func TestMonitorDelRetryKeepsReplacementHistoryHit(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only watch directory must deny staging")
	}
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	const seeded = "https://seed.example:alice:dummy\n"
	seed := writeHistoryInput(t, dir, "seed.txt", seeded)
	if _, stderr, code := runMonitorOnce(t, dir, "-history", seed); code != 0 {
		t.Fatalf("seed run exited %d:\n%s", code, stderr)
	}
	input := writeHistoryInput(t, watch, "input.txt", "https://orig.example:alice:dummy\n")
	original, err := os.Stat(input)
	if err != nil {
		t.Fatal(err)
	}
	// Match size and mtime but not inode or history fingerprint. Keep the
	// original inode alive so it cannot be recycled for the replacement.
	replacement := writeHistoryInput(t, dir, "replacement.txt", seeded)
	if err := os.Chtimes(replacement, original.ModTime(), original.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(watch, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(watch, 0o755) })
	p := monitorCmd(t, dir, "-del", "-debug", "-monitor", "1s", watch)
	wait := 30 * time.Second
	p.waitStderr(t, "sfu: -monitor: del "+input, wait)
	if err := os.Chmod(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(input, filepath.Join(dir, "original.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, input); err != nil {
		t.Fatal(err)
	}

	logPath := findSessionDebugLog(t, dir)
	var dbg string
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		dbg = mustRead(t, logPath)
		// History-first (2026-11-30 tail-gate round) retries a parked
		// delete every poll instead of re-passing the 3s stability gate,
		// so an early retry can still fail on the read-only directory:
		// wait until the retry actually judged the replacement.
		if strings.Contains(dbg, "del: removed "+input+" (retry)") ||
			(strings.Contains(dbg, "del: RETRY FAILED "+input) &&
				strings.Contains(dbg, "staged deletion validation failed: history: source changed")) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("monitor exit = %d, want 130:\n%s", code, p.stderr.String())
	}
	if !strings.Contains(dbg, "batch: run end exit=0") || !strings.Contains(dbg, "del: FAILED "+input) {
		t.Fatalf("did not reach a clean batch with an initial deletion failure:\n%s", dbg)
	}
	if out := p.stderr.String(); !strings.Contains(out, "DONE") || strings.Contains(out, "FAILED") {
		t.Fatalf("a delete-only failure must not change the sfu ingest verdict:\n%s", out)
	}
	if got, err := os.ReadFile(input); err != nil || string(got) != seeded {
		t.Fatalf("retry did not retain the replacement history hit: bytes=%q err=%v\n%s", got, err, dbg)
	}
	if !strings.Contains(dbg, "del: RETRY FAILED "+input) || !strings.Contains(dbg, "staged deletion validation failed: history: source changed") {
		t.Fatalf("retry did not reject the replacement against its original snapshot:\n%s", dbg)
	}
	if got := strings.Count(dbg, "batch: start files=1"); got != 1 {
		t.Fatalf("batch runs = %d, want only the original ingest:\n%s", got, dbg)
	}
	t.Log("clean ingest recorded; initial deletion failed; staged retry rejected and restored the replacement; monitor exit 130")
}

// A restart-from-scratch re-download that passes through the recorded
// identity mid-download must NOT be purged before it has passed the
// ready-composition (2026-11-30 reviewer fix): the first-sight history
// purge now runs BEFORE the ready-check, so only the deletion pays the
// gate — a fresh-mtime file is not ready for the whole stability window
// and stays on disk, while pure skips keep skipping ungated.
func TestMonitorDelPurgeWaitsReady(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	const seeded = "https://seed.example:alice:dummy\n"
	seed := writeHistoryInput(t, dir, "seed.txt", seeded)
	if _, _, code := runMonitorOnce(t, dir, "-history", seed); code != 0 {
		t.Fatalf("seed run exited %d", code)
	}
	// The re-download: same bytes, written NOW — a fresh mtime the stability
	// window has never observed.
	target := filepath.Join(watch, "again.txt")
	if err := os.WriteFile(target, []byte(seeded), 0o600); err != nil {
		t.Fatal(err)
	}
	p := startMonitorSession(t, dir, "-del", "-debug", "-monitor", "1s", watch)
	defer func() {
		if code := p.interrupt(t); code != 130 {
			t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
		}
	}()
	// Inside the window the identity matches but the file is not ready: no
	// purge may land yet (the pre-fix code purged on the first poll).
	time.Sleep(2200 * time.Millisecond)
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("mid-download identity hit must not purge before the stability window (err=%v)", err)
	}
	// After the window matures the purge fires.
	waitDebugLog(t, dir, "del: removed "+target, 20*time.Second)
	waitGone(t, target, 15*time.Second)
}
