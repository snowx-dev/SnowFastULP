package main

// M11 (frontier-five fix round, 2026-11-30): the monitor's approval-time
// instance identity is re-proven AT THE DELETE SITE. A same-size/same-mtime
// replacement (different instance) is not removed — closing the Linux
// micro-window between unchanged() and os.Remove inside DeleteParsedInputs
// and the Windows arm where unchanged() skips SameFile entirely (the ID
// capture itself is unit-tested per GOOS in internal/ulpengine).

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

func newIdentityCandidate(t *testing.T, path string) monCandidate {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	inst, ok := ulpengine.FileInstanceID(path)
	if !ok {
		t.Fatalf("identity capture failed for %s", path)
	}
	return monCandidate{path: path, key: path, info: info, inst: inst, instOK: true}
}

func TestDeleteMonitorUnitReproofsApprovalIdentity(t *testing.T) {
	dir := t.TempDir()
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const content = "https://site-a.example:alpha:secret-one\n"
	path := filepath.Join(dir, "input.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := newIdentityCandidate(t, path)
	res := runResult{outputs: []string{outDir}}

	// Same-size/same-mtime replacement (different instance): NOT removed.
	// The mtime is restored so the guard is doing the work beyond the
	// stat-snapshot veto.
	const replacement = "https://site-b.example:alpha:secret-one\n" // same length
	staged := filepath.Join(dir, "staged.txt")
	if err := os.WriteFile(staged, []byte(replacement), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != orig.info.Size() {
		t.Fatalf("replacement size %d != original %d — fixture must be same-size", info.Size(), orig.info.Size())
	}
	if err := os.Chtimes(path, orig.info.ModTime(), orig.info.ModTime()); err != nil {
		t.Fatal(err)
	}
	_, err = deleteMonitorUnit(context.Background(), nil, "", false, orig, res)
	if err == nil || !strings.Contains(err.Error(), "replaced since approval") {
		t.Fatalf("replacement delete must be refused with the identity error, got %v", err)
	}
	if _, serr := os.Stat(path); serr != nil {
		t.Fatalf("the replacement must be kept: %v", serr)
	}

	// The identical instance (original content back, fresh capture) deletes.
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	same := newIdentityCandidate(t, path)
	if _, err := deleteMonitorUnit(context.Background(), nil, "", false, same, res); err != nil {
		t.Fatalf("identical instance must delete: %v", err)
	}
	if _, serr := os.Stat(path); !os.IsNotExist(serr) {
		t.Fatalf("identical instance must be removed: %v", serr)
	}

	// Output protection survives: a candidate whose path is the run's
	// output is skipped without error and stays on disk.
	guarded := filepath.Join(outDir, "guarded.txt")
	if err := os.WriteFile(guarded, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cand := newIdentityCandidate(t, guarded)
	if _, err := deleteMonitorUnit(context.Background(), nil, "", false, cand, runResult{outputs: []string{guarded}}); err != nil {
		t.Fatalf("output-path candidate must be skipped, not refused: %v", err)
	}
	if _, serr := os.Stat(guarded); serr != nil {
		t.Fatalf("output must stay protected: %v", serr)
	}
}
