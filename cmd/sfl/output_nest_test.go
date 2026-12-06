package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Row 2 e2e: -o resolving into the input tree must refuse with a one-line
// usage error (exit 2) before anything is written — discovery walks the
// input dir recursively, so output written into it would be rediscovered as
// a source on the next run. -odr is a dry run and stays exempt.
func TestOutputNestInInputTreeRefusesE2E(t *testing.T) {
	r := newExitRun(t)
	input := filepath.Join(r.dir, "logs")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "Passwords.txt"), []byte("URL: a.com\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Run("-o refuses", func(t *testing.T) {
		r.out = ""
		stderr, _, code := r.runSandboxed(t, input, "-o", input+string(filepath.Separator))
		if code != 2 {
			t.Fatalf("exit = %d, want usage 2\nstderr:\n%s", code, stderr)
		}
		if !strings.Contains(stderr, "cannot nest the output directory inside the input tree") {
			t.Fatalf("missing nesting wording:\n%s", stderr)
		}
		if !strings.Contains(stderr, input) {
			t.Fatalf("refusal must name the output path:\n%s", stderr)
		}
	})
	// Re-aimed by the risk-class scoping (qa-bench item 119): a Library
	// (-od) writes .zst archives, which sfl's discovery does not ingest
	// (isArchiveFile = zip/rar/7z only), so a nested Library is NOT
	// rediscovered on the next run — the guard stays scoped to the
	// uncompressed -o class and the -od arm asserts the ALLOW now.
	t.Run("-od allowed", func(t *testing.T) {
		r.out = ""
		stderr, _, code := r.runSandboxed(t, input, "-od", input+string(filepath.Separator))
		if code == 2 && strings.Contains(stderr, "cannot nest the output directory inside the input tree") {
			t.Fatalf("nested -od must stay allowed (Library archives are not discovery candidates):\n%s", stderr)
		}
	})
	t.Run("-odr exempt", func(t *testing.T) {
		r.out = ""
		stderr, _, code := r.runSandboxed(t, input, "-odr", input+string(filepath.Separator))
		if code == 2 {
			t.Fatalf("dry run must stay exempt from the nesting guard:\n%s", stderr)
		}
		if strings.Contains(stderr, "cannot nest the output directory inside the input tree") {
			t.Fatalf("dry run must not carry the nesting refusal:\n%s", stderr)
		}
	})
}
