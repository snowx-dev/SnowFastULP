package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/testutil"
)

// -silent is quiet mode on BOTH streams: a clean run prints nothing at all
// (no recap box, no footers) while the output file still lands and the exit
// code stays 0.
func TestSilentCleanRunPrintsNothing(t *testing.T) {
	r := newExitRun(t)
	input := filepath.Join(r.dir, "logs", "victim")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "Passwords.txt"), []byte("URL: a.com\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr, stdout, code := r.runSandboxed(t, "-silent", filepath.Join(r.dir, "logs"))
	if code != exitcode.Clean {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, exitcode.Clean, stderr)
	}
	if stderr != "" {
		t.Fatalf("silent clean run must print no stderr:\n%s", stderr)
	}
	if stdout != "" {
		t.Fatalf("silent clean run must print no stdout:\n%s", stdout)
	}
	// Quiet mode never skips the work: the ULP output still commits.
	outDir := filepath.Join(r.dir, "out")
	entries, err := os.ReadDir(outDir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("output missing: entries=%v err=%v", entries, err)
	}
	got, err := os.ReadFile(filepath.Join(outDir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "a.com:u:p\n" {
		t.Fatalf("output = %q, want a.com:u:p", string(got))
	}
}

// Usage errors survive -silent on stderr with their exit code — scripts need
// both (locked decision).
func TestSilentKeepsUsageErrors(t *testing.T) {
	r := newExitRun(t)
	stderr, _, code := r.runSandboxed(t, "-silent", "first", "second")
	testutil.AssertShortUsageError(t, stderr, code, "expected exactly one input path")
}

// A partial run stays partial and stays quiet: the exit code alone carries
// the outcome (partial prints no reason line even in normal mode), so a
// -silent partial run is byte-silent on both streams. The failing source is
// a hard !OK corrupt archive — parse-quality issues on a yielding run are
// clean under the 2026-11-29 UX lock, not partials.
func TestSilentPartialRunIsQuietAndPartial(t *testing.T) {
	r := newExitRun(t)
	input := filepath.Join(r.dir, "logs")
	for _, sub := range []string{"good", "broken"} {
		if err := os.MkdirAll(filepath.Join(input, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(input, "good", "Passwords.txt"), []byte("URL: a.com\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "broken", "dump.zip"), []byte("not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	stderr, stdout, code := r.runSandboxed(t, "-silent", input)
	if code != exitcode.Partial {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, exitcode.Partial, stderr)
	}
	if stderr != "" || stdout != "" {
		t.Fatalf("silent partial run must print nothing:\nstderr:\n%s\nstdout:\n%s", stderr, stdout)
	}
}

// A nothing-usable run under -silent is quiet on BOTH streams (plan v6 §II.6:
// nothing-usable lines are recap surfaces, suppressed) while the exit code
// alone carries the outcome. The non-silent reason line stays pinned by the
// exitcode e2e suite.
func TestSilentNothingUsableRunIsQuiet(t *testing.T) {
	r := newExitRun(t)
	// An empty input dir discovers no sources at all: the nothing-usable arm.
	input := filepath.Join(r.dir, "logs")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	stderr, stdout, code := r.runSandboxed(t, "-silent", input)
	if code != exitcode.NothingUsable {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, exitcode.NothingUsable, stderr)
	}
	if stderr != "" || stdout != "" {
		t.Fatalf("silent nothing-usable run must print nothing:\nstderr:\n%s\nstdout:\n%s", stderr, stdout)
	}
}
