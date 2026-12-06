package ulpengine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dryRunResolved builds a minimal bucketed -od Resolved over a fresh input,
// with DestDedupDir pointed where the caller wants.
func dryRunResolved(t *testing.T, destDir string) *Resolved {
	t.Helper()
	dir := t.TempDir()
	input := filepath.Join(dir, "in.txt")
	if err := os.WriteFile(input, []byte("https://site-a.example:user:secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := Resolve(Config{
		Inputs:       []string{input},
		Output:       filepath.Join(t.TempDir(), "out.txt.zst"),
		TempDir:      dir,
		FastPathOff:  true,
		Buckets:      4,
		Compress:     true,
		DestDedup:    true,
		DestDedupDir: destDir,
		DryRun:       true,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.DedupWorkers = 1
	return r
}

// An INACCESSIBLE library (EACCES on stat) must not be treated as an empty one
// under -odr: the preview would report "all new" over a library it never read.
// Only absence may be relaxed in a dry run (LOCKED contract, pinned below).
func TestDryRunInaccessibleDestDirIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged user")
	}
	parent := filepath.Join(t.TempDir(), "blocked")
	lib := filepath.Join(parent, "library")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	if _, serr := os.Stat(lib); serr == nil || !os.IsPermission(serr) {
		t.Fatalf("fixture stat = %v, need EACCES", serr)
	}
	err := Run(context.Background(), dryRunResolved(t, lib), &Metrics{})
	if err == nil {
		t.Fatal("dry run against an inaccessible library treated it as empty")
	}
	if !strings.Contains(err.Error(), "od-scan: dest dir") || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("error = %v, want the propagated dest-dir stat error", err)
	}
}

// LOCKED: a genuinely MISSING library stays allowed in a dry run — the preview
// reports everything as new without touching a path that does not exist yet.
func TestDryRunMissingDestDirStaysAllowed(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "not-yet-a-library")
	if _, serr := os.Stat(missing); !os.IsNotExist(serr) {
		t.Fatalf("fixture stat = %v, need ENOENT", serr)
	}
	if err := Run(context.Background(), dryRunResolved(t, missing), &Metrics{}); err != nil {
		t.Fatalf("dry run against a missing library must stay allowed: %v", err)
	}
}
