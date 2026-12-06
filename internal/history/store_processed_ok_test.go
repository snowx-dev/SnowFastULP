package history_test

// Migration pin for the incoming-features verdict round rec 1 (2026-11-30
// owner decision): the processed-OK bit is a schema v3 addition. A pre-
// upgrade database opens clean and every pre-upgrade entry — rows recorded
// before the bit existed — reports processed-OK=false: seen-only, never
// deletable (fail-safe default). Tests run against synthetic scratch
// databases built from the raw schema shape, never a real one.

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

func seedPreUpgradeDB(t *testing.T, version int) (path, pwHashHex string, id history.Identity) {
	t.Helper()
	path = t.TempDir() + "/history.sqlite3"
	db := openRawDB(t, path)
	t.Cleanup(func() { db.Close() })
	// v1 shape: no pw_hash; v2 shape: pw_hash, no processed_ok. Either way
	// the pre-upgrade row has no processed-OK bit. The SQL text mirrors the
	// canonical createSchema shape so validateSchemaQuery accepts the
	// pre-migration schema (the same seed shape password_hash_test uses).
	// The v1 column set is the canonical head; v2 appends the pw_hash
	// column exactly as the writer's ALTER/CREATE spell it.
	schema := `CREATE TABLE history_entries (
    digest        BLOB    NOT NULL CHECK(length(digest) = 8),
    size_bytes    INTEGER NOT NULL CHECK(size_bytes >= 0),
    completed_at  INTEGER NOT NULL,
    PRIMARY KEY (digest, size_bytes)
) WITHOUT ROWID;`
	if version == 2 {
		schema = `CREATE TABLE history_entries (
    digest        BLOB    NOT NULL CHECK(length(digest) = 8),
    size_bytes    INTEGER NOT NULL CHECK(size_bytes >= 0),
    completed_at  INTEGER NOT NULL,
    pw_hash BLOB CHECK(pw_hash IS NULL OR length(pw_hash) = 32),
    PRIMARY KEY (digest, size_bytes)
) WITHOUT ROWID;`
	}
	pwHash := ""
	if version == 2 {
		pwHash = ", x'" + fmt.Sprintf("%064x", sha256.Sum256([]byte("pre-upgrade pw file"))) + "'"
	}
	id = history.Identity{Hash: 0x1122334455667788, Size: 42}
	insert := fmt.Sprintf(`INSERT INTO history_entries VALUES(x'%016x', %d, 1700000000%s);`, id.Hash, id.Size, pwHash)
	if _, err := db.Exec(fmt.Sprintf(`PRAGMA application_id = %d;
PRAGMA user_version = %d;
%s
%s`, historyApplicationID, version, schema, insert)); err != nil {
		t.Fatal(err)
	}
	return path, pwHashHex, id
}

func TestProcessedOKMigrationPreUpgradeEntriesNotDeletable(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			path, _, id := seedPreUpgradeDB(t, version)
			store, err := history.Open(path)
			if err != nil {
				t.Fatalf("pre-upgrade v%d database must open clean (migration): %v", version, err)
			}
			defer store.Close()
			ok, err := store.LookupProcessed(context.Background(), []history.Identity{id})
			if err != nil {
				t.Fatal(err)
			}
			if ok[id] {
				t.Fatalf("pre-upgrade entry must be non-deletable (processed-OK=false): got true")
			}
			// A fresh successful record flips only ITS OWN entry.
			ok2, err := store.LookupProcessed(context.Background(), []history.Identity{{Hash: 0xaabbccddeeff0011, Size: 7}})
			if err != nil {
				t.Fatal(err)
			}
			if ok2[history.Identity{Hash: 0xaabbccddeeff0011, Size: 7}] {
				t.Fatalf("unrecorded identity must not report processed-OK")
			}
			if err := store.RecordEntries(context.Background(), map[history.Identity]history.Entry{
				{Hash: 0xaabbccddeeff0011, Size: 7}: {ProcessedOK: true},
			}); err != nil {
				t.Fatal(err)
			}
			ok3, err := store.LookupProcessed(context.Background(), []history.Identity{
				id, {Hash: 0xaabbccddeeff0011, Size: 7},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !ok3[history.Identity{Hash: 0xaabbccddeeff0011, Size: 7}] {
				t.Fatalf("a successful run's record must report processed-OK=true")
			}
			if ok3[id] {
				t.Fatalf("the pre-upgrade entry must stay non-deletable after migration: got true")
			}
		})
	}
}

// A failed-run record (ProcessedOK=false) and an identity-only record stay
// non-deletable; RecordEntries upsert does not flip the bit.
func TestProcessedOKRecordBitFollowsProvenance(t *testing.T) {
	path := t.TempDir() + "/history.sqlite3"
	store, err := history.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	failed := history.Identity{Hash: 1, Size: 10}
	clean := history.Identity{Hash: 2, Size: 20}
	identityOnly := history.Identity{Hash: 3, Size: 30}
	if err := store.RecordEntries(ctx, map[history.Identity]history.Entry{
		failed:       {},
		clean:        {ProcessedOK: true},
		identityOnly: {},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Record(ctx, []history.Identity{identityOnly}); err != nil {
		t.Fatal(err)
	}
	ok, err := store.LookupProcessed(ctx, []history.Identity{failed, clean, identityOnly})
	if err != nil {
		t.Fatal(err)
	}
	if ok[failed] || ok[identityOnly] {
		t.Fatalf("failed/identity-only records must be non-deletable: %v", ok)
	}
	if !ok[clean] {
		t.Fatalf("a successful run's record must be deletable: %v", ok)
	}
}
