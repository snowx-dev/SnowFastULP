package sflog

import (
	"os"
	"path/filepath"
	"testing"
)

// M-4 (2026-11-29): a directory symlink as the INPUT root must discover —
// walkSources resolves such a root once (WalkDir does not descend into a
// symlinked root), and rootMeta's log-group base resolves to the same
// referent so grouping still works. Real and file-symlink arms unchanged.
func TestWalkSourcesDiscoversDirSymlinkRoot(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real")
	if err := os.MkdirAll(filepath.Join(real, "victim"), 0o755); err != nil {
		t.Fatal(err)
	}
	pw := filepath.Join(real, "victim", "Passwords.txt")
	if err := os.WriteFile(pw, []byte("URL: https://example.com\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	var found []string
	if err := walkSources(link, false, func(path string, kind sourceKind) {
		if kind == sourcePassword {
			found = append(found, path)
		}
	}); err != nil {
		t.Fatalf("dir-symlink root: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("dir-symlink root must discover 1 source, got %v", found)
	}
	// The log-group base must resolve identically: the discovered path
	// groups under the root, not per-file.
	absRoot, rootIsDir, err := rootMeta(link)
	if err != nil || !rootIsDir {
		t.Fatalf("rootMeta(dir-symlink): %q dir=%v err=%v", absRoot, rootIsDir, err)
	}
	if got := logGroupKey(absRoot, rootIsDir, found[0]); got != filepath.Join(absRoot, "victim") {
		t.Fatalf("log grouping broke under a symlinked root: key=%q root=%q", got, absRoot)
	}
	// Real-path control: same discovery.
	found = nil
	if err := walkSources(real, false, func(path string, kind sourceKind) {
		if kind == sourcePassword {
			found = append(found, path)
		}
	}); err != nil || len(found) != 1 {
		t.Fatalf("real root control: %v (err=%v)", found, err)
	}
	// File-symlink root control: the link spelling itself is the source.
	fileLink := filepath.Join(t.TempDir(), "Passwords.txt")
	if err := os.Symlink(pw, fileLink); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	found = nil
	if err := walkSources(fileLink, false, func(path string, kind sourceKind) {
		if kind == sourcePassword {
			found = append(found, path)
		}
	}); err != nil || len(found) != 1 || found[0] != fileLink {
		t.Fatalf("file-symlink root control: %v (err=%v)", found, err)
	}
}
