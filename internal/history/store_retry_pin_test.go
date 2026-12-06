package history_test

// Upsert retry-pin preservation (2026-12-01 Scrutizer audit fix 1): a later
// failed upsert must not erase a stored password-hash retry pin, and a
// failed upsert must never downgrade a good processed-OK row. RED pin written
// against the blind upsert (pw_hash=excluded.pw_hash) and expected to fail at
// c48e803.

import (
	"context"
	"crypto/sha256"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

func TestRecordEntriesFailedUpsertKeepsRetryPinAndGoodRow(t *testing.T) {
	path := t.TempDir() + "/history.sqlite3"
	store, err := history.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	// Pinned retry pin: a password-missed run recorded its password-file
	// hash; a LATER failed record (no pw hash — e.g. an open failure on
	// the same content) must not erase it.
	pin := sha256.Sum256([]byte("password file"))
	pinned := history.Identity{Hash: 1, Size: 10}
	if err := store.RecordEntries(ctx, map[history.Identity]history.Entry{
		pinned: {PasswordHash: &pin},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordEntries(ctx, map[history.Identity]history.Entry{
		pinned: {}, // failed again, no pw attribution
	}); err != nil {
		t.Fatal(err)
	}
	hashes, err := store.LookupEntries(ctx, []history.Identity{pinned})
	if err != nil {
		t.Fatal(err)
	}
	got := hashes[pinned]
	if got == nil || *got != pin {
		t.Fatalf("failed upsert must not erase the stored retry pin: got %v", got)
	}

	// Good row never downgraded: a successful record followed by a failed
	// upsert of the same identity stays processed-OK (deletable).
	good := history.Identity{Hash: 2, Size: 20}
	if err := store.RecordEntries(ctx, map[history.Identity]history.Entry{
		good: {ProcessedOK: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordEntries(ctx, map[history.Identity]history.Entry{
		good: {}, // a later failed record
	}); err != nil {
		t.Fatal(err)
	}
	ok, err := store.LookupProcessed(ctx, []history.Identity{good})
	if err != nil {
		t.Fatal(err)
	}
	if !ok[good] {
		t.Fatalf("failed upsert must not downgrade a processed-OK row")
	}

	// A success still upgrades: failed pin row + success clears the pin.
	if err := store.RecordEntries(ctx, map[history.Identity]history.Entry{
		pinned: {ProcessedOK: true},
	}); err != nil {
		t.Fatal(err)
	}
	hashes2, err := store.LookupEntries(ctx, []history.Identity{pinned})
	if err != nil {
		t.Fatal(err)
	}
	if hashes2[pinned] != nil {
		t.Fatalf("a success must clear the retry pin: got %v", hashes2[pinned])
	}
	ok2, err := store.LookupProcessed(ctx, []history.Identity{pinned})
	if err != nil {
		t.Fatal(err)
	}
	if !ok2[pinned] {
		t.Fatalf("success must set processed-OK")
	}
}
