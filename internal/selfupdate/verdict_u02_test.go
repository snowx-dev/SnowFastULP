package selfupdate

// Verdict U02 (frontier-five round, 2026-11-30): fetch/version gates precede
// locking and recovery, and recovery precedes the dry-run return. So (a) an
// interrupted replacement is NOT repaired when the update service is
// unreachable, and (b) a dry run performs real repair work. RED shapes:
// offline repair must still heal the crash state, and a dry run must leave
// the directory byte-for-byte unchanged.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// crashShapedDir installs two fixture binaries, then builds the interrupted-
// update state: sfu's target removed, its backup holding the old binary, a
// pending journal describing the swap. Returns dir, hooks, and the paths.
func crashShapedDir(t *testing.T) (dir string, hooks *testHooks, target, backup string) {
	t.Helper()
	newSFU := []byte("#!/bin/sh\necho sfu-0.1.2\n")
	newSFS := []byte("#!/bin/sh\necho sfs-0.1.2\n")
	srv, _ := startMockReleaseServer(t, "0.1.2", mustAssetSuffix(t), newSFU, newSFS)
	t.Cleanup(srv.Close)

	dir, hooks = installTestBinaries(t, "old-sfu", "old-sfs", "sfu")
	target = filepath.Join(dir, "sfu"+exeExt())
	backup = filepath.Join(dir, ".sfu"+exeExt()+".old-cafe")
	fixture := fixtureBytes(t)
	if err := os.WriteFile(backup, fixture, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(fixture)
	sumNew := sha256.Sum256(newSFU)
	j := &updateJournal{Version: journalVersion, Entries: []journalEntry{{
		Target:     target,
		NewPath:    filepath.Join(dir, ".sfu"+exeExt()+".new-beef"),
		BackupPath: backup,
		NewSHA256:  hex.EncodeToString(sumNew[:]),
		OldSHA256:  hex.EncodeToString(sum[:]),
		State:      journalStatePending,
	}}}
	if err := writeJournalAtomically(dir, j); err != nil {
		t.Fatal(err)
	}
	return dir, hooks, target, backup
}

// Arm 1: repair must work without network. A fetch failure must not leave
// the interrupted replacement unrepaired.
func TestVerdictU02_OfflineRepairStillHeals(t *testing.T) {
	_, hooks, target, _ := crashShapedDir(t)
	// Unreachable update service: a closed test server (connection refused).
	dead := startDeadServer(t)

	var buf bytes.Buffer
	err := run(nil, "0.1.1", "sfu", &buf, &testHooks{
		releaseURL:     dead,
		executablePath: hooks.executablePath,
	})
	if err == nil {
		t.Fatal("expected the unreachable update service to surface an error")
	}
	if _, statErr := os.Stat(target); statErr != nil {
		t.Fatalf("interrupted replacement not repaired while offline: %v\nrun output:\n%s", statErr, buf.String())
	}
}

// Arm 2: a dry run is read-only inspection. It must not run recovery, so
// the crash state it reports is the crash state on disk.
func TestVerdictU02_DryRunLeavesCrashStateUnchanged(t *testing.T) {
	_, hooks, target, backup := crashShapedDir(t)

	var buf bytes.Buffer
	err := run([]string{"--dry-run"}, "0.1.1", "sfu", &buf, &testHooks{
		releaseURL:     hooks.releaseURL,
		executablePath: hooks.executablePath,
	})
	if err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if !strings.Contains(buf.String(), "no changes made (dry run)") {
		t.Fatalf("dry-run output missing its marker:\n%s", buf.String())
	}
	if _, statErr := os.Stat(target); statErr == nil {
		t.Fatal("dry run healed the missing target: recovery ran during a read-only inspection")
	}
	if _, statErr := os.Stat(backup); errors.Is(statErr, fs.ErrNotExist) {
		t.Fatal("dry run removed the journal backup: recovery ran during a read-only inspection")
	}
}

// startDeadServer returns the URL of a test server that is already closed,
// so a fetch to it fails with a connection error.
func startDeadServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	return url
}
