package history

// Owner ruling 1+2 pins (2026-12-01): the failed-seen class, the
// read-mapping of legacy failed rows, and the harmonize upsert guard. The
// class constants and the CASE are additive API — compile-red at base is
// the RED state for the class pins; the cross-binary flip pin below is
// behavior-red at base (the old upsert flips a rejected-seen row to
// completed).

import (
	"context"
	"testing"
)

func openLaneStore(t *testing.T) *sqliteStore {
	t.Helper()
	store, err := Open(t.TempDir() + "/history.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store.(*sqliteStore)
}

// Cross-binary harmonize pin: a sfu rejected-seen row must survive an sfl
// failure upsert — the outcome class stays rejected-seen. At base the blind
// upsert flipped the row to completed (outcome=0).
func TestRecordEntriesFailureKeepsRejectedSeenRow(t *testing.T) {
	store := openLaneStore(t)
	ctx := context.Background()
	id := Identity{Hash: 7, Size: 70}
	if err := store.RecordRejectedSeen(ctx, []Identity{id}); err != nil {
		t.Fatal(err)
	}
	// sfl's failure record for the same identity:
	if err := store.RecordEntries(ctx, map[Identity]Entry{id: {Outcome: OutcomeFailedSeen}}); err != nil {
		t.Fatal(err)
	}
	outcomes, err := store.LookupOutcomes(ctx, []Identity{id})
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[id] != OutcomeRejectedSeen {
		t.Fatalf("an sfl failure must not flip a sfu rejected-seen row: got %v", outcomes[id])
	}
	// Skip-class readers (Lookup) never report a rejected-seen row; read
	// the stored class through the raw row.
	var outcome Outcome
	if err := store.db.QueryRow(`SELECT outcome FROM history_entries WHERE digest=? AND size_bytes=?`,
		encodeDigest(id.Hash), id.Size).Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	if outcome != OutcomeRejectedSeen {
		t.Fatalf("the stored row must still carry rejected-seen: got %v", outcome)
	}
}

// A success upgrades: rejected-seen → completed (deletable).
func TestRecordEntriesSuccessCompletesRejectedSeenRow(t *testing.T) {
	store := openLaneStore(t)
	ctx := context.Background()
	id := Identity{Hash: 8, Size: 80}
	if err := store.RecordRejectedSeen(ctx, []Identity{id}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordEntries(ctx, map[Identity]Entry{id: {ProcessedOK: true}}); err != nil {
		t.Fatal(err)
	}
	outcomes, err := store.LookupOutcomes(ctx, []Identity{id})
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[id] != OutcomeCompleted {
		t.Fatalf("a success must complete a rejected-seen row: got %v", outcomes[id])
	}
	ok, err := store.LookupProcessed(ctx, []Identity{id})
	if err != nil {
		t.Fatal(err)
	}
	if !ok[id] {
		t.Fatalf("the completed row must be deletable")
	}
}

// Ruling 1 skip predicate: a failed-seen row SKIPS re-runs (a lookup hit)
// and a rejected-seen row never does. RED at base for the failed-seen
// record (the old predicate ignored outcome=2 rows).
func TestLookupSkipPredicateFailedSeenAndNotRejectedSeen(t *testing.T) {
	store := openLaneStore(t)
	ctx := context.Background()
	failed := Identity{Hash: 9, Size: 90}
	rejected := Identity{Hash: 10, Size: 100}
	if err := store.RecordEntries(ctx, map[Identity]Entry{
		failed: {Outcome: OutcomeFailedSeen},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRejectedSeen(ctx, []Identity{rejected}); err != nil {
		t.Fatal(err)
	}
	hits, err := store.Lookup(ctx, []Identity{failed, rejected})
	if err != nil {
		t.Fatal(err)
	}
	if _, hit := hits[failed]; !hit {
		t.Fatalf("a failed-seen row must skip re-runs (lookup hit)")
	}
	if _, hit := hits[rejected]; hit {
		t.Fatalf("a rejected-seen row must never satisfy the completed-hit path")
	}
}

// Migration read-mapping: a legacy failed row (outcome=0, processed_ok=0)
// reads as failed-seen, never completed — no binary reads another's failure
// as a completion (ruling 2), and it keeps skipping its identity (ruling 1
// anti-loop).
func TestLookupOutcomesLegacyFailedRowMapsToFailedSeen(t *testing.T) {
	path := t.TempDir() + "/history.sqlite3"
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	laneStore := store.(*sqliteStore)
	ctx := context.Background()
	id := Identity{Hash: 11, Size: 110}
	// The pre-ruling writer's failure shape: Entry{} (completed class, ok=0).
	if err := store.RecordEntries(ctx, map[Identity]Entry{id: {}}); err != nil {
		t.Fatal(err)
	}
	outcomes, err := laneStore.LookupOutcomes(ctx, []Identity{id})
	if err != nil {
		t.Fatal(err)
	}
	if outcomes[id] != OutcomeFailedSeen {
		t.Fatalf("a legacy failed row must read failed-seen: got %v", outcomes[id])
	}
	// And it keeps skipping (anti-loop guard stays).
	hits, err := store.Lookup(ctx, []Identity{id})
	if err != nil {
		t.Fatal(err)
	}
	if _, hit := hits[id]; !hit {
		t.Fatalf("a legacy failed row must keep skipping its identity")
	}
}
