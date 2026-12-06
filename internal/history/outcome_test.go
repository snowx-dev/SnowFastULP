package history_test

// Rejected-seen contract tests (front5 fix round): a rejected-seen outcome
// survives restarts, migrates from pre-v3 databases, and never satisfies the
// completed-hit path.

import (
	"context"
	"database/sql"
	"encoding/binary"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

func mustOpenOutcomeStore(t *testing.T, path string) history.OutcomeStore {
	t.Helper()
	store, err := history.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	outcomes, ok := store.(history.OutcomeStore)
	if !ok {
		t.Fatal("EntryStore does not implement the OutcomeStore contract")
	}
	return outcomes
}

func digestBlob(id history.Identity) []byte {
	blob := make([]byte, 8)
	binary.BigEndian.PutUint64(blob, id.Hash)
	return blob
}

// Record → query round-trip, survival across close/reopen, and classification:
// a rejected-seen identity is not a completed hit (Lookup misses it, Select
// keeps it pending).
func TestRejectedSeenRoundTripAndClassification(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.sqlite3")
	rejected := history.Identity{Hash: 0xfeedface, Size: 7}
	completed := history.Identity{Hash: 0x5eed, Size: 9}
	unrecorded := history.Identity{Hash: 0xabcdef, Size: 1}

	store := mustOpenOutcomeStore(t, path)
	// Ruling-2 contract (2026-12-01): a completed record carries the
	// processed-OK bit — an identity-only record (ok=0) reads as
	// failed-seen on read, never completed.
	if err := store.RecordEntries(context.Background(), map[history.Identity]history.Entry{
		completed: {ProcessedOK: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRejectedSeen(context.Background(), []history.Identity{rejected}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen: the rejected-seen outcome must survive the restart.
	store = mustOpenOutcomeStore(t, path)
	defer store.Close()
	got, err := store.LookupOutcomes(context.Background(), []history.Identity{rejected, completed, unrecorded})
	if err != nil {
		t.Fatal(err)
	}
	if got[rejected] != history.OutcomeRejectedSeen {
		t.Fatalf("rejected identity classified %v, want rejected-seen", got[rejected])
	}
	if got[completed] != history.OutcomeCompleted {
		t.Fatalf("completed identity classified %v, want completed", got[completed])
	}
	if _, present := got[unrecorded]; present {
		t.Fatal("unrecorded identity was classified")
	}

	// Completed-hit path must ignore rejected-seen rows.
	hits, err := store.Lookup(context.Background(), []history.Identity{rejected, completed})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hits[rejected]; ok {
		t.Fatal("rejected-seen row satisfied the completed-hit lookup")
	}
	if _, ok := hits[completed]; !ok {
		t.Fatal("completed row missing from completed-hit lookup")
	}
}

// Migration: a pre-v3 (v2) database opens, keeps its rows completed, and gains
// rejected-seen support without losing data.
func TestRejectedSeenMigratesV2Database(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.sqlite3")
	oldRow := history.Identity{Hash: 0x0000d, Size: 3}
	// Build a v2 database by hand: pw_hash column, application ID and
	// user_version 2, one completed row.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE history_entries (
    digest        BLOB    NOT NULL CHECK(length(digest) = 8),
    size_bytes    INTEGER NOT NULL CHECK(size_bytes >= 0),
    completed_at  INTEGER NOT NULL,
    pw_hash BLOB CHECK(pw_hash IS NULL OR length(pw_hash) = 32),
    PRIMARY KEY (digest, size_bytes)
) WITHOUT ROWID;`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("INSERT INTO history_entries VALUES(?,?,10,NULL)", digestBlob(oldRow), oldRow.Size); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA application_id = 1397114953"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	newRejected := history.Identity{Hash: 0x3ee, Size: 5}
	store := mustOpenOutcomeStore(t, path)
	defer store.Close()
	if err := store.RecordRejectedSeen(context.Background(), []history.Identity{newRejected}); err != nil {
		t.Fatal(err)
	}
	got, err := store.LookupOutcomes(context.Background(), []history.Identity{oldRow, newRejected})
	if err != nil {
		t.Fatal(err)
	}
	// Ruling-1 read mapping (2026-12-01): a migrated v2 row has no
	// processed-OK provenance, so it reads failed-seen, never completed —
	// no binary reads another's failure as a completion. It still skips
	// its identity (the skip predicate covers legacy rows).
	if got[oldRow] != history.OutcomeFailedSeen {
		t.Fatalf("migrated v2 row classified %v, want failed-seen (legacy read mapping)", got[oldRow])
	}
	if got[newRejected] != history.OutcomeRejectedSeen {
		t.Fatalf("rejected row on migrated database classified %v, want rejected-seen", got[newRejected])
	}
}

// Outcome precedence: a completed record never downgrades to rejected-seen,
// and a later completed record upgrades a rejected-seen row.
func TestRejectedSeenOutcomePrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.sqlite3")
	id := history.Identity{Hash: 0xd0a1, Size: 11}
	store := mustOpenOutcomeStore(t, path)
	defer store.Close()

	// Completed first, then a rejected-seen write: no downgrade. A
	// completed record carries the processed-OK bit (ruling-2 contract).
	if err := store.RecordEntries(context.Background(), map[history.Identity]history.Entry{
		id: {ProcessedOK: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordRejectedSeen(context.Background(), []history.Identity{id}); err != nil {
		t.Fatal(err)
	}
	got, err := store.LookupOutcomes(context.Background(), []history.Identity{id})
	if err != nil {
		t.Fatal(err)
	}
	if got[id] != history.OutcomeCompleted {
		t.Fatalf("rejected-seen write downgraded a completed row to %v", got[id])
	}

	// Fresh identity: rejected first, then a completed record: upgrade.
	upgraded := history.Identity{Hash: 0x125e5, Size: 12}
	if err := store.RecordRejectedSeen(context.Background(), []history.Identity{upgraded}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordEntries(context.Background(), map[history.Identity]history.Entry{
		upgraded: {ProcessedOK: true},
	}); err != nil {
		t.Fatal(err)
	}
	got, err = store.LookupOutcomes(context.Background(), []history.Identity{upgraded})
	if err != nil {
		t.Fatal(err)
	}
	if got[upgraded] != history.OutcomeCompleted {
		t.Fatalf("completed record did not upgrade rejected-seen row; got %v", got[upgraded])
	}
	hits, err := store.Lookup(context.Background(), []history.Identity{upgraded})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hits[upgraded]; !ok {
		t.Fatal("upgraded row does not satisfy the completed-hit path")
	}
}
