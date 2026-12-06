package ulpengine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fast-path reject rows reference PHYSICAL source lines: blank records advance
// the position without touching LinesRead (non-empty semantics unchanged), so
// "\n\nnot-a-ulp\n" rejects at position 3, not 1. The bucketed arm's byte-offset
// schema is untouched by this pin.
func TestFastPathRejectRefCountsBlankLines(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.txt")
	if err := os.WriteFile(in, []byte("\n\nnot-a-ulp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rej := filepath.Join(dir, "reject.txt")
	rr, err := NewRejectRecorder(rej)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Resolve(Config{
		Inputs:      []string{in},
		Output:      filepath.Join(dir, "out.txt"),
		TempDir:     dir,
		FastPathOff: true,
		Reject:      rr,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.UseFastPath = true
	m := &Metrics{}
	if err := Run(context.Background(), r, m); err != nil {
		t.Fatal(err)
	}
	if err := rr.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(rej)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "\t3\tnot-a-ulp") {
		t.Fatalf("reject row = %q, want position 3 (physical line, blanks counted)", body)
	}
	if got := m.LinesRead.Load(); got != 1 {
		t.Fatalf("LinesRead = %d, want 1 (non-empty semantics unchanged)", got)
	}
}
