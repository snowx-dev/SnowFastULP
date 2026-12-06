package main

import (
	"os"
	"path/filepath"
	"testing"
)

// M-4 (2026-11-29): a directory symlink as the watched root must discover
// monitor candidates (WalkDir does not descend into a symlinked root).
func TestMonitorCandidatesDiscoversDirSymlinkRoot(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	pw := filepath.Join(real, "Passwords.txt")
	if err := os.WriteFile(pw, []byte("URL: https://example.com\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "watch")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	cands, err := monitorCandidates(link, false, nil, nil)
	if err != nil {
		t.Fatalf("dir-symlink watched root: %v", err)
	}
	if len(cands) != 1 || cands[0].info.Name() != "Passwords.txt" {
		t.Fatalf("dir-symlink watched root must discover: %d candidates", len(cands))
	}
	// Real-path control.
	cands, err = monitorCandidates(real, false, nil, nil)
	if err != nil || len(cands) != 1 {
		t.Fatalf("real root control: %d candidates (err=%v)", len(cands), err)
	}
}
