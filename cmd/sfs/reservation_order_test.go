package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestBadgeRefusesReSuffixDefaultPath (review NEW-1): a dangling symlink at
// the predicted -stats default name reads "available" through os.Stat, then
// the O_EXCL reservation re-suffixes the results file onto _2 — a name the
// pre-reservation badge guard never saw. The badge guard must compare the
// RESERVED path: a -badge naming it is refused (exit 2) and everything is
// released, never the PNG silently truncating the run's results file.
func TestBadgeRefusesReSuffixDefaultPath(t *testing.T) {
	bin := buildSFSBin(t)
	now := time.Now()
	refused := false
	for _, stamp := range []string{
		now.Format("20060102-1504"),
		now.Add(time.Minute).Format("20060102-1504"),
	} {
		dir := t.TempDir()
		root := fixtureRoot(t, dir, "keyword")
		// Dangling symlink at the predicted default name: os.Stat follows
		// the link, misses, and the name reads available; O_EXCL refuses
		// the taken path, so the reservation shifts onto _2.
		predicted := filepath.Join(dir, "sfs_results_"+stamp+".txt")
		if err := os.Symlink(filepath.Join(dir, "missing-new1-target"), predicted); err != nil {
			t.Skipf("symlink: %v", err)
		}
		badge := filepath.Join(dir, "sfs_results_"+stamp+"_2.txt")
		stdout, stderr, code := runSFSIn(t, bin, dir,
			"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
			"-txt", "-stats", "-badge", badge, root, "keyword")
		if code == 2 {
			if !strings.Contains(stderr, "overlaps") {
				t.Fatalf("stderr missing collision reason:\n%s", stderr)
			}
			// The dangling link survives, no results file, no PNG.
			if fi, err := os.Lstat(predicted); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("dangling link at predicted name disturbed: %v %v", fi, err)
			}
			if _, err := os.Stat(badge); !os.IsNotExist(err) {
				t.Fatalf("refused run left %s behind", badge)
			}
			refused = true
			break
		}
		if code == 0 {
			// The round's known bug: exit 0 with the PNG written over the
			// reserved results file.
			data, err := os.ReadFile(badge)
			if err == nil && strings.HasPrefix(string(data), "\x89PNG") {
				t.Fatalf("NEW-1 reproduced: badge truncated the reserved results file %s (exit 0)\nstdout:\n%s\nstderr:\n%s", badge, stdout, stderr)
			}
		}
	}
	if !refused {
		t.Fatal("no candidate stamp matched the run's stamp; collision never exercised")
	}
}

// TestJSONOutOpenFailureLeavesNoFOutDebris (review NEW-3): a -json target
// that fails to OPEN (an existing directory) after -f -o allocated per-term
// files exits 1 — the refusal must release the reservations and the run
// created -o dir, never leave empty keyword_<stamp>.txt debris behind.
func TestJSONOutOpenFailureLeavesNoFOutDebris(t *testing.T) {
	bin := buildSFSBin(t)
	dir := t.TempDir()
	root := fixtureRoot(t, dir, "keyword")
	patterns := filepath.Join(dir, "patterns.txt")
	if err := os.WriteFile(patterns, []byte("keyword\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	jsonDir := filepath.Join(dir, "json-target")
	if err := os.MkdirAll(jsonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, code := runSFSIn(t, bin, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-txt", "-f", patterns, "-o", outDir, "-json", jsonDir, root)
	if code == 0 {
		t.Fatal("opening a directory as the -json target must fail")
	}
	// No debris: neither the run-created -o dir nor any per-term file.
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		entries, _ := os.ReadDir(outDir)
		t.Fatalf("failed run left the -o dir behind with %d entries", len(entries))
	}
}
