//go:build !windows && !plan9

package discover_test

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/discover"
)

// A non-regular existing root (fifo) keeps the "not a directory" error.
// Build-tagged: windows has no fifos (no syscall.Mkfifo there).
func TestListFileRootFifo(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pipe.txt")
	if errno := syscall.Mkfifo(fifo, 0o644); errno != nil {
		t.Skipf("mkfifo: %v", errno)
	}
	if _, err := discover.ListTxt(fifo); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("err = %v, want is not a directory", err)
	}
}
