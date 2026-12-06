//go:build windows

package ulpengine

import (
	"os"
	"path/filepath"
	"testing"
)

// M11 Windows arm: the by-handle instance capture must distinguish a
// same-size replacement (new file index) from the unchanged file, closing
// the gap where a Windows stat snapshot (size + mtime only) let a
// replacement pass the unchanged-file veto.
func TestFileInstanceIDWindowsRejectsReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, ok := FileInstanceID(path)
	if !ok {
		t.Fatal("instance capture failed on a regular file")
	}
	staged := filepath.Join(dir, "staged.txt")
	if err := os.WriteFile(staged, []byte("abcdefghij"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, path); err != nil {
		t.Fatal(err)
	}
	second, ok := FileInstanceID(path)
	if !ok {
		t.Fatal("instance capture failed after replacement")
	}
	if second == first {
		t.Fatal("a replacement must produce a different instance identity")
	}
	again, ok := FileInstanceID(path)
	if !ok || again != second {
		t.Fatal("identity must be stable for an unchanged file")
	}
}
