package main

// Delete-gating pins for the incoming-features verdict round rec 1 (2026-11-30
// owner decision): a history hit authorizes -del deletion ONLY when its
// matched entry was recorded from a SUCCESSFUL run. A FAILED run's record
// (no processed-OK bit) is seen-only — one-shot -del never deletes it.

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
)

// TestVerdict1_failed_source_one_shot_not_deleted: run 1 processes a garbage
// zip (FAILED) and records its identity; run 2 with -del sees the hit and
// must NOT delete the unprocessed file. The mirror of the RED monitor pin,
// on the one-shot path.
func TestVerdict1_failed_source_one_shot_not_deleted(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "bad.zip")
	if err := os.WriteFile(src, []byte("definitely not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "history.sqlite3")
	out := filepath.Join(dir, "out")

	// Run 1: FAILED run records the identity (processed-OK=false).
	cfg := historyRunConfig(src, out, db)
	var outcome *runOutcome
	if err := run(cfg); !errors.As(err, &outcome) || outcome.code != exitcode.NothingUsable {
		t.Fatalf("run 1: %v, want a nothing-usable outcome", err)
	}
	_ = outcome
	id := monitorHistoryCandidate(t, src)
	assertHistoryHit(t, db, id, true)

	// Run 2: -del one-shot over the hit. Nothing deletes, nothing runs:
	// the all-hit one-liner path, a clean exit.
	cfg.DeleteSources = true
	if err := run(cfg); err != nil {
		t.Fatalf("run 2: %v, want the clean history-only outcome", err)
	}
	if _, statErr := os.Stat(src); statErr != nil {
		t.Fatalf("a FAILED run's history hit must not authorize one-shot -del deletion: %v", statErr)
	}

	// The same hit recorded by a SUCCESSFUL run IS deleted: prove the gate
	// is the bit, not the hit. Rewrite the source with valid content, run
	// clean (records processed-OK=true), then -del again.
	good := filepath.Join(dir, "good.zip")
	writeHistoryZip(t, good, "Passwords.txt", "URL: https://gate.example\nUSER: u\nPASS: p\n")
	cfg2 := historyRunConfig(good, filepath.Join(dir, "out2"), db)
	if err := run(cfg2); err != nil {
		t.Fatalf("clean record run: %v", err)
	}
	cfg2.DeleteSources = true
	if err := run(cfg2); err != nil {
		t.Fatalf("clean -del run: %v, want the history-only outcome", err)
	}
	if _, statErr := os.Stat(good); !os.IsNotExist(statErr) {
		t.Fatalf("a processed-OK hit must still be deleted under one-shot -del (err=%v)", statErr)
	}
}
