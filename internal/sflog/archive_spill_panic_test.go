package sflog

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// panicAfterReader serves limit bytes, then panics, simulating a hostile
// nested decoder blowing up mid-spill: the panic crosses spillToTemp before
// the caller's recoverAsError sees it, so cleanup must not depend on the copy
// returning normally.
type panicAfterReader struct {
	served int
}

func (r *panicAfterReader) Read(p []byte) (int, error) {
	if r.served >= 3 {
		panic("decoder boom mid-spill")
	}
	n := len(p)
	if n > 3-r.served {
		n = 3 - r.served
	}
	for i := range n {
		p[i] = 'x'
	}
	r.served += n
	return n, nil
}

// F4 pin (converted from the post-review probe): a successfully spilled
// nested member is handed back CLOSED — no open write descriptor survives the
// return (Windows cannot delete an open file, and the fd leaks until GC even
// where removal works).
func TestSpillToTempClosesOnSuccess(t *testing.T) {
	dir := t.TempDir()
	path, used, err := spillToTemp(context.Background(), dir, "inside.zip", strings.NewReader("synthetic"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	if used != int64(len("synthetic")) {
		t.Fatalf("used = %d, want %d", used, len("synthetic"))
	}
	entries, readErr := os.ReadDir("/proc/self/fd")
	if readErr != nil {
		t.Skip(readErr) // fd listing is Linux-only
	}
	for _, e := range entries {
		target, _ := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if target == path {
			t.Fatalf("returned spill %s still has open descriptor fd %s", path, e.Name())
		}
	}
}

// A reader panic mid-copy must not leak the open temp file, the temp file
// itself, or the spill budget: close/remove/release are armed with the
// allocation and disarmed only when the spill succeeds.
func TestSpillToTempCleansUpOnReaderPanic(t *testing.T) {
	dir := t.TempDir()
	budget := newSpillBudget(0, 0)

	var panicked any
	func() {
		defer func() { panicked = recover() }()
		_, _, _ = spillToTemp(context.Background(), dir, "inner.zip", &panicAfterReader{}, nil, budget)
	}()
	if panicked == nil {
		t.Fatal("spillToTemp swallowed the reader panic")
	}
	if got := budget.used.Load(); got != 0 {
		t.Fatalf("spill budget kept %d bytes after a panic; want 0", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("spill directory kept temp files after a panic: %v", names)
	}
}
