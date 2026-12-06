package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SFU-5: one logical source counts as ONE skipped file, even while its failed
// -del retry keeps re-classifying it as a history hit every poll. The retry
// path deliberately stays unmarked (so the next poll retries), so the skip
// tally needs its own once-per-key guard or each failed poll inflates the
// session's skipped count. Unprivileged only (chmod 0555 does not stop root).
func TestMonitorFailedDeleteRetryCountsSkipOnce(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged user")
	}
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "input.txt")
	if err := os.Chmod(watch, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(watch, 0o755) })

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-del", "-debug")
	p.waitStderr(t, "sfu: -monitor: del", 30*time.Second)
	path := findSessionDebugLog(t, dir)
	retries := 0
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(path)
		retries = strings.Count(string(b), "del: RETRY FAILED")
		if retries >= 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if retries < 2 {
		t.Fatalf("only %d retry failures logged; need >=2 to observe re-counting", retries)
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	out := p.stderr.String()
	if strings.Contains(out, "files skipped") {
		t.Fatalf("one source's failed retries inflated the skipped tally:\n%s", out)
	}
	if !strings.Contains(out, "1 file skipped") {
		t.Fatalf("the skipped source must tally exactly once:\n%s", out)
	}
}

// SFU-6: a symlink alias inside the watched tree resolves to the same
// canonical file and must be deduped out of the approved batch — one logical
// file, one run. Scheduling both spellings ran the file twice and the second
// run's history check read as a spurious skip.
func TestMonitorSymlinkAliasRunsOncePerBatch(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	real := writeMonitorFixture(t, watch, "z-real.txt")
	alias := filepath.Join(watch, "a-alias.txt")
	if err := os.Symlink(real, alias); err != nil {
		t.Skipf("symlink: %v", err)
	}

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-debug")
	p.waitStderr(t, "DONE", 30*time.Second)
	time.Sleep(2500 * time.Millisecond) // >=2 extra polls must not re-run it
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}

	logPath := findSessionDebugLog(t, dir)
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(b), "batch: run end exit=0"); got != 1 {
		t.Fatalf("symlink alias produced %d batch runs, want exactly 1:\n%s", got, b)
	}
	if outs := sfuOutputs(t, dir); len(outs) != 1 {
		t.Fatalf("want exactly 1 output artifact, got %v", outs)
	}
}
