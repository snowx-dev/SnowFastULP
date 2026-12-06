package main

// RED pins for the 2026-12-01 owner ruling (sfl monitor UX): a still-
// downloading (partial) file must be INVISIBLE — no FAILED tint, no failure
// diagnostic, no failure issue in either issues surface — and the truncated
// container's EOF shape must classify as the read-error reason, never
// "parse error".

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	zipenc "github.com/yeka/zip"

	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// TestMonitorIssueReasonEOFShapePins: the truncated-download shapes map to
// the read-error reason. The exact wrapped shape of the 16:35 defect is the
// zip container's unreadable directory (zipenc.ErrFormat) — errors.Is against
// io.ErrUnexpectedEOF is FALSE there, which is why the row said "parse
// error".
func TestMonitorIssueReasonEOFShapePins(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want monitorFailure
	}{
		{zipenc.ErrFormat, monitorReadError},
		{fmt.Errorf("open %s: %w", "x.zip", zipenc.ErrFormat), monitorReadError},
		{io.ErrUnexpectedEOF, monitorReadError},
		{sflog.ErrNotAnArchive, monitorBadArchive},
	} {
		if got := monitorIssueReason(sflog.IssueParseError, tc.err); got != tc.want {
			t.Fatalf("monitorIssueReason(parse-error, %v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// readSessionLog returns the loop session's debug log content ("" before the
// file exists).
func readSessionLog(cfg runConfig) string {
	paths, _ := filepath.Glob(filepath.Join(logDir(cfg), "sfl_monitor_debug_*.log"))
	if len(paths) == 0 {
		return ""
	}
	data, _ := os.ReadFile(paths[0])
	return string(data)
}

// TestMonitorStillDownloadingUnitInvisible: a unit whose file is still being
// written (partial download, size changing) fails its run and must leave NO
// failure surface — the row is dropped entirely, no "sfl: -monitor:" failure
// diagnostic, and neither issues surface carries the failure. RED at base:
// the row renders FAILED with the typed reason and the diagnostic prints.
func TestMonitorStillDownloadingUnitInvisible(t *testing.T) {
	orig, err := os.ReadFile(filepath.Join("..", "..", "internal", "sflog", "testdata", "nested-only-passwords.rar"))
	if err != nil {
		t.Skipf("rar fixture unavailable: %v", err)
	}
	watched := t.TempDir()
	src := filepath.Join(watched, "partial.rar")
	// A cut RAR5 passes the structural gate with no verdict at a 99% cut
	// (the tail scan proves Incomplete only for deeper cuts) and fails its
	// run; the appender makes it an ACTIVE download.
	if err := os.WriteFile(src, orig[:len(orig)*99/100], 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.Debug = true // the session debug log carries the skip/fail events
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	if err := os.WriteFile(cfg.Password, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old, oldLoop := sflog.DownloadProbeWindow, monitorDownloadProbeWindow
	sflog.DownloadProbeWindow = 250 * time.Millisecond
	monitorDownloadProbeWindow = 250 * time.Millisecond
	t.Cleanup(func() { sflog.DownloadProbeWindow, monitorDownloadProbeWindow = old, oldLoop })

	// The live tee's file lands where the seam points; assert its silence.
	teeDir := t.TempDir()
	oldSeam := newLiveIssuesFile
	newLiveIssuesFile = func(pattern string) (*os.File, error) {
		return os.CreateTemp(teeDir, pattern)
	}
	t.Cleanup(func() { newLiveIssuesFile = oldSeam })

	// Choreography: the "download" writes every 150ms — slower than the
	// probe window but faster than one, so BOTH probes (engine defer and
	// loop skip) are guaranteed to see a size change, while the stability
	// gate (20ms) still approves the run inside a quiet stretch. The
	// appender runs for the whole session.
	growStop := make(chan struct{})
	var growWG, obsWG sync.WaitGroup
	growWG.Add(1)
	obsWG.Add(1)
	go func() {
		defer growWG.Done()
		f, err := os.OpenFile(src, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		tk := time.NewTicker(150 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-growStop:
				return
			case <-tk.C:
				if _, err := f.Write([]byte{0x00}); err != nil {
					return
				}
			}
		}
	}()

	h := newMonitorLoopHarness(t)
	var stderr string
	var loopErr error
	stderr = captureMonitorStderr(t, func() {
		go func() {
			defer obsWG.Done()
			ok := waitUntil(6*time.Second, func() bool {
				return strings.Contains(readSessionLog(cfg), "skip: "+src+" (still downloading")
			})
			h.forced.Store(true)
			if !ok {
				t.Errorf("monitor did not reach the still-downloading skip; session log:\n%s", readSessionLog(cfg))
			}
		}()
		loopErr = runMonitor(cfg, 40*time.Millisecond)
	})
	close(growStop)
	growWG.Wait()
	obsWG.Wait()
	if loopErr != nil {
		t.Fatalf("monitor: %v", loopErr)
	}
	<-h.exitCod

	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if strings.Contains(plain, "FAILED") {
		t.Fatalf("a still-downloading unit must never tint the row FAILED:\n%s", stderr)
	}
	if strings.Contains(stderr, "sfl: -monitor: "+src) {
		t.Fatalf("a still-downloading unit must print no failure diagnostic:\n%s", stderr)
	}
	log := readSessionLog(cfg)
	if !strings.Contains(log, "skip: "+src+" (still downloading") {
		t.Fatalf("the invisible skip must leave its debug event:\n%s", log)
	}
	// Neither issues surface may carry the failure.
	if issueText := globLogDir(t, cfg, "sfl-issues-*.log"); strings.Contains(issueText, "password-not-found") || strings.Contains(issueText, "parse-error") {
		t.Fatalf("a still-downloading unit must record no issue in the durable log:\n%s", issueText)
	}
	tees, err := filepath.Glob(filepath.Join(teeDir, "sfl_monitor_issues_*.log"))
	if err != nil || len(tees) != 1 {
		t.Fatalf("live tee file missing: %v %v", tees, err)
	}
	teeData, err := os.ReadFile(tees[0])
	if err != nil {
		t.Fatal(err)
	}
	if tee := string(teeData); strings.Contains(tee, "password-not-found") || strings.Contains(tee, "parse-error") {
		t.Fatalf("a still-downloading unit must record no issue in the live tee:\n%s", tee)
	}
}

// TestMonitorDeferredUnitKeepsHistoryCommitHealthy: the Scrutizer-audit
// fold (2026-12-01). A unit whose file grows mid-batch (download resumes
// right after the stability pause) defers silently — and its stale
// prepare-time candidate must NOT abort the history commit: at 705b67f the
// deferred candidate rode commitHistory, ValidateAllContext re-fingerprinted
// the grown file, sourceChangedError aborted the commit, and the run printed
// "sfl: history commit failed: ... source changed while processing" (the red
// 'history error' shape, healthy siblings unrecorded). The healthy
// sibling's record must still land.
func TestMonitorDeferredUnitKeepsHistoryCommitHealthy(t *testing.T) {
	orig, err := os.ReadFile(filepath.Join("..", "..", "internal", "sflog", "testdata", "nested-only-passwords.rar"))
	if err != nil {
		t.Skipf("rar fixture unavailable: %v", err)
	}
	watched := t.TempDir()
	good := filepath.Join(watched, "good.zip")
	writeHistoryZip(t, good, "Passwords.txt", "URL: https://good.example\nUSER: u\nPASS: p\n")
	partial := filepath.Join(watched, "partial.rar")
	if err := os.WriteFile(partial, orig[:len(orig)*99/100], 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.Debug = true
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	if err := os.WriteFile(cfg.Password, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old, oldLoop := sflog.DownloadProbeWindow, monitorDownloadProbeWindow
	sflog.DownloadProbeWindow = 250 * time.Millisecond
	monitorDownloadProbeWindow = 250 * time.Millisecond
	t.Cleanup(func() { sflog.DownloadProbeWindow, monitorDownloadProbeWindow = old, oldLoop })

	// The "download" writes every 150ms for the whole session: the partial
	// changes between its prepare-time fingerprint and the commit's
	// validation (the base abort) while the stability gate still approves
	// the run inside a quiet stretch.
	growStop := make(chan struct{})
	var growWG, obsWG sync.WaitGroup
	growWG.Add(1)
	obsWG.Add(1)
	go func() {
		defer growWG.Done()
		f, err := os.OpenFile(partial, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		tk := time.NewTicker(150 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-growStop:
				return
			case <-tk.C:
				if _, err := f.Write([]byte{0x00}); err != nil {
					return
				}
			}
		}
	}()

	h := newMonitorLoopHarness(t)
	var stderr string
	var loopErr error
	stderr = captureMonitorStderr(t, func() {
		go func() {
			defer obsWG.Done()
			ok := waitUntil(6*time.Second, func() bool {
				return strings.Contains(readSessionLog(cfg), "skip: "+partial+" (still downloading")
			})
			h.forced.Store(true)
			if !ok {
				t.Errorf("monitor did not reach the still-downloading skip")
			}
		}()
		loopErr = runMonitor(cfg, 40*time.Millisecond)
	})
	close(growStop)
	growWG.Wait()
	obsWG.Wait()
	if loopErr != nil {
		t.Fatalf("monitor: %v", loopErr)
	}
	<-h.exitCod
	log := readSessionLog(cfg)

	if strings.Contains(stderr, "history commit failed") || strings.Contains(stderr, "source changed while processing") {
		t.Fatalf("a deferred unit's stale candidate must not abort the history commit:\n%s", stderr)
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if strings.Contains(plain, "FAILED") {
		t.Fatalf("a batch with a still-downloading unit must never render FAILED:\n%s", stderr)
	}
	if !strings.Contains(log, "skip: "+partial+" (still downloading") {
		t.Fatalf("the invisible skip must leave its debug event:\n%s", log)
	}
	// The healthy sibling's history record landed (the commit succeeded for
	// the batch's real work).
	if !monitorHistoryHasEntry(t, cfg.HistoryPath, monitorHistoryCandidate(t, good)) {
		t.Fatalf("the healthy sibling must stay recorded in history")
	}
}

// monitorHistoryHasEntry reports whether the history database holds an entry
// for id.
func monitorHistoryHasEntry(t *testing.T, db string, id history.Identity) bool {
	t.Helper()
	store, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var n int
	if err := store.QueryRow(`SELECT COUNT(*) FROM history_entries WHERE digest=unhex(?) AND size_bytes=?`,
		fmt.Sprintf("%016x", id.Hash), id.Size).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}
