package history_test

// Frontier-five verdict round RED tests (2026-11-30). Each test fails at
// base 358f029 for exactly its finding's acceptance criterion and flips
// green in the fix round when the fix lands.

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

// H01: a live history path must never take the immutable DSN off missing
// sidecars. Observable consequence: a read-only store opened while the
// database is quiet (no sidecars) must still see a writer's later commit —
// base pins immutable=1 and reads a frozen snapshot instead.
func TestVerdictH01_ReadOnlyLivePathSeesLaterWrites(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hist.db")
	fileA := filepath.Join(dir, "a.txt")
	fileB := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(fileA, []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("beta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	candA, err := history.FingerprintFile(context.Background(), fileA, nil)
	if err != nil {
		t.Fatal(err)
	}
	candB, err := history.FingerprintFile(context.Background(), fileB, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Seed the database and close it cleanly (sidecars removed).
	writer, err := history.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Record(context.Background(), []history.Identity{candA.ID}); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	// Live-path read-only open: no sidecars exist right now, but a writer
	// may arrive later — this is a live path, not a snapshot.
	reader, exists, err := history.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if !exists || reader == nil {
		t.Fatal("read-only store not opened")
	}

	// A writer commits a new identity while the read-only store is open.
	// The writer stays OPEN: its WAL tail is uncheckpointed, so a frozen
	// immutable snapshot cannot contain the write, while a plain mode=ro
	// reader (the live-path requirement) must see it through the WAL.
	live, err := history.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if err := live.Record(context.Background(), []history.Identity{candB.ID}); err != nil {
		t.Fatal(err)
	}

	// The read-only store must observe the committed write.
	sel, err := history.Select(context.Background(), reader, []history.Candidate{candA, candB})
	if err != nil {
		t.Fatal(err)
	}
	for _, cand := range []struct {
		name      string
		candidate history.Candidate
	}{{"seeded", candA}, {"later write", candB}} {
		found := false
		for _, hit := range sel.Hits {
			if hit.ID == cand.candidate.ID {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("read-only store missed %s after a live writer committed (stale immutable snapshot): hits=%d pending=%d",
				cand.name, len(sel.Hits), len(sel.Pending))
		}
	}
}

// H09: the pre-delete sweep must not touch an unowned user directory whose
// name merely matches the quarantine container pattern. An old, single-entry
// regular file inside it is unrelated data, not a crashed run's payload.
func TestVerdictH09_SweepSparesUnownedUserDir(t *testing.T) {
	parent := t.TempDir()
	// A user directory that happens to match the container-name shape.
	userDir := filepath.Join(parent, ".snowfast-quarantine-0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(userDir, "photo.jpg")
	if err := os.WriteFile(keep, []byte("user data"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(userDir, past, past); err != nil {
		t.Fatal(err)
	}
	// The neighboring file this delete call actually stages.
	victim := filepath.Join(parent, "live.txt")
	if err := os.WriteFile(victim, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate, err := history.FingerprintFile(context.Background(), victim, nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := history.DeleteStaged(context.Background(), []string{victim}, []history.Candidate{candidate}, nil); err != nil {
		t.Fatalf("DeleteStaged: %v", err)
	}
	if _, statErr := os.Stat(keep); statErr != nil {
		t.Fatalf("unowned user file was moved/removed by the stale sweep: %v", statErr)
	}
	if _, statErr := os.Lstat(userDir); statErr != nil {
		t.Fatalf("unowned user directory was removed by the stale sweep: %v", statErr)
	}
}

// H13: after a failed removal, the error report must say where each payload
// actually is — a sibling that was restored to its original path is not
// "preserved at" its quarantine container.
func TestVerdictH13_RestoreErrorReportsActualPaths(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "one.txt")
	p2 := filepath.Join(dir, "two.txt")
	for _, p := range []string{p1, p2} {
		if err := os.WriteFile(p, []byte("body of "+filepath.Base(p)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	candidate, err := history.FingerprintFile(context.Background(), p1, nil)
	if err != nil {
		t.Fatal(err)
	}
	cand2, err := history.FingerprintFile(context.Background(), p2, nil)
	if err != nil {
		t.Fatal(err)
	}

	var failOn string
	history.SetRemoveStagedFn(func(item history.StagedPath) error {
		if failOn == "" {
			if err := history.RemoveStagedForTest(item); err != nil {
				return err
			}
			failOn = item.Original
			return nil
		}
		return os.ErrPermission
	})
	defer history.SetRemoveStagedFn(nil)

	_, err = history.DeleteStaged(context.Background(), []string{p1, p2}, []history.Candidate{candidate, cand2}, nil)
	if err == nil {
		t.Fatal("DeleteStaged accepted injected remove failure")
	}
	// p2 was restored to its original path. The report must state the
	// actual surviving location; claiming "payload preserved at" a
	// quarantine container for a payload that is back at p2 is the H13
	// misreport.
	if !strings.Contains(err.Error(), p2) {
		t.Fatalf("error must name the failed sibling %s:\n%v", p2, err)
	}
	if strings.Contains(err.Error(), "payload preserved at") {
		t.Fatalf("error claims the payload is preserved in its quarantine container, but it was restored to %s:\n%v", p2, err)
	}
}

// H15: the unowned-schema inspection must use a literal reserved-prefix
// check. `NOT LIKE 'sqlite_%'` treats the underscore as a single-character
// wildcard, so a legitimate user table named like the prefix (sqliteXprobe)
// makes an unowned database look claimable — history.Open then claims it.
func TestVerdictH15_UndercoreWildcardSchemaRefused(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "hist.db")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE sqliteXprobe (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := history.Open(dbPath)
	if err == nil {
		store.Close()
		t.Fatal("unowned database with a user table matching sqlite_% was claimed; want refusal")
	}
	if !strings.Contains(err.Error(), "refusing to claim unowned database with an existing schema") {
		t.Fatalf("unexpected refusal reason: %v", err)
	}
}
