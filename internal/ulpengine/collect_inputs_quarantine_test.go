package ulpengine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectInputsSkipsQuarantineDir(t *testing.T) {
	root := t.TempDir()
	keep := filepath.Join(root, "keep.txt")
	if err := os.WriteFile(keep, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	q := filepath.Join(root, ".snowfast-quarantine-"+strings.Repeat("ab", 16))
	if err := os.Mkdir(q, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(q, "hidden.txt"), []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := CollectInputs(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != keep {
		t.Fatalf("files = %#v, want only %q", files, keep)
	}
	for _, f := range files {
		if strings.Contains(f, ".snowfast-quarantine-") {
			t.Fatalf("quarantine leaked: %s", f)
		}
	}
}
