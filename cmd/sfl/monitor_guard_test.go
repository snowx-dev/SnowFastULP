package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

// F2 (dev/0.4 review HIGH #2): -monitor -del -env with the -env output
// (secrets dirs under -o) inside the watched tree is refused at session
// start, before the first poll. The session-excluded set is in-memory, so a
// RESTARTED session re-ingested the previous session's copied .env and -del
// deleted it (RED observed on the 508e170 binary, review repro f7 shape).
// The classic sfl_<stamp>.txt output is no discovery candidate
// (sflog.IsSourceCandidate), so the refusal stays -env-scoped.
func TestMonitorDelRefusesEnvOutputInWatchedTree(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	envFile := filepath.Join(watched, "log1", ".env")
	if err := os.MkdirAll(filepath.Dir(envFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, []byte("K=V\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.OutputDir = filepath.Join(watched, "out") + string(os.PathSeparator)
	cfg.Env, cfg.DeleteSources = true, true
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Pre-fix the loop starts: stop it so the RED terminates (timer
		// flip — stopAfter would race the immediate capture teardown).
		go h.stopBetweenBatches(time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	var uerr *usageError
	if !errors.As(loopErr, &uerr) || !strings.Contains(loopErr.Error(), "cannot nest the output inside the watched tree") {
		t.Fatalf("want startup usage refusal, got %v:\n%s", loopErr, stderr)
	}
	if strings.Contains(stderr, "DONE") {
		t.Fatalf("no poll may run before the refusal:\n%s", stderr)
	}
	if _, err := os.Stat(envFile); err != nil {
		t.Fatalf("nothing may be deleted: %v", err)
	}
}

// Control: the same nested -env output WITHOUT -del starts and ingests (the
// refusal is -del-scoped; exclusion covers a single session).
func TestMonitorEnvOutputInWatchedTreeWithoutDelRuns(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	writeHistoryZip(t, filepath.Join(watched, "good.zip"), "Passwords.txt",
		"URL: https://envctl.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.OutputDir = filepath.Join(watched, "out") + string(os.PathSeparator)
	cfg.Env = true
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if !strings.Contains(stderr, "DONE") {
		t.Fatalf("control must ingest:\n%s", stderr)
	}
}

// F4 (review MINOR 1): one unreadable subdirectory skips that subtree only;
// the rest of the tree still ingests and the skip is reported ONCE per
// session. RED (508e170 binary, review repro f6): every poll aborted the
// whole walk — 9x `permission denied`, Runs 0, W/ok never ingested.
func TestMonitorUnreadableSubdirSkipped(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads chmod 000 dirs")
	}
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	locked := filepath.Join(watched, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(watched, "ok"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryZip(t, filepath.Join(watched, "ok", "good.zip"), "Passwords.txt",
		"URL: https://walk.example\nUSER: u\nPASS: p\n")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 3*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if !strings.Contains(stderr, "DONE") {
		t.Fatalf("readable subtree must still ingest:\n%s", stderr)
	}
	if n := strings.Count(stderr, "permission denied"); n != 1 {
		t.Fatalf("unreadable subtree reported %d times, want once:\n%s", n, stderr)
	}
}

// F4 root case: an unreadable watched ROOT keeps returning the walk error
// (the poll reports it and keeps polling). fs.SkipDir from the root
// callback would make WalkDir return a silent nil with zero candidates.
func TestMonitorCandidatesUnreadableRootErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads chmod 000 dirs")
	}
	root := filepath.Join(t.TempDir(), "w")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	skipped := 0
	if _, err := monitorCandidates(root, false, nil, nil, func(string, error) { skipped++ }); err == nil {
		t.Fatal("unreadable root must surface the walk error")
	}
	if skipped != 0 {
		t.Fatalf("root error must not route through onSkip (got %d)", skipped)
	}
}

// F5 (review MINOR 4): a failed monitor -del is retried. The first deletion
// fails (injected through the staged-delete hook the clean run's deletion
// goes through); the unit stays unseen, the next poll's history-hit path
// re-attempts the deletion with the recorded run's results, and the file is
// gone with no second row and no second stderr failure line. RED: the
// history-hit path marked the unit seen and the file stayed forever.
func TestMonitorFailedDelRetriedOnHistoryHit(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "Passwords.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://retry.example\nUSER: u\nPASS: p\n")
	var stages atomic.Int32
	oldHook := afterHistoryDeleteStage
	t.Cleanup(func() { afterHistoryDeleteStage = oldHook })
	afterHistoryDeleteStage = func([]history.StagedPath) error {
		if stages.Add(1) == 1 {
			return errors.New("injected first-delete failure")
		}
		return nil
	}
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go func() {
			// Root cause of the old flake: the FIRST staged delete MOVES the
			// source to quarantine before the injected failure (and its
			// restore) — a 2ms os.Stat poll can catch that transient absence,
			// force the interrupt mid-batch, and strand the retry. Require
			// the retry to have actually run (stages >= 2) before forcing;
			// 10s leaves margin under suite load.
			waitUntil(10*time.Second, func() bool {
				_, err := os.Stat(src)
				return os.IsNotExist(err) && stages.Load() >= 2
			})
			h.forced.Store(true) // loop idle: the retry ran on the skip arm
		}()
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("failed -del must be retried until the source is gone (err=%v):\n%s", err, stderr)
	}
	if n := stages.Load(); n != 2 {
		t.Fatalf("staged deletions = %d, want 2 (failed + one retry)", n)
	}
	if n := strings.Count(stderr, "sfl: -monitor: delete"); n != 1 {
		t.Fatalf("delete-failure lines = %d, want 1:\n%s", n, stderr)
	}
	if strings.Contains(stderr, "DONE") {
		t.Fatalf("a retry must not fabricate a DONE row:\n%s", stderr)
	}
}

// F6 (review MINOR 5): a monitor unit's run ctx derives from the SESSION
// ctx, so a signal the session already took (between the loop's last
// interrupted() check and run()) stops the unit instead of letting it run
// to completion. The real-signal window is microseconds; this pins the
// invariant: a pre-cancelled session ctx takes run()'s interrupt path.
func TestRunDerivesCtxFromMonitorSession(t *testing.T) {
	exitCode := restoreSignalSeams(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "logs")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "Passwords.txt"),
		[]byte("URL: https://session.example\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sessionCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = run(runConfig{Input: in, OutputDir: filepath.Join(dir, "out"), Workers: 1, NoTUI: true,
		RunStamp: "20261123_091000", QuietRecap: true,
		SessionCtx: sessionCtx, SessionSignaled: func() bool { return true }})
	if *exitCode != 130 {
		t.Fatalf("a unit under a cancelled session must take the interrupt path (exit %d, want 130)", *exitCode)
	}
}
