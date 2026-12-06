package pathdisp_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/pathdisp"
)

func TestWrapSlashFits(t *testing.T) {
	got := pathdisp.WrapSlash("/short/path", 80)
	if len(got) != 1 || got[0] != "/short/path" {
		t.Fatalf("got %#v", got)
	}
}

func TestWrapSlashPrefersSlash(t *testing.T) {
	p := "/media/sample/20tb/Data_Archive/ulp/Library/sfu_20261128_k7vw2m.txt.zst"
	got := pathdisp.WrapSlash(p, 40)
	if len(got) < 2 {
		t.Fatalf("expected wrap, got %#v", got)
	}
	for i, line := range got {
		if len(line) > 40 {
			t.Fatalf("line %d len %d > 40: %q", i, len(line), line)
		}
	}
	if joined := strings.Join(got, ""); joined != p {
		t.Fatalf("round-trip lost bytes:\n got %q\nwant %q", joined, p)
	}
	if !strings.HasSuffix(got[0], "/") {
		t.Fatalf("first break should keep trailing slash: %q", got[0])
	}
}

func TestWrapSlashHardBreak(t *testing.T) {
	got := pathdisp.WrapSlash("abcdefghij", 4)
	want := []string{"abcd", "efgh", "ij"}
	if len(got) != len(want) {
		t.Fatalf("got %#v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %#v want %#v", got, want)
		}
	}
}

func TestLeanPlain(t *testing.T) {
	got := pathdisp.LeanPlain("Output   ", []string{"/a/b/c"}, 80)
	if got[0] != "Output" {
		t.Fatalf("label trim: %#v", got)
	}
	if got[1] != "/a/b/c" {
		t.Fatalf("path: %#v", got)
	}
}

// Full must NEVER CWD-shorten: a bare relative badge target that resolves
// under the CWD renders as its absolute form — the badge footer's contract.
func TestFullUnderCWD(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if got, want := pathdisp.Full("badge-x.png"), filepath.Join(dir, "badge-x.png"); got != want {
		t.Fatalf("Full(badge-x.png) = %q, want %q", got, want)
	}
	if got, want := pathdisp.Full("sub/b.svg"), filepath.Join(dir, "sub", "b.svg"); got != want {
		t.Fatalf("Full(sub/b.svg) = %q, want %q", got, want)
	}
	// Already-absolute: unchanged.
	abs := filepath.Join(dir, "b.svg")
	if got := pathdisp.Full(abs); got != abs {
		t.Fatalf("Full(abs) = %q, want %q", got, abs)
	}
}

func TestFullOutsideCWD(t *testing.T) {
	if got, want := pathdisp.Full("/tmp/out/badge-x.png"), "/tmp/out/badge-x.png"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFullNotesUnchanged(t *testing.T) {
	if got := pathdisp.Full("(nothing new)"); got != "(nothing new)" {
		t.Fatalf("note passthrough: %q", got)
	}
	if got := pathdisp.Full(""); got != "" {
		t.Fatalf("empty passthrough: %q", got)
	}
}

// LeanPlainFull renders the absolute form where LeanPlain's ForDisplay
// CWD-shortens — the two builders diverge exactly on CWD-relative paths.
func TestLeanPlainFullUnderCWD(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	got := pathdisp.LeanPlainFull("Badge", []string{"badge-sfu-x.png"}, 80)
	if got[0] != "Badge" {
		t.Fatalf("label: %#v", got)
	}
	// The long temp CWD wraps the path on '/'; the line join reproduces it
	// exactly (the LeanPlainFull render must still name the full path).
	if joined := strings.Join(got[1:], ""); joined != filepath.Join(dir, "badge-sfu-x.png") {
		t.Fatalf("LeanPlainFull lost the full path: %#v", got)
	}
	// The sibling builder keeps the CWD-relative convention.
	if rel := pathdisp.LeanPlain("Badge", []string{"badge-sfu-x.png"}, 80); strings.Join(rel[1:], "") != "badge-sfu-x.png" {
		t.Fatalf("LeanPlain must keep the CWD-relative form, got %#v", rel)
	}
}
