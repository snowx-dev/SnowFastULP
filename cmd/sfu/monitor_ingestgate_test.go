package main

// Archive-aware ingest gate pins (2026-11-30 owner round): the seen-size map
// re-opens a recorded file whose size DROPPED (restart-from-scratch), not
// only one that grew; the truncated-structural skip and the complete-bypass
// live in internal/ingestgate's own suite (sfu's .txt candidates carry no
// container verdict). Subprocess e2e: real binary, scratch config/history.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// shrinkFixtures: the full download (U2/D1/R1) and the restart-from-scratch
// re-download that arrives SMALLER with different lines.
var shrinkLinesFull = []string{
	"https://site-full.example:alpha:secret-one",
	"https://site-full.example:alpha:secret-one",
	"https://site-full.example:beta:secret-two",
	"not a credential line at all",
}

var shrinkLinesRestart = []string{
	"https://site-restart.example:alpha:secret-one",
}

func writeShrinkFixture(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func countDebugEvent(t *testing.T, dir, want string) int {
	t.Helper()
	hits, err := filepath.Glob(filepath.Join(dir, "sfu-monitor-debug-*.log"))
	if err != nil || len(hits) == 0 {
		return 0
	}
	b, err := os.ReadFile(hits[0])
	if err != nil {
		return 0
	}
	return strings.Count(string(b), want)
}

func waitDebugCount(t *testing.T, dir, want string, n int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if countDebugEvent(t, dir, want) >= n {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	dbgPath := findSessionDebugLog(t, dir)
	b, _ := os.ReadFile(dbgPath)
	t.Fatalf("timed out waiting for %q ×%d in %s:\n%s", want, n, dbgPath, b)
}

// A seen file that SHRINKS below its recorded size (Telegram
// restart-from-scratch: the re-download shrinks the file toward 0 and
// regrows) is re-opened and re-ingested with the new content, exactly like
// the growth re-open.
func TestMonitorShrinkReopensRestartDownload(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(watch, "restart.txt")
	writeShrinkFixture(t, fixture, shrinkLinesFull)

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-debug")
	defer func() {
		if code := p.interrupt(t); code != 130 {
			t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
		}
	}()
	// The full download ingests (no -del: the file stays so the restart can
	// shrink it).
	waitDebugLog(t, dir, "batch: run end", 60*time.Second)
	// Restart-from-scratch: the file SHRINKS below its recorded size.
	if err := os.WriteFile(fixture, []byte(strings.Join(shrinkLinesRestart, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitDebugLog(t, dir, "resume: ", 30*time.Second)
	// The re-opened file re-gates and re-ingests with the new content.
	waitDebugCount(t, dir, "batch: start files=1", 2, 60*time.Second)
	dbg := waitDebugLog(t, dir, "resume: ", 5*time.Second)
	if !strings.Contains(dbg, "changed since ingest") {
		t.Fatalf("shrink re-open event missing 'changed since ingest':\n%s", dbg)
	}
	// The re-run actually ingested the restart content (its unique line is
	// in the library output).
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		found := false
		outs, err := filepath.Glob(filepath.Join(dir, "sfu_*.txt"))
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range outs {
			b, err := os.ReadFile(o)
			if err == nil && strings.Contains(string(b), "site-restart.example") {
				found = true
			}
		}
		if found {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("restart content never re-ingested: outputs %v", sfuOutputs(t, dir))
}
