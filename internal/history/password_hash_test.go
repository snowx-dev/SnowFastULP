package history_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

func TestHistoryPasswordHashMigratesV1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.sqlite3")
	db := openRawDB(t, path)
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA application_id = %d;
PRAGMA user_version = 1;
CREATE TABLE history_entries (
    digest        BLOB    NOT NULL CHECK(length(digest) = 8),
    size_bytes    INTEGER NOT NULL CHECK(size_bytes >= 0),
    completed_at  INTEGER NOT NULL,
    PRIMARY KEY (digest, size_bytes)
) WITHOUT ROWID;
INSERT INTO history_entries VALUES(x'0000000000000001', 3, 10);`, historyApplicationID)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	oldID, newID := history.Identity{Hash: 1, Size: 3}, history.Identity{Hash: 2, Size: 5}
	readOnly, exists, err := history.OpenReadOnly(path)
	if err != nil || !exists {
		t.Fatalf("read-only open v1: exists=%v err=%v", exists, err)
	}
	assertHistoryPasswordHash(t, readOnly, oldID, nil)
	readOnly.Close()
	if got := pragmaInt(t, db, "user_version"); got != 1 {
		t.Fatalf("read-only open changed schema to v%d", got)
	}

	store, err := history.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := pragmaInt(t, db, "user_version"); got != 4 {
		t.Errorf("writable open left schema at v%d, want v4", got)
	}
	newHash := sha256.Sum256([]byte("fixture\n"))
	recordHistoryPasswordHash(t, store, newID, &newHash)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	readOnly, exists, err = history.OpenReadOnly(path)
	if err != nil || !exists {
		t.Fatalf("read-only reopen: exists=%v err=%v", exists, err)
	}
	defer readOnly.Close()
	assertHistoryPasswordHash(t, readOnly, oldID, nil)
	assertHistoryPasswordHash(t, readOnly, newID, &newHash)
	var completedAt int
	if err := db.QueryRow(`SELECT completed_at FROM history_entries WHERE digest = x'0000000000000001'`).Scan(&completedAt); err != nil || completedAt != 10 {
		t.Fatalf("old completion timestamp=%d err=%v, want 10", completedAt, err)
	}
}

func TestHistoryPasswordHashUpsertsSameIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.sqlite3")
	store, err := history.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id := history.Identity{Hash: 37, Size: 77}
	// Successive password misses update the pin (the last miss's file,
	// stable until that file changes); a pw-hash-less failed record keeps
	// the stored pin instead of erasing it (2026-12-01 Scrutizer audit
	// fix 1 — the old blind upsert let a nil record erase the retry pin).
	first, second := sha256.Sum256([]byte("first")), sha256.Sum256([]byte("second"))
	for _, want := range []*[sha256.Size]byte{&first, &second} {
		recordHistoryPasswordHash(t, store, id, want)
		assertHistoryPasswordHash(t, store, id, want)
	}
	recordHistoryPasswordHash(t, store, id, nil)
	assertHistoryPasswordHash(t, store, id, &second)
	db := openRawDB(t, path)
	defer db.Close()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM history_entries").Scan(&count); err != nil || count != 1 {
		t.Fatalf("rows=%d err=%v, want one", count, err)
	}
}

func recordHistoryPasswordHash(t *testing.T, store history.EntryStore, id history.Identity, hash *[sha256.Size]byte) {
	t.Helper()
	if err := store.RecordEntries(context.Background(), map[history.Identity]history.Entry{id: {PasswordHash: hash}}); err != nil {
		t.Fatal(err)
	}
}

func assertHistoryPasswordHash(t *testing.T, store history.EntryStore, id history.Identity, want *[sha256.Size]byte) {
	t.Helper()
	hits, err := store.LookupEntries(context.Background(), []history.Identity{id})
	got, hit := hits[id]
	if err != nil || !hit || (got == nil) != (want == nil) || got != nil && *got != *want {
		t.Fatalf("password hash lookup: hit=%v got=%x want=%x err=%v", hit, got, want, err)
	}
}
