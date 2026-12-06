package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitDebugLog polls the session debug file until it contains want. The
// child creates the log at startup, so a missing file just means it has not
// started yet — keep polling instead of failing the glob. Untagged (used by
// both the unix e2e files and the portable coalescing pins).
func waitDebugLog(t *testing.T, dir, want string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		hits, _ := filepath.Glob(filepath.Join(dir, "sfu-monitor-debug-*.log"))
		if len(hits) > 0 {
			b, err := os.ReadFile(hits[0])
			if err == nil && strings.Contains(string(b), want) {
				return string(b)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	dbgPath := findSessionDebugLog(t, dir)
	b, _ := os.ReadFile(dbgPath)
	t.Fatalf("timed out waiting for %q in %s:\n%s", want, dbgPath, b)
	return ""
}

// waitGone polls until path no longer exists (a -del unit deleted).
func waitGone(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s to be deleted", path)
}

// waitStays polls until path has existed for the whole window.
func waitStays(t *testing.T, path string, window time.Duration) {
	t.Helper()
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s vanished (%v) when it must stay", path, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// findSessionDebugLog locates the monitor session's own -debug file (CWD
// convention, sfu-monitor-debug-<stamp>.log). Untagged on purpose: the
// unix-only iter-2 helpers file cannot host it — monitor_test.go (also
// untagged) calls it, and a tagged definition breaks GOOS=windows vet.
func findSessionDebugLog(t *testing.T, dir string) string {
	t.Helper()
	hits, err := filepath.Glob(filepath.Join(dir, "sfu-monitor-debug-*.log"))
	if err != nil || len(hits) == 0 {
		t.Fatalf("no sfu-monitor-debug-*.log in %s", dir)
	}
	return hits[0]
}
