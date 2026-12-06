package sflog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWalkSourcesSkipsQuarantineDir(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep.zip")
	if err := os.WriteFile(keep, []byte("PK"), 0o644); err != nil {
		t.Fatal(err)
	}
	q := filepath.Join(root, ".snowfast-quarantine-"+strings.Repeat("cd", 16))
	if err := os.Mkdir(q, 0o700); err != nil {
		t.Fatal(err)
	}
	hidden := filepath.Join(q, "hidden.zip")
	if err := os.WriteFile(hidden, []byte("PK"), 0o644); err != nil {
		t.Fatal(err)
	}

	var found []string
	err := walkSources(root, false, func(path string, kind sourceKind) {
		if kind == sourceArchive {
			found = append(found, path)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0] != keep {
		t.Fatalf("found = %#v, want only %q", found, keep)
	}
	for _, f := range found {
		if strings.Contains(f, ".snowfast-quarantine-") {
			t.Fatalf("quarantine archive leaked: %s", f)
		}
	}
}
