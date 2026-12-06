package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Post-review CLI behavior fixes driven end to end through the real
// binary: the raw-newline pattern rejection (1a), the ordered -combo skip
// notice (SFS-9), and the debug header's cwd field (M1). Every test here
// ran red on the pre-fix tree. The shared helpers (buildSFSBin, runSFSIn,
// fixtureRoot) live in reservation_guard_test.go.

// 1a: a raw newline in a CLI PATTERN is a usage error (exit 2), not a
// silently mis-handled multi-line pattern.
func TestNewlinePatternRejected(t *testing.T) {
	bin := buildSFSBin(t)
	dir := t.TempDir()
	root := fixtureRoot(t, dir, "needle")
	_, stderr, code := runSFSIn(t, bin, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-txt", root, "a\nb")
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (newline pattern)\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "pattern cannot contain newlines") {
		t.Fatalf("stderr missing newline rejection:\n%s", stderr)
	}
}

// SFS-9: ordered (-stats -o FILE) -combo -l runs must still print the
// skipped-line notice. Buffered hits only bump comboSkipped at the forced
// final flush, which the old notice check ran before.
func TestComboSkipNoticeAfterFinalFlush(t *testing.T) {
	bin := buildSFSBin(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "some random text here\nhttps://example.com:user1:pw1\n"
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "hits.txt")
	_, stderr, code := runSFSIn(t, bin, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-txt", "-stats", "-o", out, "-combo", "-l", "1", root, "random")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "-combo skipped 1 hit line") {
		t.Fatalf("stderr missing the skipped-line notice:\n%s", stderr)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 0 {
		t.Fatalf("output file = %q, want empty (the one matched line is not U:L:P)", data)
	}
}

// M1: the debug header must carry the run's CWD, not a blank.
func TestDebugHeaderCarriesCwd(t *testing.T) {
	bin := buildSFSBin(t)
	dir := t.TempDir()
	root := fixtureRoot(t, dir, "needle")
	_, _, code := runSFSIn(t, bin, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-txt", "-debug", root, "needle")
	if code != 0 {
		t.Fatalf("exit = %d, want 0", code)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "sfs-debug-*.log"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("debug log glob = %v (err %v), want exactly 1", matches, err)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	want := "cwd: " + dir + "\n"
	if !strings.Contains(string(body), want) {
		t.Fatalf("debug header missing %q:\n%s", want, body)
	}
}
