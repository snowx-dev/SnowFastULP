package pathident_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/pathident"
)

func TestEqualIdentical(t *testing.T) {
	if !pathident.Equal(`C:\a\b`, `C:\a\b`) {
		t.Fatal()
	}
}

func TestEqualCaseFoldWindowsOnly(t *testing.T) {
	same := pathident.Equal(`C:\Out.jsonl`, `C:\out.jsonl`)
	if runtime.GOOS == "windows" && !same {
		t.Fatal("windows must EqualFold")
	}
	if runtime.GOOS != "windows" && same {
		t.Fatal("unix must be byte-equal only")
	}
}

func TestLinkRefersToCaseFoldDangling(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("case-fold referent compare is the Windows contract under test")
	}
	dir := t.TempDir()
	link := filepath.Join(dir, "link.jsonl")
	// dangling target with different case than protected spelling
	if err := os.Symlink(filepath.Join(dir, "History.sqlite3"), link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	protected := filepath.Join(dir, "history.sqlite3")
	if !pathident.LinkRefersTo(link, protected) {
		t.Fatal("dangling link must EqualFold-match protected spelling on Windows")
	}
}
