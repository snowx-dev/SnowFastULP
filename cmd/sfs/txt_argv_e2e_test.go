package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// e2e pins for the single-file -txt argv contracts, driven through the real
// binary: a lone positional stays the PATTERN even when a CWD file shares its
// name (F2), and -f accepts a positional single-file root in txt mode (F3).
// Every test here ran red on the pre-fix tree (40a3bf5: exit 2 usage errors).

// F2: `sfs -txt needle` must search the [sfs].dir corpus — a same-named CWD
// file does not turn the pattern into a file-only input.
func TestTxtPatternOnlyBeatsCwdSameNameFile(t *testing.T) {
	bin := buildSFSBin(t)
	dir := t.TempDir()
	corpus := filepath.Join(dir, "corpus")
	if err := os.MkdirAll(corpus, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corpus, "a.txt"), []byte("needle:original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A CWD file sharing the pattern's name, with different bytes: the old
	// case-1 branch read this spelling as a file-without-pattern usage error.
	if err := os.WriteFile(filepath.Join(dir, "needle"), []byte("different bytes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfg, []byte("[sfs]\ndir = \"corpus\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := runSFSIn(t, bin, dir,
		"-config", cfg, "-no-update-check", "-txt", "needle")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "needle:original") {
		t.Fatalf("stdout missing the corpus hit:\n%s", stdout)
	}
}

// A BARE .txt-suffixed lone positional that IS an existing CWD file gates to
// the usage error too (the suffix arm of the 2026-11-28 gate — distinct from
// txtPathLike): the token was meant as the file root, not a search pattern.
// The F2 pin above covers the spared bare-extensionless arm.
func TestTxtBareTxtSuffixFileGates(t *testing.T) {
	bin := buildSFSBin(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bare.txt"), []byte("data\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runSFSIn(t, bin, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-txt", "bare.txt")
	if code != 2 {
		t.Fatalf("exit = %d, want 2\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, `file "bare.txt" given but no pattern`) {
		t.Fatalf("stderr missing the gate wording:\n%s", stderr)
	}
}

// txtFModeFileRootFixture writes a single-file corpus with one line per
// term and a two-term terms file; the terms map to disjoint lines so each
// per-term output is attributable.
func txtFModeFileRootFixture(t *testing.T) (dir, source, terms string) {
	t.Helper()
	dir = t.TempDir()
	source = filepath.Join(dir, "source.txt")
	if err := os.WriteFile(source, []byte("needle line one\nexample line two\nplain\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	terms = filepath.Join(dir, "terms.txt")
	if err := os.WriteFile(terms, []byte("needle\nexample\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, source, terms
}

// F3a: -f with a positional single-file root in txt mode streams every
// term's hits to stdout (the root is the file itself, not a dir).
func TestTxtFModeFileRootStreams(t *testing.T) {
	bin := buildSFSBin(t)
	dir, source, terms := txtFModeFileRootFixture(t)
	stdout, stderr, code := runSFSIn(t, bin, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-txt", "-f", terms, source)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stdout, "needle line one") {
		t.Fatalf("stdout missing the needle hit:\n%s", stdout)
	}
	if !strings.Contains(stdout, "example line two") {
		t.Fatalf("stdout missing the example hit:\n%s", stdout)
	}
}

// F3b: same shape with -o DIR — one file per term, each carrying only its
// own term's hits (the -o dir sits beside the file root, never under it).
func TestTxtFModeFileRootPerTermFiles(t *testing.T) {
	bin := buildSFSBin(t)
	dir, source, terms := txtFModeFileRootFixture(t)
	outDir := filepath.Join(dir, "out")
	_, stderr, code := runSFSIn(t, bin, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-txt", "-f", terms, source, "-o", outDir)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	for term, want := range map[string]string{
		"needle":  "needle line one",
		"example": "example line two",
	} {
		files, err := filepath.Glob(filepath.Join(outDir, term+"_*.txt"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no per-term file for %q: %v (err %v)", term, files, err)
		}
		data, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), want) {
			t.Fatalf("%s missing %q:\n%s", files[0], want, data)
		}
	}
}
