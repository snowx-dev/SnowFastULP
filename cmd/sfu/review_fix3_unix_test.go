//go:build unix

package main

// Review round 2026-11-22 pins that need a pty / process-signal harness
// (unix build tag matches the shared monitor e2e helpers they call).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// F3 (real terminal): a 6-column pty session renders and exits cleanly —
// pre-fix the render goroutine panicked (strings: negative Repeat count) and
// the session crashed with exit 2.
func TestMonitorSessionSixColumnsNoPanic(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// At six cells even the title is clipped. Wait for Compose's end-of-frame
	// erase instead of a label that no longer fits, and pin the no-wrap bound.
	raw, code := captureMonitorPTY(t, dir, []string{"-monitor", "30s", watch}, 6, "\x1b[J", 0)
	_, alt, entered := strings.Cut(raw, "\x1b[?1049h")
	alt, _, left := strings.Cut(alt, "\x1b[?1049l")
	if !entered || !left {
		t.Fatalf("missing alternate-screen lifecycle:\n%s", raw)
	}
	for _, line := range strings.FieldsFunc(stripANSI(alt), func(r rune) bool { return r == '\r' || r == '\n' }) {
		if got := tuiVisibleWidth(line); got > 6 {
			t.Fatalf("frame line wraps at six columns (%d cells): %q", got, line)
		}
	}
	if strings.Contains(raw, "panic") {
		t.Fatalf("render panicked at 6 columns:\n%s", raw)
	}
	if code != 130 {
		t.Fatalf("exit = %d, want 130 (clean ctrl+c):\npty:\n%s", code, raw)
	}
}

// writeMonitorFixtureDistinct writes a fixture with byte-DISTINCT content
// from writeMonitorFixture's (byte-equal fixtures share a history
// fingerprint and would be a legitimate skip, never a run to delete).
func writeMonitorFixtureDistinct(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	content := "https://site-c.example:carol:secret-three\nhttps://site-c.example:dave:secret-four\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// F4: a clean unit whose deletion FAILS stays unmarked and is retried on the
// next poll's history-hit path — the file is eventually deleted, with no
// second ingest (one output artifact, one skip record) and no duplicated
// counters. A later clean unit's successful deletion is unchanged.
func TestMonitorDelFailureRetriesNextPoll(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	fresh := writeMonitorFixture(t, watch, "fresh.txt")
	// Watch read-only: the ingest (read + history record) still completes,
	// but the staged deletion cannot create its same-parent container.
	if err := os.Chmod(watch, 0o555); err != nil {
		t.Fatal(err)
	}
	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-del", "-debug")
	p.waitStderr(t, "sfu: -monitor: del", 30*time.Second)
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("failed-delete file must survive the first attempt: %v", err)
	}
	// Make the retry possible: the next poll takes the history-hit path and
	// re-attempts the deletion.
	if err := os.Chmod(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	waitGone(t, fresh, 30*time.Second)

	// Pin (b): a clean unit's successful deletion is unchanged.
	second := writeMonitorFixtureDistinct(t, watch, "second.txt")
	waitGone(t, second, 30*time.Second)

	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	dbg := waitDebugLog(t, dir, "del: removed", 5*time.Second)
	if got := strings.Count(dbg, "del: removed"); got != 2 {
		t.Fatalf("del: removed lines = %d, want 2 (failed-then-retried + clean):\n%s", got, dbg)
	}
	if got := strings.Count(dbg, "del: FAILED"); got != 1 {
		t.Fatalf("del: FAILED lines = %d, want 1:\n%s", got, dbg)
	}
	// No re-ingest: the retry is the history-hit path, exactly one skip.
	if got := strings.Count(dbg, "skip: "); got != 1 {
		t.Fatalf("skip lines = %d, want 1 (the retry must be a history hit):\n%s", got, dbg)
	}
	// Only the two clean runs produced output artifacts — the retry ran
	// nothing (the precheck classified it as a history hit before any
	// unit started), so there is no duplicate ingest row.
	if outs := sfuOutputs(t, dir); len(outs) != 2 {
		t.Fatalf("output artifacts = %v, want exactly one per clean run", outs)
	}
	// And exactly TWO batch runs ever started: the failed-delete file's
	// ingest and the second clean unit's — the retry ran nothing (the
	// precheck classified it as a history hit before any batch started).
	if got := strings.Count(dbg, "batch: run end"); got != 2 {
		t.Fatalf("batch run lines = %d, want 2 (no re-ingest on the retry):\n%s", got, dbg)
	}
}
