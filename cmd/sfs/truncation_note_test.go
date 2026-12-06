package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Post-review guard (no-lib UX round): the 4 MiB line-bound truncation exits 3
// with NO stderr line in the default stream mode — -stats gets the TRUNCATED
// title and -json the error event, but the headline `sfs PATTERN | head`
// invocation told a human nothing. Pins the stderr note.
var truncNoteOnce sync.Once

func TestStreamModeTruncationNote(t *testing.T) {
	bin := buildSFSBin(t)
	dir := t.TempDir()
	// One oversized newline-free line (> maxLineBytes = 4 MiB) carrying the
	// needle, plus a normal trailing line.
	big := strings.Repeat("j", 5_000_000)
	big = big[:2_000_000] + " needle-here " + big[2_000_013:]
	bigPath := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(bigPath, []byte(big+"\nexample.com:after:x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runSFSIn(t, bin, dir, "-txt", bigPath, "needle-here", "-no-update-check")
	if code != 3 {
		t.Fatalf("exit = %d, want 3 (partial)\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "note: 1 line(s) over the 4 MiB line bound truncated; results incomplete") {
		t.Fatalf("stderr missing truncation note:\n%s", stderr)
	}
	// The hits themselves stay valid output.
	if !strings.Contains(stdout, "needle-here") {
		t.Fatalf("stdout missing the oversized-line hit:\n%.200s", stdout)
	}

	// Control: a fixture under the cap stays silent (no note) and exits 0.
	smallPath := filepath.Join(dir, "small.txt")
	if err := os.WriteFile(smallPath, []byte("example.com:needle-here:x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stderr, code = runSFSIn(t, bin, dir, "-txt", smallPath, "needle-here", "-no-update-check")
	if code != 0 || strings.Contains(stderr, "line bound") {
		t.Fatalf("control: exit=%d stderr=%q, want 0 / no note", code, stderr)
	}
}
