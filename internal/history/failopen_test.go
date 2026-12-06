package history

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
)

// qa-bench item 119 row 1: the Disabled sentinel is the fail-open shape —
// no knowledge, no writes, no side effects. The sentinel deliberately does
// NOT implement OutcomeStore, so outcome-lane capability assertions skip.
func TestDisabledSentinelNoKnowledge(t *testing.T) {
	d := &Disabled{Err: errors.New("open database: file is not a database")}
	store := Store(d)

	hits, err := store.Lookup(context.Background(), []Identity{{Hash: 1, Size: 2}})
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("Lookup returned %d hits, want 0", len(hits))
	}
	if err := store.Record(context.Background(), []Identity{{Hash: 1, Size: 2}}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestDisabledSentinelEntryStoreNoKnowledge(t *testing.T) {
	// The EntryStore capability must HOLD (sfl's monitorHistory wrapper
	// requires the wider interface) with no-knowledge semantics.
	es, ok := Store(&Disabled{}).(EntryStore)
	if !ok {
		t.Fatal("Disabled does not satisfy EntryStore")
	}
	entries, err := es.LookupEntries(context.Background(), []Identity{{Hash: 1}})
	if err != nil || len(entries) != 0 {
		t.Fatalf("LookupEntries: %v, %d entries", err, len(entries))
	}
	processed, err := es.LookupProcessed(context.Background(), []Identity{{Hash: 1}})
	if err != nil || len(processed) != 0 {
		t.Fatalf("LookupProcessed: %v, %d entries", err, len(processed))
	}
	if err := es.RecordEntries(context.Background(), map[Identity]Entry{{Hash: 1}: {ProcessedOK: true}}); err != nil {
		t.Fatalf("RecordEntries: %v", err)
	}
}

func TestDisabledNotOutcomeStore(t *testing.T) {
	if _, ok := Store(&Disabled{}).(OutcomeStore); ok {
		t.Fatal("Disabled must not satisfy OutcomeStore: outcome-lane capability assertions must skip")
	}
}

func TestIsDisabled(t *testing.T) {
	sentinel := &Disabled{Err: errors.New("x")}
	got, ok := IsDisabled(sentinel)
	if !ok || got != sentinel {
		t.Fatal("IsDisabled failed on the sentinel")
	}
	if _, ok := IsDisabled(nil); ok {
		t.Fatal("IsDisabled(nil) must be false")
	}
	var _ *[sha256.Size]byte // keep the crypto/sha256 import tied to EntryStore's type shape
}
