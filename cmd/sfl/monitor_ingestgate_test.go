package main

// Archive-aware ingest gate pins (2026-11-30 owner round): a structurally
// truncated container (zip/7z/rar5/zstd — internal/ingestgate) is the same
// not-ready path as a growing file — the set is never approved, so no run,
// no FAILED row, no history record, no -del — and a structurally COMPLETE
// container ingests without the stability wait. The verdict helpers carry
// their own package suite; these pins drive the real loop in-process.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

// writeTruncatingZip builds a complete zip through the suite's own helper
// and returns its bytes so tests can place a truncated copy in the watch.
func writeTruncatingZip(t *testing.T, name, body string) []byte {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), name)
	writeHistoryZip(t, tmp, "Passwords.txt", body)
	b, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A paused mid-download zip (perfectly still, past the stability window) is
// never ingested: no run, no FAILED row, no history record. When the tail
// finally arrives (the same path completed), the gate flips and the archive
// ingests on a later poll.
func TestMonitorTruncatedContainerSkippedSilently(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watch := t.TempDir()
	body := writeTruncatingZip(t, "trunc.zip", "URL: https://trunc.example\nUSER: u\nPASS: p\n")
	path := filepath.Join(watch, "trunc.zip")
	if err := os.WriteFile(path, body[:len(body)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watch)
	cfg.Debug = true

	stderr := captureMonitorStderr(t, func() {
		go func() {
			// Give the truncated file a dozen polls of stability time at
			// harness cadence (it would run ~60ms in at base), then
			// finish the download; the DONE row stops the session.
			deadline := time.Now().Add(600 * time.Millisecond)
			for time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if err := os.WriteFile(path, body, 0o644); err != nil {
				t.Error(err)
			}
		}()
		go h.stopAfter("DONE", 1, 20*time.Second)
		if err := runMonitor(cfg, 20*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	})
	// GREEN side: the archive DID ingest once complete.
	if !strings.Contains(stderr, "DONE") {
		t.Fatalf("completed container never ingested:\n%s", stderr)
	}
	// The truncated phase was silent: no FAILED row, no failure
	// diagnostic, no bad-archive reason anywhere in the session output.
	for _, bad := range []string{"FAILED", "bad archive", "parse error"} {
		if strings.Contains(stderr, bad) {
			t.Fatalf("truncated container must be skipped silently, found %q:\n%s", bad, stderr)
		}
	}
	// And the history record covers the COMPLETE ingest (exactly one — the
	// truncated phase never ran).
	store, err := history.Open(cfg.HistoryPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cand, err := history.FingerprintFile(context.Background(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	hits, err := store.Lookup(context.Background(), []history.Identity{cand.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("history hits = %d, want 1 (truncated phase must not record)", len(hits))
	}
}

// Under -del, a truncated container is never deleted while incomplete —
// the purge and the seen mark both wait for the structural verdict.
func TestMonitorDelNeverTouchesTruncatedContainer(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watch := t.TempDir()
	body := writeTruncatingZip(t, "del.zip", "URL: https://delt.example\nUSER: u\nPASS: p\n")
	path := filepath.Join(watch, "del.zip")
	if err := os.WriteFile(path, body[:len(body)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watch)
	cfg.Debug = true
	cfg.DeleteSources = true

	stderr := captureMonitorStderr(t, func() {
		go func() {
			deadline := time.Now().Add(600 * time.Millisecond)
			for time.Now().Before(deadline) {
				// The truncated file must still be sitting there through
				// every poll of the stability window.
				if _, err := os.Stat(path); err != nil {
					t.Errorf("truncated container vanished mid-download: %v", err)
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err := os.WriteFile(path, body, 0o644); err != nil {
				t.Error(err)
			}
		}()
		go h.stopAfter("DONE", 1, 20*time.Second)
		if err := runMonitor(cfg, 20*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(stderr, "DONE") {
		t.Fatalf("completed container never ingested:\n%s", stderr)
	}
	// The completed run deletes its source (-del on a clean recorded unit).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("completed container was not deleted under -del:\n%s", stderr)
}
