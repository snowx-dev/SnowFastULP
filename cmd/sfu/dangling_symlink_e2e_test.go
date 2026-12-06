package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// qa-bench item 119 row 3 (fail-open family): a dangling symlink in the
// input dir is SKIPPED with a warn that names the actual cause — the run
// completes and other files ingest. RED at base: the run exited 1 with the
// misleading "config: stat <path>: no such file or directory".
func TestDanglingSymlinkE2E_SkippedRunCompletes(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "in")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "creds.txt"), []byte("https://example.com:user:pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "nonexistent-target"), filepath.Join(input, "broken.txt")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	output, err := runSFUE2EResult(t, bin, dir, input, "-o", out)
	if err != nil {
		t.Fatalf("run with a dangling symlink must complete:\n%s\n%s", err, output)
	}
	if !strings.Contains(output, "dangling symlink skipped: ") {
		t.Fatalf("run did not warn about the dangling symlink:\n%s", output)
	}
	if strings.Contains(output, "config: stat") {
		t.Fatalf("warn still blames the config:\n%s", output)
	}
	if len(regularFiles(t, out)) == 0 {
		t.Fatal("no output ingested: the good file did not make it")
	}
}

// The C3 all-dangling boundary: every candidate dangling = the
// nothing-discovered class (exit 4), never a hard runtime error.
func TestDanglingSymlinkE2E_AllDanglingIsNothingUsable(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "in")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(input, "broken.txt")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	output, err := runSFUE2EResult(t, bin, dir, input, "-o", out)
	if err == nil {
		t.Fatalf("all-dangling run should exit 4, got success:\n%s", output)
	}
	if ee, ok := err.(interface{ ExitCode() int }); !ok || ee.ExitCode() != 4 {
		t.Fatalf("all-dangling exit = %v, want 4\n%s", err, output)
	}
	if !strings.Contains(output, "dangling symlink skipped") {
		t.Fatalf("all-dangling run did not warn:\n%s", output)
	}
}

// C3 boundary: a VALID out-of-tree symlink still resolves and ingests.
func TestDanglingSymlinkE2E_ValidOutTreeSymlinkIngests(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "in")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(external, []byte("https://example.org:u2:p2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(input, "good.txt")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	output, err := runSFUE2EResult(t, bin, dir, input, "-o", out)
	if err != nil {
		t.Fatalf("valid out-of-tree symlink must still ingest:\n%s\n%s", err, output)
	}
	if strings.Contains(output, "dangling symlink skipped") {
		t.Fatalf("valid symlink was wrongly skipped:\n%s", output)
	}
	if len(regularFiles(t, out)) == 0 {
		t.Fatal("symlinked source did not ingest")
	}
}

// C3 boundary: a symlink LOOP as a file candidate keeps today's fatal path
// (only ENOENT is in scope for the skip).
func TestDanglingSymlinkE2E_SymlinkLoopStaysFatal(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "in")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(input, "loop.txt"), filepath.Join(input, "loop.txt")); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	output, err := runSFUE2EResult(t, bin, dir, input, "-o", out)
	if err == nil {
		t.Fatalf("symlink-loop candidate should stay fatal:\n%s", output)
	}
}
