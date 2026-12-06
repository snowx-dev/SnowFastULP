package main

// Coalescing pins (2026-11-30 owner decision, run_fd398a5206d4): a poll that
// finds N ready files runs them as ONE run — one library load, one history
// check, one engine pass, one output basename, one bell ring, one UDR row —
// instead of one run per file. The members stay the unit for the fallible
// post-run steps: the growth veto keeps a growing file un-deleted and
// un-marked even mid-coalesced-batch, and history skips stay counted once.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakePaplayDir writes a PATH-shadowed paplay that appends one line per ring
// into ringLog and exits instantly (the real paplay blocks ~3s per ring).
// Prepends its dir to PATH for the test process; children inherit.
func fakePaplayDir(t *testing.T, ringLog string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\necho ring >> " + ringLog + "\n"
	if err := os.WriteFile(filepath.Join(dir, "paplay"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// ringCount counts the paplay invocations the fake logged.
func ringCount(t *testing.T, ringLog string) int {
	t.Helper()
	b, err := os.ReadFile(ringLog)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), "ring\n")
}

// debugArtifactCount counts per-run sfu-debug-*.log artifacts (one per
// engine run; the session's own log is sfu-monitor-debug-*).
func debugArtifactCount(t *testing.T, dir string) int {
	t.Helper()
	hits, err := filepath.Glob(filepath.Join(dir, "sfu-debug-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	return len(hits)
}

// TestMonitorCoalesceOneRunOneBellOneRow: two ready files in one poll → ONE
// engine run (one debug artifact, one output basename), ONE bell ring, ONE
// table row. RED under the per-file cadence (2 runs / 2 rings / 2 outputs).
func TestMonitorCoalesceOneRunOneBellOneRow(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")
	writeMonitorFixtureB(t, watch, "b.txt")
	ringLog := filepath.Join(dir, "rings.log")
	fakePaplayDir(t, ringLog)

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-debug", "-bell")
	p.waitStderr(t, "DONE", 20*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	dbg, err := os.ReadFile(findSessionDebugLog(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	d := string(dbg)
	if got := strings.Count(d, "batch: start files=2"); got != 1 {
		t.Fatalf("batch starts = %d, want 1 coalesced batch:\n%s", got, d)
	}
	if got := debugArtifactCount(t, dir); got != 1 {
		t.Fatalf("per-run debug artifacts = %d, want 1 (one library load, one engine run)", got)
	}
	if outs := sfuOutputs(t, dir); len(outs) != 1 {
		t.Fatalf("outputs = %v, want one basename for the whole batch", outs)
	}
	// One bell ring per finished batch at the UDR commit.
	if got := ringCount(t, ringLog); got != 1 {
		t.Fatalf("bell rings = %d, want 1", got)
	}
	// ONE UDR row: on a pipe exactly RUNNING then DONE (one state pair).
	stderr := p.stderr.String()
	if got := strings.Count(stderr, "time      files"); got != 2 {
		t.Fatalf("table snapshots = %d, want 2 (RUNNING then DONE):\n%s", got, stderr)
	}
}

// TestMonitorCoalesceHistorySkipAccounting: a coalesced batch with two new
// files and one already-recorded file reports the skip honestly — the row
// renders the two new files, the recorded one never runs, and the skip
// tally counts ONCE (badge + exit summary).
func TestMonitorCoalesceHistorySkipAccounting(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// Record the third file's identity through a one-shot run over the same
	// fresh history DB (monitorCmd passes -history-path under dir). Its
	// content must differ from the two new files (byte-equal fixtures share
	// a history fingerprint).
	done := writeMonitorFixtureC(t, watch, "c-done.txt")
	if _, stderr, code := runMonitorOnce(t, dir, "-history", done); code != 0 {
		t.Fatalf("seed record run exited %d:\n%s", code, stderr)
	}
	if err := os.Remove(done); err != nil {
		t.Fatal(err)
	}
	// The coalesced poll's batch: two NEW files + the recorded one, all
	// stable together → one precheck splits them before the row.
	writeMonitorFixture(t, watch, "a.txt")
	writeMonitorFixtureB(t, watch, "b.txt")
	writeMonitorFixtureC(t, watch, "c-done.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-debug")
	p.waitStderr(t, "DONE", 20*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	dbg, err := os.ReadFile(findSessionDebugLog(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	d := string(dbg)
	// One coalesced run of the two new members; the recorded file was
	// classified at the precheck and never reached runOnce.
	if got := strings.Count(d, "batch: start files=2"); got != 1 {
		t.Fatalf("batch starts = %d, want 1 (the two new files):\n%s", got, d)
	}
	if !strings.Contains(d, "skip: "+done+" already completed (history)") {
		t.Fatalf("the recorded file must skip at the batch precheck:\n%s", d)
	}
	if got := debugArtifactCount(t, dir); got != 1 {
		t.Fatalf("per-run debug artifacts = %d, want 1 (the recorded file never ran)", got)
	}
	out := p.stderr.String()
	for _, want := range []string{"2 files ingested", "1 file skipped"} {
		if !strings.Contains(out, want) {
			t.Fatalf("exit summary missing %q:\n%s", want, out)
		}
	}
}

// TestMonitorCoalesceGrowthVetoComposes: -del and the growth veto compose
// mid-coalesced-batch — a member that grows while its batch runs is NEVER
// deleted or marked by that batch, whatever interleaving the growth races
// (commit revalidation fails the batch, or the post-run veto defers the
// member); the file survives and re-runs later.
func TestMonitorCoalesceGrowthVetoComposes(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")
	bPath := writeMonitorFixtureB(t, watch, "b.txt")
	t.Setenv("SNOWFAST_TEST_FP_READ_PAUSE_MS", "600")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-del", "-debug")
	// Wait for the coalesced batch to open, then GROW b mid-run (the 600ms
	// fingerprint pauses hold the batch open well past the append).
	waitDebugLog(t, dir, "batch: start files=2", 30*time.Second)
	f, err := os.OpenFile(bPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("https://site-b.example:appended:resumed-download\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	// The batch's post-run steps must never delete b (the veto/commission
	// revalidation) — it stays present through the batch end and the next
	// poll's re-classification.
	waitDebugLog(t, dir, "batch: run end", 60*time.Second)
	waitStays(t, bPath, 3*time.Second)
	// a is unchanged: it runs clean and is deleted once the batch commits
	// (a commit-failed batch retries a on the next poll — either way it is
	// eventually removed). Wait on the DEBUG anchor, never os.Stat: the
	// staged delete transiently moves the file to its quarantine container
	// and an observer poll that sees that absence would interrupt the
	// loop mid-staging and strand the retry (monitor-pitfalls).
	waitDebugLog(t, dir, "del: removed "+filepath.Join(watch, "a.txt"), 30*time.Second)
	// b re-runs when stable (grown identity differs from the batch's
	// partial record) and is then deleted by its own later batch.
	waitDebugLog(t, dir, "del: removed "+bPath, 60*time.Second)
	waitGone(t, bPath, 5*time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	dbg, err := os.ReadFile(findSessionDebugLog(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	d := string(dbg)
	if !strings.Contains(d, "del: removed "+filepath.Join(watch, "a.txt")) {
		t.Fatalf("the unchanged member must delete:\n%s", d)
	}
	if !strings.Contains(d, "del: removed "+bPath) {
		t.Fatalf("the grown member must delete only in its own later batch:\n%s", d)
	}
	// The growth must surface fail-closed: either the commit revalidation
	// fails the whole batch (exit 1, nothing marked) or the post-run veto
	// defers the member — never a deletion inside the growing batch.
	if !strings.Contains(d, "batch: failed (exit 1)") &&
		!strings.Contains(d, "grew") {
		t.Fatalf("the growth must fail the batch or trip the veto:\n%s", d)
	}
}
