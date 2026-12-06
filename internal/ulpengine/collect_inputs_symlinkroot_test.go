package ulpengine

import (
	"os"
	"path/filepath"
	"testing"
)

// M-4 (2026-11-29): a directory symlink as the input root must discover
// (sfu's one-shot and monitor candidate walk route through CollectInputs).
func TestCollectInputsDiscoversDirSymlinkRoot(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "creds.txt"), []byte("https://h:u:p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got, err := CollectInputs(link)
	if err != nil || len(got) != 1 || filepath.Base(got[0]) != "creds.txt" {
		t.Fatalf("dir-symlink root must discover: %v (err=%v)", got, err)
	}
	// Real-path control.
	got, err = CollectInputs(real)
	if err != nil || len(got) != 1 {
		t.Fatalf("real root control: %v (err=%v)", got, err)
	}
}
