package selfupdate

// Verdict U04 (frontier-five round, 2026-11-30): completed-entry cleanup used
// to fail the whole recovery on the same locked-backup removal error that the
// swap path treats by hiding, and the staging sweep glob-deleted ANY .old
// match. Corrected design: the hide fallback applies only to the verified
// completed entry and the expected permission-class failure; a hidden backup
// keeps the journal as its evidence (removed by the next run's recovery);
// unreferenced .old files are never glob-deleted.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestVerdictU04_LockedBackupFailsLoudlyPreservingFiles: a verified
// completed entry whose backup can be neither removed nor hidden must fail
// loudly — never silently discard, never strand the directory half-repaired.
func TestVerdictU04_LockedBackupFailsLoudlyPreservingFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix directory-permission fixture")
	}
	dir := t.TempDir()
	ext := exeExt()
	target := filepath.Join(dir, "sfu"+ext)
	backup := filepath.Join(dir, ".sfu"+ext+".old-cafe")
	newPath := filepath.Join(dir, ".sfu"+ext+".new-beef")
	newBytes, oldBytes := []byte("new-binary"), []byte("old-binary")
	if err := os.WriteFile(target, newBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, oldBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	j := &updateJournal{Version: journalVersion, Entries: []journalEntry{{
		Target: target, NewPath: newPath, BackupPath: backup,
		NewSHA256: hexHash(newBytes), OldSHA256: hexHash(oldBytes),
		State: journalStatePending,
	}}}
	if err := writeJournalAtomically(dir, j); err != nil {
		t.Fatal(err)
	}
	// Unix removal needs a writable directory: lock the backup.
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	var buf bytes.Buffer
	err := recoverInterruptedUpdate(dir, &buf)
	if err == nil {
		t.Fatal("a backup that can be neither removed nor hidden must fail loudly")
	}
	if !strings.Contains(err.Error(), "could not be removed or hidden") {
		t.Fatalf("expected the remove-or-hide failure, got: %v", err)
	}
	// Nothing discarded, nothing stranded: completed target, backup and
	// journal all survive for a later run or manual resolution.
	assertFileContents(t, target, string(newBytes))
	assertFileContents(t, backup, string(oldBytes))
	if _, statErr := os.Stat(filepath.Join(dir, journalFileName)); errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("the journal must be preserved when backup cleanup fails")
	}
}
