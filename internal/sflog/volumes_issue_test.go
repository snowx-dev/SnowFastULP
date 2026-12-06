package sflog

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEngineGappedSplitSetNamesMissingPart pins the no-lib UX fix: a gapped
// split set (head present, a middle part gone) must NOT report the factually
// wrong "first part of the set not found" — it names the exact part to
// restore. The orphan arm (no head at all) keeps the generic wording.
func TestEngineGappedSplitSetNamesMissingPart(t *testing.T) {
	// Gapped set: logins.zip.001 + .003, .002 gone.
	blob := buildSplitZipBlob(t)
	gapDir := t.TempDir()
	parts := splitBlob(t, gapDir, "logins.zip", blob, 3)
	if err := os.Remove(parts[1]); err != nil {
		t.Fatal(err)
	}
	gapIssue := runEngineIssue(t, gapDir)
	if gapIssue == nil || gapIssue.Kind != IssueMissingVolume {
		t.Fatalf("gap issues = %+v, want exactly one IssueMissingVolume", gapIssue)
	}
	want := "incomplete split set: missing " + filepath.Join(gapDir, "logins.zip.002")
	if !strings.Contains(gapIssue.Err.Error(), want) {
		t.Fatalf("gap issue text = %q; want substring %q", gapIssue.Err.Error(), want)
	}
	if strings.Contains(gapIssue.Err.Error(), "first part of the set not found") {
		t.Fatalf("gap issue text still claims the head is missing: %q", gapIssue.Err.Error())
	}

	// Orphan: only .002 present, no head — generic wording applies.
	orphanDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(orphanDir, "x.zip.002"), blob[:64], 0o644); err != nil {
		t.Fatal(err)
	}
	orphanIssue := runEngineIssue(t, orphanDir)
	if orphanIssue == nil || orphanIssue.Kind != IssueMissingVolume {
		t.Fatalf("orphan issues = %+v, want exactly one IssueMissingVolume", orphanIssue)
	}
	if !strings.Contains(orphanIssue.Err.Error(), "first part of the set not found") {
		t.Fatalf("orphan issue text = %q; want the generic missing-head wording", orphanIssue.Err.Error())
	}
	if strings.Contains(orphanIssue.Err.Error(), "incomplete split set") {
		t.Fatalf("orphan issue text must not claim a named missing part: %q", orphanIssue.Err.Error())
	}
}

// buildSplitZipBlob writes a small plain zip and returns its bytes: the parts
// are raw byte splits of the archive, and the skip guard fires before any
// member is read, so content is irrelevant — but a real zip keeps the parts
// inside discovery's archive filter.
func buildSplitZipBlob(t *testing.T) []byte {
	t.Helper()
	stage := t.TempDir()
	zipPath := filepath.Join(stage, "logins.zip")
	writeTestZip(t, zipPath, map[string]string{"Passwords.txt": "https://site-a.example:u:p\n"})
	blob, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

// runEngineIssue runs the engine over root and returns the single issue it
// produced (nil when none, fatal when more than one).
func runEngineIssue(t *testing.T, root string) *Issue {
	t.Helper()
	var out bytes.Buffer
	eng := &Engine{Workers: 1, Passwords: []string{""}}
	stats, _, err := eng.Run(context.Background(), root, &out)
	if err != nil {
		t.Fatalf("Run: %v\noutput:\n%s", err, out.String())
	}
	if len(stats.Issues) != 1 {
		t.Fatalf("issues = %+v, want exactly one", stats.Issues)
	}
	return &stats.Issues[0]
}
