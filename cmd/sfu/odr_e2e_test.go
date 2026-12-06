package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// SFU-2 e2e: `-odr` against an INACCESSIBLE library (EACCES on the stat path)
// must exit nonzero — never a clean "Unique 1 entry" preview over a library it
// never read. Only a genuinely MISSING library stays allowed in a dry run.
func TestOdrInaccessibleLibraryFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged user")
	}
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	parent := filepath.Join(dir, "blocked")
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
	input := writeHistoryInput(t, dir, "in.txt", "https://site.example:alice:pass\n")

	output, err := runSFUE2EResult(t, bin, dir, input,
		"-odr", lib, "-no-tui", "-json", filepath.Join(dir, "stats.jsonl"))
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run sfu: %v\n%s", err, output)
	}
	if code == 0 {
		t.Fatalf("inaccessible library exited 0 (preview over unread library):\n%s", output)
	}
	if !strings.Contains(output, "permission denied") {
		t.Fatalf("stderr missing the propagated stat error:\n%s", output)
	}
}

// LOCKED contract: a MISSING library stays allowed in a dry run — exit 0, no
// error, the preview simply reports every line as new.
func TestOdrMissingLibraryStaysAllowed(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "not-yet-a-library")
	input := writeHistoryInput(t, dir, "in.txt", "https://site.example:alice:pass\n")

	output, err := runSFUE2EResult(t, bin, dir, input,
		"-odr", lib, "-no-tui")
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run sfu: %v\n%s", err, output)
	}
	if code != 0 {
		t.Fatalf("missing library dry run exited %d, want 0:\n%s", code, output)
	}
}
