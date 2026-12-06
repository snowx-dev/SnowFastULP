package discover

import (
	"os"
	"path/filepath"
	"testing"
)

// M-4 (2026-11-29): a directory symlink as the walk root must discover.
// filepath.WalkDir does not descend into a symlinked root (the root
// DirEntry is the link itself); WalkRoot resolves such a root to its
// referent once. Real roots and file-symlink roots return unchanged, and
// child symlinks during the walk are still never followed.
func TestWalkRootResolvesDirSymlinkOnly(t *testing.T) {
	target := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(filepath.Join(target, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "sub", "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	paths, err := ListTxt(link)
	if err != nil {
		t.Fatalf("dir-symlink root: %v", err)
	}
	if len(paths) != 1 || filepath.Base(paths[0]) != "a.txt" {
		t.Fatalf("dir-symlink root must discover: %v", paths)
	}
	// Real-path control unchanged.
	real, err := ListTxt(target)
	if err != nil || len(real) != 1 {
		t.Fatalf("real root control: %v (err=%v)", real, err)
	}
	// File-symlink root unchanged: one file, the link spelling itself.
	fileLink := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(filepath.Join(target, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(target, "f.txt"), fileLink); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	one, err := ListTxt(fileLink)
	if err != nil || len(one) != 1 || one[0] != fileLink {
		t.Fatalf("file-symlink root control: %v (err=%v)", one, err)
	}
}
