package main

// Owner ruling 1+2 pins at the cmd layer (2026-12-01): sfl's commit records
// the harmonize classes (failed → failed-seen, all-gate-rejected →
// rejected-seen, success → completed), and the monitor's pre-check skips a
// rejected-seen unit with retention (never re-runs it every poll).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

func laneFixture(t *testing.T, dir, name string) (history.Candidate, string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("URL: https://lane.example\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cand, err := history.FingerprintFile(context.Background(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cand, path
}

func TestAuditCommitOutcomeLanes(t *testing.T) {
	dir := t.TempDir()
	store, err := history.Open(filepath.Join(dir, "history.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	outcomes := func(t *testing.T, store history.Store, ids ...history.Identity) map[history.Identity]history.Outcome {
		t.Helper()
		got, err := store.(history.OutcomeStore).LookupOutcomes(ctx, ids)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	// A FAILED record: failed-seen, never completed.
	cand, _ := laneFixture(t, dir, "failed.txt")
	failed := sflog.SourceResult{Path: cand.Paths[0], HistoryComplete: true, HistoryCandidate: cand}
	if err := commitHistory(ctx, store, []sflog.SourceResult{failed}, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	if got := outcomes(t, store, cand.ID)[cand.ID]; got != history.OutcomeFailedSeen {
		t.Fatalf("a failed record must be failed-seen: got %v", got)
	}

	// The M01-equivalent lane: all-gate-rejected records rejected-seen and
	// is never deletable, even though the parse itself "succeeded".
	gcand, _ := laneFixture(t, dir, "rejected.txt")
	gateRejected := sflog.SourceResult{Path: gcand.Paths[0], OK: true, HistoryComplete: true, AllGateRejected: true, HistoryCandidate: gcand}
	if err := commitHistory(ctx, store, []sflog.SourceResult{gateRejected}, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	if got := outcomes(t, store, gcand.ID)[gcand.ID]; got != history.OutcomeRejectedSeen {
		t.Fatalf("an all-gate-rejected record must be rejected-seen: got %v", got)
	}
	ok, err := store.LookupProcessed(ctx, []history.Identity{gcand.ID})
	if err != nil {
		t.Fatal(err)
	}
	if ok[gcand.ID] {
		t.Fatalf("a rejected-seen row must never be deletable")
	}

	// A success completes (and upgrades the class).
	scand, _ := laneFixture(t, dir, "clean.txt")
	clean := sflog.SourceResult{Path: scand.Paths[0], OK: true, HistoryComplete: true, HistoryCandidate: scand}
	if err := commitHistory(ctx, store, []sflog.SourceResult{clean}, nil, false, nil); err != nil {
		t.Fatal(err)
	}
	if got := outcomes(t, store, scand.ID)[scand.ID]; got != history.OutcomeCompleted {
		t.Fatalf("a success must record completed: got %v", got)
	}
}

// Monitor retention pin (RED at base): a rejected-seen identity (sfu's M01
// lane, pre-recorded here) must skip with retention — the monitor never
// re-runs it; a changed file re-fingerprints to a new identity and runs.
func TestAuditRejectedSeenRetentionSkips(t *testing.T) {
	newMonitorLoopHarness(t)
	watched := t.TempDir()
	source := filepath.Join(watched, "rejected.zip")
	writeHistoryZip(t, source, "Passwords.txt", "URL: https://rej.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	id := monitorHistoryCandidate(t, source)
	store, err := history.Open(cfg.HistoryPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.(history.OutcomeStore).RecordRejectedSeen(context.Background(), []history.Identity{id}); err != nil {
		t.Fatal(err)
	}
	store.Close()
	_, log := monitorHistorySession(t, cfg, func(log string) bool {
		return strings.Count(log, "sweep: ") >= 4
	})
	if got := strings.Count(log, "run: start "+source); got != 0 {
		t.Errorf("a rejected-seen unit must skip with retention, never re-run: runs=%d:\n%s", got, log)
	}
	if !strings.Contains(log, "(rejected before") {
		t.Errorf("want the rejected-seen retention skip:\n%s", log)
	}
}
