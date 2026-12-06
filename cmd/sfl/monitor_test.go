package main

// -monitor mode tests (plan v6 §II.14 deltas): usage, candidate walk
// filtering, and the loop end to end —
// exact inputs, session-seen, record-then-skip, -odr, self-output exclusion,
// interrupt (between batches and mid-batch), -silent quiet, -no-tui plain
// recaps, and the -json FILE truncate-once / survives-across-runs contract.
// In-process loop tests shrink the real-time seams and stub the loop's exit
// seam (exitMonitorInterrupted) and, where a mid-batch signal is simulated,
// the force-exit seam so WatchInterrupt's grace timer cannot kill the test
// binary. Subprocess tests pin the real usage errors and one real SIGINT.

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
	"github.com/snowx-dev/SnowFastULP/internal/termctl"
)

// --- unit: the candidate walk ---

func TestMonitorCandidatesFilters(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(sub, "b.zip")
	drop := filepath.Join(dir, "a.zip")
	for _, p := range []string{keep, drop} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// M7: a photo never matches the discovery filters — not a candidate at
	// all (no run, no row, no seen entry).
	photo := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(photo, []byte("jpeg bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A symlinked source resolves through os.Stat exactly like normal
	// discovery accepts it — the walk must not skip the link itself.
	link := filepath.Join(dir, "linked.zip")
	if err := os.Symlink(keep, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	key := func(p string) string {
		// The production key function (monitorKey, 4th review fix 3):
		// canonical, symlink-resolved — linked.zip keys as b.zip.
		k, err := monitorKey(p)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	seen := map[string]monitorStamp{}
	dropInfo, err := os.Stat(drop)
	if err != nil {
		t.Fatal(err)
	}
	seen[key(drop)] = monitorStampOf(dropInfo)
	excluded := map[string]struct{}{key(filepath.Join(dir, "gone.zip")): {}}
	got, err := monitorCandidates(dir, false, seen, excluded)
	if err != nil {
		t.Fatal(err)
	}
	// b.zip, linked.zip (→ b.zip's stats); photo.jpg and the seen a.zip drop.
	if len(got) != 2 {
		t.Fatalf("candidates = %+v, want [b.zip linked.zip]", got)
	}
	byPath := map[string]monitorCandidate{}
	for _, c := range got {
		byPath[c.path] = c
	}
	if _, ok := byPath[photo]; ok {
		t.Fatalf("photo.jpg must not be a candidate: %+v", got)
	}
	for _, p := range []string{keep, link} {
		c, ok := byPath[p]
		if !ok {
			t.Fatalf("candidates = %+v, want %s", got, p)
		}
		if c.info.Size() != 1 || c.info.ModTime().IsZero() || c.key != key(p) {
			t.Fatalf("candidate stat not carried: %+v", c)
		}
	}
}

// --- in-process loop harness ---

// monitorLoopHarness shrinks the loop's real-time seams, stubs the loop's
// 130 exit seam (recording the code), and installs a controllable signalForce
// so tests can stop the (otherwise infinite) loop deterministically. The
// returned stop func flips the forced signal between batches: the caller
// must only invoke it while the loop is idle (never mid-run), or
// WatchInterrupt's grace timer would force-exit the test binary.
type monitorLoopHarness struct {
	forced  atomic.Bool
	exitCod chan int
}

func newMonitorLoopHarness(t *testing.T) *monitorLoopHarness {
	t.Helper()
	h := &monitorLoopHarness{exitCod: make(chan int, 1)}
	oldWindow, oldRender := monitorStabilityWindow, monitorRenderEvery
	monitorStabilityWindow, monitorRenderEvery = 20*time.Millisecond, 10*time.Millisecond
	oldExit := exitMonitorInterrupted
	oldForce := signalForce
	oldReg := reg
	exitMonitorInterrupted = func() { h.exitCod <- 130 }
	signalForce = func() bool { return h.forced.Load() }
	// A stop observed from the capture (stopAfter) can land while a unit
	// is in flight — e.g. a RUNNING snapshot already carries the
	// previous row's FAILED — and that run's WatchInterrupt then sees the
	// forced signal at its ctx-done and arms the 5s grace ForceExit
	// before any cleanup runs. Same defusal as the jsonout suite's
	// restoreSignalSeams: a test-private registry (the leaked watcher
	// captured it, so its stale force-exit reaches no later test) plus
	// the no-op force-exit hook (no delayed os.Exit of the test binary).
	reg = termctl.New(io.Discard, nil)
	stubForceExit()
	t.Cleanup(func() {
		monitorStabilityWindow, monitorRenderEvery = oldWindow, oldRender
		exitMonitorInterrupted = oldExit
		signalForce = oldForce
		reg = oldReg
	})
	return h
}

// stopBetweenBatches flips the forced signal after d (the caller sizes d past
// any in-flight run so the flip lands while the loop is sleeping).
func (h *monitorLoopHarness) stopBetweenBatches(d time.Duration) {
	time.Sleep(d)
	h.forced.Store(true)
}

// stopAfter flips the forced signal only after n occurrences of substr have
// rendered (polled from the live capture buffer), with a wall-clock fuse as
// the backstop. A pure timer can land mid-batch under suite load; an
// observed condition pins the flip to the poll sleep between batches.
func (h *monitorLoopHarness) stopAfter(substr string, n int, fuse time.Duration) {
	deadline := time.Now().Add(fuse)
	for time.Now().Before(deadline) {
		buf := monitorCaptureBuf
		if buf == nil {
			break // capture ended: nothing left to observe
		}
		if strings.Count(buf.String(), substr) >= n {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.forced.Store(true)
}

// stubForceExit defuses termctl's force-exit for the REST OF THE TEST
// BINARY, with no restore: a mid-run forced signal leaves run()'s
// WatchInterrupt goroutine armed, and that goroutine fires a real delayed
// os.Exit interruptGrace later — after the test's own cleanup has restored
// every seam — killing whichever test runs next. Same defusal (and same
// reasoning) as the jsonout suite's restoreSignalSeams; the real force-exit
// path is covered by internal/termctl tests.
func stubForceExit() {
	termctl.SetForceExitHook(func() {})
}

// monitorSyncBuf is a mutex-guarded buffer the capture pipes stderr into, so
// stopAfter can poll what has rendered so far while the capture is live.
type monitorSyncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *monitorSyncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *monitorSyncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// monitorCaptureBuf is the live copy of the in-flight captureMonitorStderr
// capture (the suite's monitor tests run serially); nil outside a capture.
var monitorCaptureBuf *monitorSyncBuf

// captureMonitorStderr redirects both stderr spellings the loop and run()
// write to (os.Stderr for recaps, the stderrFile var for table frames) for
// the duration of fn and returns what was written. A copier goroutine drains
// the read end into a pollable buffer (stopAfter observes it live), so w is
// closed explicitly and the copier joined before returning.
func captureMonitorStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	buf := &monitorSyncBuf{}
	monitorCaptureBuf = buf
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(buf, r)
	}()
	oldStderr, oldFile := os.Stderr, stderrFile
	os.Stderr, stderrFile = w, w
	fn()
	os.Stderr, stderrFile = oldStderr, oldFile
	monitorCaptureBuf = nil
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	<-copied
	return buf.String()
}

// monitorTestConfig builds an isolated -monitor runConfig: watched dir, out
// dir, per-run history path, fresh run stamp per file, update checker off.
func monitorTestConfig(t *testing.T, watched string) runConfig {
	t.Helper()
	return runConfig{
		Input:         watched,
		OutputDir:     filepath.Join(t.TempDir(), "out"),
		Workers:       1,
		NoTUI:         false,
		History:       true, // -monitor implies history
		HistoryPath:   filepath.Join(t.TempDir(), "history.sqlite3"),
		RunStamp:      "",
		NoUpdateCheck: true,
		JSONEvery:     10 * time.Millisecond,
	}
}

// waitUntil polls cond every 2ms until it holds or the timeout fires.
func waitUntil(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(2 * time.Millisecond)
	}
	return cond()
}

// countOutputs counts the sfl_*.txt outputs a monitor session wrote.
func countOutputs(outDir string) int {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "sfl_") && strings.HasSuffix(e.Name(), ".txt") {
			n++
		}
	}
	return n
}

// --- in-process: the loop end to end ---

// TestMonitorExactInputsStableOnly: a stable matching archive and a mid-write
// one land together — only the stable one is ingested (§II.14 #1/#2).
func TestMonitorExactInputsStableOnly(t *testing.T) {
	h := newMonitorLoopHarness(t)
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(watched, "stable.zip")
	writeHistoryZip(t, stable, "Passwords.txt", "URL: https://stable.example\nUSER: u\nPASS: p\n")
	mid := filepath.Join(watched, "midwrite.zip")
	writeHistoryZip(t, mid, "Passwords.txt", "URL: https://mid.example\nUSER: m\nPASS: q\n")
	// Keep mid.zip unstable: rewrite it far faster than the (shrunk) window.
	stopWrite := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopWrite:
				return
			default:
				writeHistoryZip(t, mid, "Passwords.txt", fmt.Sprintf("URL: https://mid.example\nUSER: m\nPASS: q%d\n", time.Now().Nanosecond()))
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	defer close(stopWrite)

	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// DONE renders only after the output commits, so the flip lands in
		// the post-batch idle sleep — a blind timer aborts the stable run
		// mid-extraction (real race: 0 outputs, permanently).
		go h.stopAfter("DONE", 1, 2*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if strings.Contains(stderr, "FAILED") {
		t.Fatalf("no file may fail in this fixture:\n%s", stderr)
	}
	out := filepath.Join(cfg.OutputDir)
	ulps, _ := filepath.Glob(filepath.Join(out, "sfl_*.txt"))
	if len(ulps) != 1 {
		t.Fatalf("outputs = %v, want exactly the stable run", ulps)
	}
	body, err := os.ReadFile(ulps[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "stable.example") {
		t.Fatalf("stable archive not ingested:\n%s", body)
	}
	if strings.Contains(string(body), "mid.example") {
		t.Fatalf("mid-write archive must not be ingested:\n%s", body)
	}
	if !strings.Contains(stderr, "DONE") {
		t.Fatalf("a DONE row must render:\n%s", stderr)
	}
}

// TestMonitorSeenNoRetrigger: once a file completed (DONE), it never runs
// again this session (§II.14 #3).
func TestMonitorSeenNoRetrigger(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	// Two matching files: one DONE early, one dropped later — both run
	// exactly once.
	first := filepath.Join(watched, "one.zip")
	writeHistoryZip(t, first, "Passwords.txt", "URL: https://one.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		second := filepath.Join(watched, "two.zip")
		go func() {
			waitUntil(2*time.Second, func() bool { return countOutputs(cfg.OutputDir) >= 1 })
			writeHistoryZip(t, second, "Passwords.txt", "URL: https://two.example\nUSER: v\nPASS: w\n")
			h.stopBetweenBatches(300 * time.Millisecond)
		}()
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if got := countOutputs(cfg.OutputDir); got != 2 {
		t.Fatalf("output files = %d, want 2 (one run per file, no re-trigger): %v", got, mustGlob(t, cfg.OutputDir))
	}
	if strings.Count(stderr, "DONE") < 1 || strings.Contains(stderr, "FAILED") {
		t.Fatalf("want two DONE rows, no FAILED:\n%s", stderr)
	}
}

func mustGlob(t *testing.T, dir string) []string {
	t.Helper()
	out, _ := filepath.Glob(filepath.Join(dir, "sfl_*.txt"))
	return out
}

// An all-reject zero-yield unit (every line parse-rejected, nothing emitted,
// no dupes/secrets/cookies) keeps the FAILED verdict — the 2026-11-29 zero-
// yield lock. The salvage gate drops R (rejected records are not data that
// came in), so the row renders FAILED with the typed reason and the session
// subtitle never publishes.
func TestMonitorAllRejectZeroYieldStaysFailed(t *testing.T) {
	watched := t.TempDir()
	source := filepath.Join(watched, "mixed.zip")
	writeHistoryZip(t, source, "Passwords.txt",
		"URL: plain_x.example\nUSER: u\nPASS: p\n"+
			"URL: y_x.example\nUSER: u2\nPASS: p2\n")
	cfg := monitorTestConfig(t, watched)
	stderr, log := monitorHistorySession(t, cfg, func(log string) bool {
		return strings.Contains(log, "fail: "+source)
	})
	if !strings.Contains(stderr, "FAILED") || !strings.Contains(stderr, "parse error") {
		t.Errorf("all-reject zero-yield unit must render FAILED with its reason:\n%s", stderr)
	}
	if strings.Contains(stderr, "DONE") {
		t.Errorf("zero-yield failure must never render a DONE stats cell:\n%s", stderr)
	}
	if strings.Contains(stderr, "unique ") {
		t.Errorf("zero-yield failure must not publish top-of-table totals:\n%s", stderr)
	}
	if !strings.Contains(log, "fail: "+source) {
		t.Errorf("zero-yield failure must keep its fail: line:\n%s", log)
	}
}

// A hard-error salvage (truncated multi-volume RAR, first member decoded)
// keeps the 2026-11-25 glass-half-full shape: the unit feeds its counts into
// the batch like a clean one and the error stays in the diagnostics. With a
// zero-yield sibling in the same batch the row reads orange DONE (2026-11-30
// owner run-status UX: the batch carried data; the broken sibling's
// top-level bad-archive issue tints the row and names the reason, the
// top-of-table total UDR still carries the salvage counts).
func TestMonitorSalvageCountsPublishDespiteFailedRow(t *testing.T) {
	watched := t.TempDir()
	parts := writeSalvageVolumeSet(t, watched, 12)
	for _, p := range parts[3:] { // keep part01..03: the first member salvages
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	broken := filepath.Join(watched, "broken.zip")
	if err := os.WriteFile(broken, []byte("not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	stderr, log := monitorHistorySession(t, cfg, func(log string) bool {
		// Stop only after BOTH units' fail lines: stopping on the first
		// races the batch row's completion and lands a STOPPED mid-batch.
		return strings.Count(log, "fail: ") >= 2
	})
	if !strings.Contains(stderr, "bad archive") {
		t.Errorf("mixed batch must carry the broken sibling's typed reason:\n%s", stderr)
	}
	if !regexp.MustCompile(`(?m)^ +[0-9]+ +[0-9:]+ +1 +[0-9.]+ [A-Z]+ +DONE [0-9:]+ +bad archive`).MatchString(monitorANSIRe.ReplaceAllString(stderr, "")) {
		t.Errorf("a batch that carried data must render DONE with the reason cell:\n%s", stderr)
	}
	if !strings.Contains(stderr, "U:9") {
		t.Errorf("the salvage counts must render on the row:\n%s", stderr)
	}
	if !strings.Contains(log, "fail: "+broken) || !strings.Contains(stderr, "sfl: -monitor: "+broken) {
		t.Errorf("hard-error salvage keeps its fail: line and diagnostic:\n%s\n%s", log, stderr)
	}
	// The pipe snapshot carries the table only (no title/subtitle), so the
	// A1 publish assertion rides the pty harness:
	// TestMonitorFailedBatchWithSalvagePublishesTotals.
}

// TestMonitorOdrNoReExtractLoop: a dry-run monitor ingests each file once
// (session-seen) and never mutates the library (§II.14 #4).
func TestMonitorOdrNoReExtractLoop(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "src.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://odr.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.DryRun = true
	cfg.LibraryDir = filepath.Join(t.TempDir(), "odr-lib")
	cfg.OutputDir = ""
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Stop on the DONE row, not a blind timer: the row renders at
		// syncTable strictly AFTER the run commits, so the flip can never
		// abort the unit mid-extraction (the load-flake class that
		// intermittently zeroed the outputs — F1 fix family).
		go h.stopAfter("DONE", 1, 2*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if _, err := os.Stat(cfg.LibraryDir); !os.IsNotExist(err) {
		t.Fatalf("-odr must not create the library: stat err = %v", err)
	}
	if strings.Contains(stderr, "FAILED") {
		t.Fatalf("the dry run must be clean:\n%s", stderr)
	}
	if !strings.Contains(stderr, "DONE") {
		t.Fatalf("one DONE row must render:\n%s", stderr)
	}
}

// TestMonitorExcludesOwnOutputs: run outputs landing in the watched dir are
// added to the excluded set after the producing run and never re-ingested
// (§II.14 #5). With -o pointing AT the watched dir, exactly one output file
// may exist and no second row may run.
func TestMonitorExcludesOwnOutputs(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "src.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://self.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.OutputDir = watched // -o defaults to the watched tree in the smallest case
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Stop on the DONE row (renders strictly after the output
		// commits) so the flip can't abort the run before the output
		// lands — same load-flake class as the stable-only pin.
		go h.stopAfter("DONE", 1, 2*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if got := countOutputs(watched); got != 1 {
		t.Fatalf("output files in watched dir = %d, want 1 (outputs excluded, never re-ingested): %v", got, mustGlob(t, watched))
	}
	if strings.Contains(stderr, "FAILED") {
		t.Fatalf("no FAILED row expected:\n%s", stderr)
	}
}

// TestMonitorInterruptDuringBatch: a signal mid-batch stops the current file
// through run()'s own graceful path, stops the row (STOPPED), prints the
// final frame, and exits 130 — the loop owns the exit (§II.14 #7).
func TestMonitorInterruptDuringBatch(t *testing.T) {
	// The mid-run flip leaks a WatchInterrupt goroutine whose 5s grace
	// ForceExit would land on the shared registry in whichever test is
	// running when it fires (the jsonout suite's restoreSignalSeams
	// pattern): isolate a private registry for this test so the stale
	// force-exit can never reach a later test, and stub the hook besides.
	oldReg := reg
	reg = termctl.New(io.Discard, nil)
	t.Cleanup(func() { reg = oldReg })
	stubForceExit()
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "slow.zip")
	// 5MB of incompressible random junk keeps extraction busy long enough
	// that the forced signal provably lands mid-run, not between batches.
	junk := make([]byte, 5<<20)
	rand.Read(junk)
	writeHistoryZip(t, src, "Passwords.txt", string(junk)+"\nURL: https://stop.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Flip the forced signal while the first (and only) file runs: the
		// run's output file existing proves the batch began.
		go func() {
			waitUntil(2*time.Second, func() bool { return countOutputs(cfg.OutputDir) >= 1 })
			h.forced.Store(true)
		}()
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if !strings.Contains(stderr, "STOPPED") {
		t.Fatalf("the interrupted row must render STOPPED:\n%s", stderr)
	}
	if strings.Contains(stderr, "FAILED") {
		t.Fatalf("a signal interrupt is not a failure:\n%s", stderr)
	}
}

// TestMonitorSilentQuietBothStreams: -silent keeps both streams quiet across
// a full cycle while the loop still ingests; the stop message is suppressed
// too (§II.14 #10).
func TestMonitorSilentQuietBothStreams(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "src.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://quiet.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.Silent = true
	cfg.NoTUI = true      // -silent implies it
	cfg.QuietRecap = true // main derives this from -silent
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(200 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if strings.TrimSpace(stderr) != "" {
		t.Fatalf("-silent must keep both streams quiet, got:\n%s", stderr)
	}
	if got := countOutputs(cfg.OutputDir); got != 1 {
		t.Fatalf("the quiet loop must still ingest: %d outputs", got)
	}
}

// TestMonitorNoTuiPlainRecaps: -monitor -no-tui renders no table, and the
// per-run recap output stays on stderr (§II.14 #12).
func TestMonitorNoTuiPlainRecaps(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "src.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://plain.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.NoTUI = true
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(250 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if strings.Contains(stderr, "time      files") {
		t.Fatalf("-no-tui must not render the table:\n%s", stderr)
	}
	if !strings.Contains(stderr, "COMPLETE") {
		t.Fatalf("the plain per-run recap must print:\n%s", stderr)
	}
	if got := countOutputs(cfg.OutputDir); got != 1 {
		t.Fatalf("one output expected, got %v", mustGlob(t, cfg.OutputDir))
	}
}

// TestMonitorNoTuiFailedUnitNoBox: under -monitor -no-tui a monitor-FAILED
// zero-yield unit prints no per-unit recap box (its ✓ COMPLETE header would
// misread the failure); the failure stays visible via the diagnostic and the
// all-failed line, and a clean unit's box still prints.
func TestMonitorNoTuiFailedUnitNoBox(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	bad := filepath.Join(watched, "bad.zip")
	writeHistoryZip(t, bad, "Passwords.txt", "URL: https://bad.example\nUSER: u\nPASS: p\n")
	raw, err := os.ReadFile(bad)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0xFF // corrupt: every run fails
	if err := os.WriteFile(bad, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// Candidates are path-sorted, so bad.zip runs before good.zip.
	writeHistoryZip(t, filepath.Join(watched, "good.zip"), "Passwords.txt",
		"URL: https://good.example\nUSER: v\nPASS: q\n")
	cfg := monitorTestConfig(t, watched)
	cfg.NoTUI = true
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Stop on the SECOND COMPLETE (both the clean unit's box and the
		// session exit summary have rendered by then). Count=1 can flip
		// inside the clean unit's rollup window: the loop's post-run
		// interrupted() check then breaks before the row opens, no runs
		// and no rows, and the quiet gate nils the session summary the pin
		// counts on
		// (~25% spurious red, review round 3 contract lane). Under the
		// bug both boxes render (count=2) and the deterministic RED is
		// the strings.Cut assertion below: the bad unit's box always
		// precedes its diagnostic.
		go h.stopAfter("COMPLETE", 2, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if n := strings.Count(stderr, "COMPLETE"); n != 2 {
		t.Fatalf("COMPLETE occurrences = %d, want exactly 2 (clean unit's box + session summary):\n%s", n, stderr)
	}
	if !strings.Contains(stderr, "sfl: -monitor: "+bad+":") {
		t.Fatalf("the failed unit's diagnostic must print:\n%s", stderr)
	}
	// No COMPLETE may render before the failed unit's diagnostic.
	if before, _, _ := strings.Cut(stderr, "sfl: -monitor: "+bad+":"); strings.Contains(before, "COMPLETE") {
		t.Fatalf("COMPLETE rendered before the failed unit's diagnostic:\n%s", stderr)
	}
	if !strings.Contains(stderr, "sfl: all 1 source(s) failed") {
		t.Fatalf("the all-failed line must print:\n%s", stderr)
	}
}

// TestMonitorTableModeFailedUnitNoBox: table mode owns the output — no
// per-unit recap box prints for a FAILED unit, while the failure diagnostic
// still does (the -no-tui sibling pin is TestMonitorNoTuiFailedUnitNoBox).
func TestMonitorTableModeFailedUnitNoBox(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	bad := filepath.Join(watched, "bad.zip")
	writeHistoryZip(t, bad, "Passwords.txt", "URL: https://table.example\nUSER: u\nPASS: p\n")
	raw, err := os.ReadFile(bad)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0xFF // corrupt: every run fails
	if err := os.WriteFile(bad, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.QuietRecap = true // main derives this from -silent; table mode adds it in the loop (tableOn)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Stop on the failed unit's diagnostic — it prints the moment the
		// unit fails, well before the fuse. (The old stopAfter("FAILED", 2)
		// could not satisfy before its fuse: the second FAILED cell only
		// renders in the epilogue's final snapshot, so every run burned
		// the full timeout.)
		go h.stopAfter("sfl: -monitor: "+bad+":", 1, 2*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	// Table mode owns the output: no PER-UNIT recap box (the run()'s
	// "Input N archives / Lines N parsed" card). The all-failed SESSION
	// summary box may render — it carries the table's row count (Runs 1),
	// not a per-unit recap.
	if strings.Contains(plain, "parsed") || strings.Contains(plain, "archives") {
		t.Fatalf("table mode must not print a per-unit recap box:\n%s", stderr)
	}
	if !regexp.MustCompile(`(?m)Runs +1\b`).MatchString(plain) {
		t.Fatalf("the all-failed session summary must show the table's row count (Runs 1):\n%s", stderr)
	}
	if !strings.Contains(stderr, "sfl: -monitor: "+bad+":") {
		t.Fatalf("the failed unit's diagnostic must print:\n%s", stderr)
	}
}

// TestMonitorJSONFileTruncateOnceSurvivesAcrossRuns: the -json FILE target
// opens once per invocation (truncating a previous session's content) and
// the shared writer keeps this invocation's run-1 events alive past run-2
// (§II.14 #11). Also pins stdout purity under -json -.
func TestMonitorJSONFileTruncateOnceSurvivesAcrossRuns(t *testing.T) {
	h := newMonitorLoopHarness(t)
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	one := filepath.Join(watched, "one.zip")
	writeHistoryZip(t, one, "Passwords.txt", "URL: https://one.example\nUSER: u\nPASS: p\n")
	jsonFile := filepath.Join(dir, "stream.ndjson")
	if err := os.WriteFile(jsonFile, []byte("PREVIOUS SESSION\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.JSONOut = jsonFile
	cfg.JSONEvery = 5 * time.Millisecond
	var loopErr error
	_ = captureMonitorStderr(t, func() {
		two := filepath.Join(watched, "two.zip")
		go func() {
			waitUntil(2*time.Second, func() bool { return countOutputs(cfg.OutputDir) >= 1 })
			writeHistoryZip(t, two, "Passwords.txt", "URL: https://two.example\nUSER: v\nPASS: w\n")
			h.stopBetweenBatches(300 * time.Millisecond)
		}()
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	raw, err := os.ReadFile(jsonFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "PREVIOUS") {
		t.Fatalf("the FILE must be truncated at invocation start:\n%s", raw)
	}
	starts, summaries := 0, 0
	for _, ln := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if ln == "" {
			continue
		}
		var ev struct {
			Event string `json:"event"`
		}
		if err := json.Unmarshal([]byte(ln), &ev); err != nil {
			t.Fatalf("stream line is not valid JSON: %v\n%s", err, ln)
		}
		switch ev.Event {
		case "start":
			starts++
		case "summary":
			summaries++
		}
	}
	if starts < 2 || summaries < 2 {
		t.Fatalf("run-1 events must survive run-2 (starts=%d summaries=%d):\n%s", starts, summaries, raw)
	}
}

// TestMonitorJSONStdoutPurity: with -json - under -monitor, stdout carries
// only NDJSON lines (§II.14 #11 purity recipe).
func TestMonitorJSONStdoutPurity(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "src.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://pure.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.JSONOut = "-"
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	var loopErr error
	_ = captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(200 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	os.Stdout = oldStdout
	w.Close()
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if ln == "" {
			continue
		}
		var ev struct {
			Event string `json:"event"`
		}
		if err := json.Unmarshal([]byte(ln), &ev); err != nil {
			t.Fatalf("stdout line is not pure NDJSON: %v\n%q", err, ln)
		}
	}
}

// TestMonitorJSONTargetInTreeRejected: the existing in-tree -json target
// collision rejection stays unchanged under -monitor (§II.7).
func TestMonitorJSONTargetInTreeRejected(t *testing.T) {
	watched := t.TempDir()
	src := filepath.Join(watched, "src.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://x.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.JSONOut = filepath.Join(watched, "stream.ndjson")
	err := runMonitor(cfg, 20*time.Millisecond)
	if err == nil {
		t.Fatal("an in-tree -json target must be rejected")
	}
	var targetErr *jsonOutTargetError
	if !errors.As(err, &targetErr) {
		t.Fatalf("want a jsonOutTargetError (usage exit 2), got %v", err)
	}
}

// --- unit: U/D/R parity between a per-file monitor run and a plain run ---

// TestMonitorUDRParityWithPlainRun: the monitor result's U/D/R must equal a
// non-monitor single-file run's counts for the same input (§II.11 gate).
func TestMonitorUDRParityWithPlainRun(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "pair.zip")
	const first = "URL: https://pair.example\nUSER: u\nPASS: p\n"
	body := first + first + "URL: https://pair.example\nUSER: u\nPASS: q\nGARBAGE LINE\n"
	writeHistoryZip(t, src, "Passwords.txt", body)
	cfg := runConfig{
		Input: src, OutputDir: filepath.Join(dir, "out"), Workers: 1, NoTUI: true, QuietRecap: true,
		JSONOut: filepath.Join(dir, "plain.ndjson"), JSONEvery: time.Second,
	}
	if err := run(cfg); err != nil {
		t.Fatalf("plain run: %v", err)
	}
	frames := readJSONL(t, cfg.JSONOut)
	lines := frames[len(frames)-1]["summary"].(map[string]any)["lines"].(map[string]any)
	if lines["unique"] != float64(2) || lines["dupes"] != float64(1) || lines["rejected"] != nil {
		t.Fatalf("plain parsed line counters (junk ignored) = %v", lines)
	}
	cfg.OutputDir, cfg.JSONOut = filepath.Join(dir, "mon-out"), ""
	cfg.Monitor = &monitorRunResult{}
	if err := run(cfg); err != nil {
		t.Fatalf("monitor run: %v", err)
	}
	if m := cfg.Monitor; m.U != 2 || m.D != 1 || m.R != 0 {
		t.Errorf("plain monitor result = %d/%d/%d, want 2/1/0", m.U, m.D, m.R)
	}

	seed := filepath.Join(dir, "seed.zip")
	writeHistoryZip(t, seed, "Passwords.txt", first)
	cfg.OutputDir, cfg.LibraryDir = "", filepath.Join(dir, "library")
	cfg.Input, cfg.Monitor = seed, nil
	if err := run(cfg); err != nil {
		t.Fatalf("seed library: %v", err)
	}
	cfg.Input = src
	for _, tc := range []struct {
		name string
		dry  bool
		u, d int64
	}{
		{"preview", true, 1, 2}, {"add", false, 1, 2}, {"all_dest_hits", false, 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &monitorRunResult{}
			cfg.Monitor, cfg.DryRun = m, tc.dry
			if err := run(cfg); err != nil {
				t.Fatal(err)
			}
			if m.U != tc.u || m.D != tc.d || m.R != 0 || m.U+m.D+m.R != 3 {
				t.Errorf("library monitor result = %d/%d/%d, want %d/%d/0", m.U, m.D, m.R, tc.u, tc.d)
			}
		})
	}
}

func TestMonitorFailureReasonsUseTypedIssues(t *testing.T) {
	for _, tc := range []struct {
		kind sflog.IssueKind
		err  error
		want string
	}{
		{sflog.IssueMissingVolume, io.ErrUnexpectedEOF, "missing part"},
		{sflog.IssueParseError, fmt.Errorf("wrapped: %w", sflog.ErrNotAnArchive), "bad archive"},
		{sflog.IssuePasswordNotFound, zip.ErrChecksum, "password?"},
		{sflog.IssueParseError, zip.ErrChecksum, "parse error"},
		{sflog.IssueParseError, io.ErrUnexpectedEOF, "read error"},
	} {
		if got := monitorIssueReason(tc.kind, tc.err).String(); got != tc.want {
			t.Errorf("reason for %s/%v = %q, want %q", tc.kind, tc.err, got, tc.want)
		}
	}
	// Invariant: data cells accept only terse fixed labels, not decoder prose.
	for issue := monitorNoFailure; issue <= monitorMissingPart; issue++ {
		if label := issue.String(); len(label) > 14 || strings.ContainsAny(label, "\x1b\n\r") {
			t.Errorf("unsafe reason cell %q", label)
		}
	}
}

func TestMonitorOrphanArchiveReason(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "orphan.part2.rar")
	if err := os.WriteFile(src, []byte("orphan part"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := &monitorRunResult{}
	err := run(runConfig{Input: src, OutputDir: filepath.Join(dir, "out"), Workers: 1,
		NoTUI: true, QuietRecap: true, Monitor: res})
	var outcome *runOutcome
	if !errors.As(err, &outcome) || outcome.code != exitcode.NothingUsable {
		t.Fatalf("orphan volume must exit nothing usable: %v", err)
	}
	if res.Reason.String() != "missing part" || res.R != 0 {
		t.Fatalf("orphan volume is a source issue, not a rejected record: reason=%q R=%d", res.Reason, res.R)
	}
}

// --- subprocess: usage errors and one real SIGINT ---

// TestMonitorUsageErrors pins exit 2 for invalid intervals and inputs.
func TestMonitorUsageErrors(t *testing.T) {
	r := newExitRun(t)
	watched := filepath.Join(r.dir, "dir")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	single := filepath.Join(r.dir, "single.zip")
	writeHistoryZip(t, single, "Passwords.txt", "URL: https://s.example\nUSER: u\nPASS: p\n")

	const rule = "-monitor takes a time interval; the watched folder is the input folder"
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"single-file input rejected", []string{single, "-monitor"}, "must be a directory to watch: "},
		{"missing input", []string{"-monitor"}, "no input path provided"},
		{"time without input", []string{"-monitor", "5"}, "no input path provided"},
		{"path after monitor", []string{"-monitor", "./missing-dir"}, rule},
		{"garbage interval", []string{"-monitor", "7x", watched}, rule},
		{"zero seconds", []string{"-monitor", "0", watched}, rule},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stderr, _, code := r.runSandboxed(t, tc.args...)
			if code != exitcode.Usage {
				t.Fatalf("exit = %d, want 2 (usage):\n%s", code, stderr)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("stderr missing %q:\n%s", tc.want, stderr)
			}
		})
	}
}

// TestMonitorRealInterruptExits130: a real SIGINT between batches stops the
// loop cleanly — final table frame on stderr, exit 130 — after a real
// poll/gate/batch cycle ingested a dropped archive (§II.14 #6).
func TestMonitorRealInterruptExits130(t *testing.T) {
	bin := buildExitCodeBin(t)
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	out := filepath.Join(dir, "out")
	for _, d := range []string{watched, out, filepath.Join(dir, "tmp")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	emptyCfg := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(emptyCfg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writeHistoryZip(t, filepath.Join(watched, "stable.zip"), "Passwords.txt", "URL: https://real.example\nUSER: u\nPASS: p\n")

	cmd := exec.Command(bin,
		"-config", emptyCfg,
		"-no-update-check",
		"-o", out+string(os.PathSeparator),
		"-monitor", "1s", watched,
	)
	home := filepath.Join(dir, "home")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_CACHE_HOME="+filepath.Join(dir, "cache"),
		"TMPDIR="+filepath.Join(dir, "tmp"),
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Gate window 3s + poll 1s: the drop is ingested around t≈4s. Sleep past
	// that so the signal lands between batches, after a real DONE row.
	time.Sleep(5 * time.Second)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("wait: %v\nstderr:\n%s", err, stderr.String())
	}
	out2 := stderr.String()
	if !strings.Contains(out2, "DONE") {
		t.Fatalf("a real DONE row must render before the stop:\n%s", out2)
	}
	// Multiline DONE cell: one physical line per counter, space before
	// the paren (U:1 (100%) / D:0 (0%) / R:0 (0%)).
	if !strings.Contains(out2, "U:1 (100%)") {
		t.Fatalf("the DONE row must carry its U/D/R data:\n%s", out2)
	}
	if code != exitcode.Interrupted {
		t.Fatalf("exit = %d, want 130:\n%s", code, out2)
	}
}

// --- fix-round pins (external review): set gating, env recursion, FAILED
// --- retry, config del, -json table disable ---

// writeSplitZip writes a real zip split into a 1-based raw byte-split set
// (the engine's `<logical>.zip.NNN` scheme); concatenating the parts in
// order reproduces the archive byte-for-byte.
func writeSplitZip(t *testing.T, dir, name, inner, body string, parts int) []string {
	t.Helper()
	src := filepath.Join(dir, name)
	writeHistoryZip(t, src, inner, body)
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	chunk := (len(raw) + parts - 1) / parts
	var out []string
	for i := 0; i*chunk < len(raw); i++ {
		lo, hi := i*chunk, (i+1)*chunk
		if hi > len(raw) {
			hi = len(raw)
		}
		p := filepath.Join(dir, fmt.Sprintf("%s.%03d", name, i+1))
		if err := os.WriteFile(p, raw[lo:hi], 0o644); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// TestMonitorUnitsGroupsSplitSet (H2): split parts collapse into ONE unit
// headed by the set's first part, sized over the set's present parts; a
// standalone archive stays its own single-file unit.
func TestMonitorUnitsGroupsSplitSet(t *testing.T) {
	dir := t.TempDir()
	setParts := writeSplitZip(t, dir, "set.zip", "Passwords.txt", "URL: https://set.example\nUSER: u\nPASS: p\n", 2)
	lone := filepath.Join(dir, "lone.zip")
	writeHistoryZip(t, lone, "Passwords.txt", "URL: https://lone.example\nUSER: u\nPASS: p\n")
	cands, err := monitorCandidates(dir, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	units := monitorUnits(cands)
	if len(units) != 2 {
		t.Fatalf("units = %d, want 2 (one set + one lone): %+v", len(units), units)
	}
	var set, loneU *monitorUnit
	for i := range units {
		switch units[i].head.path {
		case setParts[0]:
			set = &units[i]
		case lone:
			loneU = &units[i]
		}
	}
	if set == nil || loneU == nil {
		t.Fatalf("units = %+v, want heads %s and %s", units, setParts[0], lone)
	}
	if len(set.parts) != 2 || !set.complete {
		t.Fatalf("set unit must carry both present parts: %+v", *set)
	}
	if set.size() != set.parts[0].info.Size()+set.parts[1].info.Size() {
		t.Fatalf("set size = %d, want part sum", set.size())
	}
	if len(loneU.parts) != 1 || !loneU.complete || loneU.parts[0].path != lone {
		t.Fatalf("lone unit = %+v, want the single archive", *loneU)
	}
}

// TestMonitorSplitSetGatedUntilWholeSetStable (H2): a stable .001 with a
// still-growing .002 NEVER triggers a batch — the set is approvable only
// when every present part is stable.
func TestMonitorSplitSetGatedUntilWholeSetStable(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	parts := writeSplitZip(t, watched, "set.zip", "Passwords.txt", "URL: https://set.example\nUSER: u\nPASS: p\n", 2)
	stopWrite := make(chan struct{})
	defer close(stopWrite)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stopWrite:
				return
			default:
				_ = os.WriteFile(parts[1], []byte(fmt.Sprintf("growing-%d", i)), 0o644)
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(300 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if got := countOutputs(cfg.OutputDir); got != 0 {
		t.Fatalf("no batch may run while a part grows, got %d output(s): %v", got, mustGlob(t, cfg.OutputDir))
	}
	if strings.Contains(stderr, "DONE") {
		t.Fatalf("no row may complete while a part grows:\n%s", stderr)
	}
}

func TestMonitorRechecksApprovedMultipart(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	first := filepath.Join(watched, "01-clean.zip")
	writeHistoryZip(t, first, "Passwords.txt", "URL: https://clean.example\nUSER: u\nPASS: p\n")
	parts := writeSplitZip(t, watched, "02-set.zip", "Passwords.txt", "URL: https://set.example\nUSER: u\nPASS: p\n", 2)
	info, err := os.Stat(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	changed := info.ModTime().Add(time.Minute)
	oldSync := syncHistoryOutputs
	changedPart := false
	syncHistoryOutputs = func(paths []string) error {
		if !changedPart {
			changedPart = true
			// First unit is in flight; the ordered set has already been
			// approved. Change the continuation without touching its head.
			if err := os.Chtimes(parts[1], changed, changed); err != nil {
				return err
			}
		}
		return oldSync(paths)
	}
	t.Cleanup(func() { syncHistoryOutputs = oldSync })

	cfg := monitorTestConfig(t, watched)
	cfg.Debug, cfg.DeleteSources = true, true
	var dbg string
	done := make(chan bool, 1)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go func() {
			done <- waitUntil(10*time.Second, func() bool {
				logs, _ := filepath.Glob(filepath.Join(cfg.OutputDir, "sfl_monitor_debug_*.log"))
				if len(logs) == 0 {
					return false
				}
				body, _ := os.ReadFile(logs[0])
				dbg = string(body)
				return strings.Contains(dbg, "del: unit "+parts[0]+": 2 path(s) removed")
			})
			h.forced.Store(true)
		}()
		loopErr = runMonitor(cfg, 40*time.Millisecond)
	})
	if completed := <-done; !completed || loopErr != nil {
		t.Fatalf("monitor did not finish both units: err=%v\n%s\n%s", loopErr, stderr, dbg)
	}
	<-h.exitCod
	// Sweep shapes under the 2026-11-30 ingest gate: the FIRST "1 unit(s)
	// approved" sweep is the original batch (the structurally complete
	// clean sibling bypasses the stability wait; the split set — raw
	// slices, no container verdict — waits stability in that same sweep);
	// the SECOND is the set's re-gated batch after the continuation change.
	sweeps := strings.Split(dbg, "sweep: 1 unit(s) approved")
	if len(sweeps) < 3 {
		t.Fatalf("expected the original clean-sibling batch and the set's re-gated batch:\n%s", dbg)
	}
	initial, fresh := sweeps[0]+sweeps[1], sweeps[2]
	if !strings.Contains(sweeps[1], "del: removed "+first) {
		t.Fatalf("clean sibling did not run and delete in the original batch:\n%s", dbg)
	}
	if strings.Contains(initial, "run: start "+parts[0]) {
		t.Fatalf("changed multipart unit ran in the original batch:\n%s", dbg)
	}
	if !strings.Contains(fresh, "del: unit "+parts[0]+": 2 path(s) removed") ||
		strings.Count(dbg, "run: start "+parts[0]) != 1 || strings.Contains(stderr, "FAILED") {
		t.Fatalf("changed multipart unit did not re-stabilize and run once in the next batch:\n%s\n%s", dbg, stderr)
	}
	t.Log("clean sibling deleted in the original batch; changed continuation re-gated the whole set before its single run")
}

// TestMonitorSplitSetOneBatchPerSet (H2): a fully stable split set runs ONCE
// (one output, one DONE row for the whole set), not once per part.
func TestMonitorSplitSetOneBatchPerSet(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	writeSplitZip(t, watched, "set.zip", "Passwords.txt", "URL: https://set.example\nUSER: u\nPASS: p\n", 2)
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(350 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if got := countOutputs(cfg.OutputDir); got != 1 {
		t.Fatalf("the set must produce exactly ONE output, got %d: %v", got, mustGlob(t, cfg.OutputDir))
	}
	ulps := mustGlob(t, cfg.OutputDir)
	body, err := os.ReadFile(ulps[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "set.example") {
		t.Fatalf("the set must be ingested via its head:\n%s", body)
	}
	if !strings.Contains(stderr, "DONE") {
		t.Fatalf("one DONE row must render for the set:\n%s", stderr)
	}
}

// A corrupt archive records once and stays FAILED. Its history hit never
// starts another run; -del purges it on the first-sight history-skip poll
// (locked 2026-11-29, owner option 1).
func TestMonitorRecordsFailedArchiveThenSkips(t *testing.T) {
	watched := t.TempDir()
	source := filepath.Join(watched, "bad.zip")
	if err := os.WriteFile(source, []byte("not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertMonitorRecordThenSkip(t, monitorTestConfig(t, watched), source, 0)
}

// New-2 (3rd review round): a non-positive -json-every under -monitor is
// argv-shape validation — rejected at loop startup (usage error), not an
// immortal per-unit FAILED retry (each unit's run() returns the same usage
// error every poll).
func TestMonitorJSONEveryRejectedAtStartup(t *testing.T) {
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.JSONOut = "-"
	cfg.JSONEvery = 0
	err := runMonitor(cfg, 20*time.Millisecond)
	var uerr *usageError
	if !errors.As(err, &uerr) {
		t.Fatalf("runMonitor(-json -json-every 0) error = %v, want a usage error", err)
	}
}

// New-3: the per-unit failure reason is an error diagnostic — it prints on
// stderr even under -silent (§II.6: scripts need failure reasons); -silent
// only suppresses success-report prose.
func TestMonitorSilentPrintsFailureReason(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	bad := filepath.Join(watched, "bad.zip")
	writeHistoryZip(t, bad, "Passwords.txt", "URL: https://bad.example\nUSER: u\nPASS: p\n")
	raw, err := os.ReadFile(bad)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0xFF // corrupt: every run fails
	if err := os.WriteFile(bad, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.Silent = true
	cfg.QuietRecap = true
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("FAILED", 2, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if !strings.Contains(stderr, "sfl: -monitor:") || !strings.Contains(stderr, "bad.zip") {
		t.Fatalf("-silent must still print the per-unit failure reason:\n%s", stderr)
	}
}

// New-4: under -monitor -json (table off, not silent) the per-run recap
// output stays on stderr (sfu's shape) — the NDJSON stream owns stdout and
// no table renders, so the recaps are the only human surface.
func TestMonitorJSONKeepsPerRunRecaps(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	writeHistoryZip(t, filepath.Join(watched, "good.zip"), "Passwords.txt",
		"URL: https://site-a.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.JSONOut = "-"
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if !strings.Contains(stderr, "COMPLETE") {
		t.Fatalf("-monitor -json must keep the per-run recaps on stderr:\n%s", stderr)
	}
	if strings.Contains(stderr, "time      files") {
		t.Fatalf("no table may render under -monitor -json:\n%s", stderr)
	}
}

// TestMonitorEnvCopyNoRecursion (H4): a -env run's copied files landing under
// the watched tree are excluded by their EXACT paths — later polls never
// re-ingest them, so no second secrets dir appears.
func TestMonitorEnvCopyNoRecursion(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	if err := os.WriteFile(filepath.Join(watched, "creds.env"), []byte("TOKEN=abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.Env = true
	cfg.OutputDir = watched // the secrets dir lands inside the watched tree
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(400 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	secrets, err := filepath.Glob(filepath.Join(watched, "sfl_*_secrets"))
	if err != nil {
		t.Fatal(err)
	}
	if len(secrets) != 1 {
		t.Fatalf("exactly one secrets dir may exist (no recursive re-ingest), got %v", secrets)
	}
	if !strings.Contains(stderr, "DONE") {
		t.Fatalf("the env copy run must render one DONE row:\n%s", stderr)
	}
	if strings.Contains(stderr, "FAILED") {
		t.Fatalf("no failure expected:\n%s", stderr)
	}
}

// TestMonitorJSONDisablesTable (M8): under -monitor ANY enabled -json target
// disables the table — NDJSON is the output, no frame on stderr.
func TestMonitorJSONDisablesTable(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	writeHistoryZip(t, filepath.Join(watched, "src.zip"), "Passwords.txt", "URL: https://jt.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.JSONOut = "-"
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	os.Stdout = w
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(250 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	os.Stdout = oldStdout
	w.Close()
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if strings.Contains(stderr, "time      files") {
		t.Fatalf("-json must disable the monitor table:\n%s", stderr)
	}
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) == 0 {
		t.Fatal("the NDJSON stream must survive on stdout")
	}
	for _, ln := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if ln == "" {
			continue
		}
		var ev struct {
			Event string `json:"event"`
		}
		if err := json.Unmarshal([]byte(ln), &ev); err != nil {
			t.Fatalf("stdout line is not pure NDJSON: %v\n%q", err, ln)
		}
	}
}

// TestMonitorNoTuiIdleInterruptMessage (4th review fix 4): Ctrl+C while the
// loop idles under -no-tui prints the clean-stop message — keying it on
// quietRecap left the -no-tui session wordless (no run() prose exists there).
func TestMonitorNoTuiIdleInterruptMessage(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir() // empty: the loop only ever idles
	cfg := monitorTestConfig(t, watched)
	cfg.NoTUI = true
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Deterministic: nothing ever runs, so a fixed delay can only land
		// in the poll sleep.
		go h.stopBetweenBatches(150 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit = %d, want 130", code)
	}
	if !strings.Contains(stderr, "monitor interrupted") {
		t.Fatalf("-no-tui idle interrupt must print the clean-stop message:\n%s", stderr)
	}
}

// TestMonitorFailedRunArtifactsExcluded (4th review fix 2): a run that
// fails AFTER its artifacts were written must still have them excluded —
// this lock drives a clean archive (emitting member + env member) against a
// triggered record ABORT and asserts no DONE row ever appears (the env copy
// is never re-ingested). Note: the pre-fix recursion was not empirically
// reachable (failed runs clean their own artifacts), so this is an
// invariant lock on the defensive exclusion, not a RED-validated repro.
func TestMonitorFailedRunArtifactsExcluded(t *testing.T) {
	h := newMonitorLoopHarness(t)
	// A DB whose every history INSERT aborts (the suite's forced
	// post-commit failure): output and env copies land first, the record
	// fails after — every unit FAILED with real artifacts on disk.
	db := filepath.Join(t.TempDir(), "h.sqlite3")
	store, err := history.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	sdb, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sdb.Exec(`CREATE TRIGGER fail_sfl_history BEFORE INSERT ON history_entries BEGIN SELECT RAISE(ABORT, 'forced sfl failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := sdb.Close(); err != nil {
		t.Fatal(err)
	}

	watched := t.TempDir()
	good := filepath.Join(watched, "good.zip")
	// An env member plus an emitting member: the env copy lands inside the
	// watched tree (via -o) before the record fails.
	f, err := os.Create(good)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("creds.env")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("TOKEN=abc\n")); err != nil {
		t.Fatal(err)
	}
	w, err = zw.Create("victim/Passwords.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("URL: https://good.example\nUSER: u\nPASS: p\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := monitorTestConfig(t, watched)
	cfg.Env = true
	cfg.OutputDir = filepath.Join(watched, "out") // artifacts land INSIDE the tree
	cfg.HistoryPath = db
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Flip on the BUG symptom (a DONE row = the failed run's artifact
		// was re-ingested) or the 3s fuse; the fixed loop just retries
		// FAILED until the fuse.
		go h.stopAfter("DONE", 1, 3*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if strings.Count(stderr, "FAILED") < 2 {
		t.Fatalf("the triggered history record must FAIL (and retry) every poll:\n%s", stderr)
	}
	if strings.Contains(stderr, "DONE") {
		t.Fatalf("a failed run's artifacts must never be re-ingested (no DONE rows):\n%s", stderr)
	}
}

// TestMonitorSymlinkOutDirExcluded (4th review fix 3): a symlinked -o
// pointing into the watched tree cannot slip an artifact past the
// exclusion — keys are symlink-resolved (pathident), so the copied env
// file's real watched path matches the excluded entry.
func TestMonitorSymlinkOutDirExcluded(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	if err := os.WriteFile(filepath.Join(watched, "creds.env"), []byte("TOKEN=abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// -o is a symlink whose target lives INSIDE the watched tree.
	link := filepath.Join(t.TempDir(), "out-link")
	if err := os.Symlink(watched, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.Env = true
	cfg.OutputDir = link
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Fuse: flip after 800ms of polls; a 2nd DONE (the re-ingested
		// artifact) would flip it early and fail the count below.
		go h.stopAfter("DONE", 2, 800*time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if got := strings.Count(stderr, "DONE"); got != 1 {
		t.Fatalf("DONE rows = %d, want exactly 1 (the symlinked artifact must be excluded):\n%s", got, stderr)
	}
	if got := envCopyCount(t, watched); got != 1 {
		t.Fatalf("env copies = %d, want 1 (no re-ingest through the symlink)", got)
	}
}

// envCopyCount counts copied env files under a watched tree's sfl_*_secrets
// directories.
func envCopyCount(t *testing.T, watched string) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(watched, "sfl_*_secrets", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

// TestMonitorConfigDelComposesAllowThrough: a config-set `[sfl] del = true`
// composes with -monitor the same as the flag (iteration-2 replaced the old
// post-merge usage rejection with the loop's per-unit exact-source
// safeguard). The run must NOT exit 2 — it enters the loop and stops
// cleanly on a real SIGINT (exit 130), never printing the old conflict.
func TestMonitorConfigDelComposesAllowThrough(t *testing.T) {
	r := newExitRun(t)
	watched := filepath.Join(r.dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryZip(t, filepath.Join(watched, "Passwords.zip"), "Passwords.txt", "URL: https://s.example\nUSER: u\nPASS: p\n")
	cfgPath := filepath.Join(r.dir, "del.toml")
	if err := os.WriteFile(cfgPath, []byte("[sfl]\ndel = true\nmonitor = \"1s\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(r.bin,
		"-config", cfgPath,
		"-no-update-check", "-no-tui",
		watched,
	)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(),
		"HOME="+filepath.Join(r.dir, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(r.dir, "config"),
		"XDG_DATA_HOME="+filepath.Join(r.dir, "data"),
		"XDG_CACHE_HOME="+filepath.Join(r.dir, "cache"),
		"TMPDIR="+filepath.Join(r.dir, "tmp"),
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sfl: %v", err)
	}
	// Let a poll cycle run, then interrupt cleanly; the process must be
	// alive in the loop (not exited 2) by then.
	time.Sleep(1500 * time.Millisecond)
	if cmd.ProcessState != nil {
		t.Fatalf("monitor + config del must not exit early:\n%s", stderr.String())
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("signal: %v", err)
	}
	err := cmd.Wait()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("wait sfl: %v\nstderr:\n%s", err, stderr.String())
	}
	if code != 130 {
		t.Fatalf("exit = %d, want 130 (clean monitor interrupt):\n%s", code, stderr.String())
	}
	if strings.Contains(stderr.String(), "cannot be combined") {
		t.Fatalf("the old -monitor/-del usage rejection must be gone:\n%s", stderr.String())
	}
}

// --- monitor table display rework: live TUI frame + pipe snapshots ---

// monitorANSIRe strips SGR/CSI escapes so substring pins hold under any
// lipgloss color profile the test process happens to carry.
var monitorANSIRe = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)

// TestMonitorFrameLinesComposition: the live frame composes in the product's
// own shape — spinner header with the MONITOR tag, the table inside the
// gradient box, and the footer — so a terminal session reads like every
// other sfl frame instead of a bare line dump.
func TestMonitorFrameWidthBudget(t *testing.T) {
	old := termWidthFull
	t.Cleanup(func() { termWidthFull = old })
	tbl := monitortable.New()
	i := tbl.Start(1, 12)
	tbl.Finish(i, 1, 12, 1, 2, 3)
	now := time.Now()
	for _, w := range []int{80, 76, 75, 66, 38, 24, 23, 16, 14, 8, 7, 80} {
		termWidthFull = func() int { return w }
		lines := monitorFrameLines(tbl, now, now.Add(time.Second), &monitorTotals{}, "", nil, false)
		for _, line := range lines {
			if n := tuiVisibleWidth(line); n > termWidth() {
				t.Errorf("width %d: line spans %d cells: %q", w, n, line)
			}
		}
		plain := monitorANSIRe.ReplaceAllString(strings.Join(lines, "\n"), "")
		if strings.Contains(plain, "run time") || (w == 80 && !regexp.MustCompile(`DONE [0-9]{2}:[0-9]{2}`).MatchString(plain)) {
			t.Errorf("width %d: elapsed must be in DONE, not a separate column:\n%s", w, plain)
		}
	}
}

func stripMonitorANSI(s string) string { return monitorANSIRe.ReplaceAllString(s, "") }

func TestMonitorSubtitleDoesNotReadInFlightTotals(t *testing.T) {
	var totals monitorTotals
	totals.addRun("logs.zip", 17, 3, 1, envStats{}, cookieStats{}) // the first clean unit finished, the batch has not
	tbl := monitortable.New()
	tbl.Start(2, 1024)
	now := time.Now()
	got := stripMonitorANSI(strings.Join(monitorFrameLines(tbl, now, now, &totals, "", nil, false), "\n"))
	if !strings.Contains(got, "RUNNING") || strings.Contains(got, "unique 17") {
		t.Fatalf("RUNNING frame exposed uncommitted batch totals:\n%s", got)
	}
}

func TestMonitorSubtitleAlignsToTitle(t *testing.T) {
	old := termWidthFull
	t.Cleanup(func() { termWidthFull = old })
	var totals monitorTotals
	totals.publish(1_234_567, 8_765_432, 9_876_543)
	tbl := monitortable.New()
	tbl.Start(1, 12)
	now := time.Now()
	for _, w := range []int{80, 50, 24} {
		termWidthFull = func() int { return w }
		lines := monitorFrameLines(tbl, now, now, &totals, "", nil, false)
		hdr := stripMonitorANSI(lines[1])
		m := strings.Index(hdr, "MONITOR")
		if m < 0 {
			t.Fatalf("width %d: MONITOR title absent: %q", w, hdr)
		}
		anchor := tuiVisibleWidth(hdr[:m])
		want := 2
		if w < 80 {
			want = 3
		}
		for _, raw := range lines[2 : 2+want] {
			plain := stripMonitorANSI(raw)
			offset := len(plain) - len(strings.TrimLeft(plain, " "))
			if offset != anchor || tuiVisibleWidth(raw) > w {
				t.Errorf("width %d: subtitle offset/width %d/%d, want offset %d: %q", w, offset, tuiVisibleWidth(raw), anchor, plain)
			}
		}
		if !strings.Contains(stripMonitorANSI(lines[len(lines)-1]), "ctrl+c to quit") || len(lines) > termHeight()-1 {
			t.Errorf("width %d: frame clipped its quit hint or exceeds the height budget", w)
		}
	}
}

func TestMonitorFrameLinesComposition(t *testing.T) {
	tbl := monitortable.New()
	tbl.Start(2, 4096)
	var joined strings.Builder
	for _, ln := range monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", nil, false) {
		joined.WriteString(monitorANSIRe.ReplaceAllString(ln, ""))
		joined.WriteByte('\n')
	}
	got := joined.String()
	if !strings.Contains(got, "MONITOR") {
		t.Fatalf("frame must carry the MONITOR header:\n%s", got)
	}
	if !regexp.MustCompile(`MONITOR \((2[89]|30)s\)`).MatchString(got) {
		t.Fatalf("countdown must show ~30s (fresh 30s sweep): %s", got)
	}
	if !strings.Contains(got, "╭") || !strings.Contains(got, "╰") {
		t.Fatalf("frame must wrap the table in the gradient box:\n%s", got)
	}
	if !strings.Contains(got, "sfl is open-source") {
		t.Fatalf("frame must carry the footer:\n%s", got)
	}
	if !regexp.MustCompile(`(?m)^ *│[^│]+RUNNING[^│]*│$`).MatchString(got) {
		t.Fatalf("RUNNING row must have outer walls only:\n%s", got)
	}
	if !regexp.MustCompile(`time +files +size +status +data +│`).MatchString(got) {
		t.Fatalf("frame missing the six-column table header:\n%s", got)
	}
}

// TestMonitorPipeIdleNoTableOutput: a PIPE session (stderr not a terminal)
// watching an empty folder prints ZERO table output — no per-tick frames, no
// idle spam, not even a final snapshot at exit (no state ever changed).
func TestMonitorPipeIdleNoTableOutput(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir() // empty: the loop only ever idles
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// ~30 idle polls (interval 20ms) before the stop lands in the
		// poll sleep; nothing may ever print but the stop message.
		go h.stopBetweenBatches(600 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if strings.Contains(stderr, "time      files") || strings.Contains(stderr, "RUNNING") {
		t.Fatalf("an idle pipe session must emit zero table output:\n%s", stderr)
	}
}

// TestMonitorPipeSnapshotsPerTransitionNotPerTick: a PIPE session prints ONE
// plain snapshot per actual state change — RUNNING at Start, DONE at Finish —
// never one per render tick, and no duplicate final snapshot at exit.
func TestMonitorPipeSnapshotsPerTransitionNotPerTick(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "big.zip")
	// 5MB of incompressible junk keeps extraction busy across many render
	// ticks (10ms in the harness): the old per-tick dump would print dozens
	// of frames here, the transition contract prints exactly two.
	junk := make([]byte, 5<<20)
	rand.Read(junk)
	writeHistoryZip(t, src, "Passwords.txt", string(junk)+"\nURL: https://tick.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(2 * time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	if n := strings.Count(stderr, "time      files"); n != 2 {
		t.Fatalf("snapshots = %d, want exactly 2 (RUNNING→DONE, never per-tick):\n%s", n, stderr)
	}
	if !strings.Contains(stderr, "RUNNING") || !strings.Contains(stderr, "DONE") {
		t.Fatalf("the snapshot pair must show RUNNING then DONE:\n%s", stderr)
	}
	if strings.Index(stderr, "RUNNING") > strings.Index(stderr, "DONE") {
		t.Fatalf("the RUNNING snapshot must land before the DONE one:\n%s", stderr)
	}
}

// F3 (RV-fix-A): the table's line budget must always be a positive maxLines —
// maxLines <= 0 disables the table's line cap ENTIRELY, and a <=15-row
// terminal with a wrapped subtitle used to land in that pocket (the whole
// table rendered uncapped, footer far off screen). The identity-line minimum
// (header + rule + one row) is the floor; the N2 floor-7 only binds when the
// terminal affords it.
func TestMonitorTableBudgetAlwaysPositive(t *testing.T) {
	for _, c := range []struct {
		height, sub, issues, ingested int
		omit                          bool
	}{
		{15, 3, 0, 0, false},                        // old: avail 0 → uncapped table
		{14, 2, 0, 0, false},                        // old: avail 0 → uncapped table
		{15, 2, 4, 0, true},                         // issues block unaffordable → omit, restored budget
		{24, 1, 0, 0, false},                        // design height: honest budget 11, no floor
		{18, 1, 0, 0, false},                        // honest budget 5: N2 clip arm, no floor past rows-1
		{20, 1, 0, 0, false},                        // exact fit: 7
		{24, 1, 0, monitorIngestedBoxHeight, false}, // second box reserved: honest budget 3
	} {
		avail, omit := monitorTableBudget(c.height, c.sub, c.issues, c.ingested)
		if omit != c.omit {
			t.Errorf("height %d sub %d issues %d: omit = %t, want %t", c.height, c.sub, c.issues, omit, c.omit)
		}
		if avail < 3 {
			t.Errorf("height %d sub %d issues %d: budget %d must be >= the identity-line minimum 3 (<=0 disables the line cap)", c.height, c.sub, c.issues, avail)
		}
	}
	if avail, _ := monitorTableBudget(24, 1, 0, 0); avail != 11 {
		t.Errorf("design-height budget = %d, want 11", avail)
	}
	if avail, _ := monitorTableBudget(20, 1, 0, 0); avail != 7 {
		t.Errorf("20-row budget = %d, want 7 (N2 exact fit)", avail)
	}
}
