package sflog

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	zipenc "github.com/yeka/zip"
)

// runZipFilesAt is runZipFiles with a caller-owned temp dir — it drives
// readZipFiles directly so tests can observe spills and counts.
func runZipFilesAt(t *testing.T, path, tempDir string, passwords []string, sem chan struct{}) (creds []string, files, nested, issues int) {
	t.Helper()
	zr, err := zipenc.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	ec := extractCtx{
		passwords: passwords,
		tempDir:   tempDir,
		display:   path,
		emit:      func(c Credential) { creds = append(creds, FormatULPLine(c, false)) },
		onIssue:   func(string, IssueKind, error) { issues++ },
		sem:       sem,
	}
	if sem != nil {
		sem <- struct{}{}
		defer func() { <-sem }()
	}
	scan, err := readZipFiles(context.Background(), zr.File, ec, 1<<20)
	if err != nil {
		t.Fatalf("readZipFiles: %v", err)
	}
	return creds, scan.files, scan.nestedArchives, issues
}

// storedWrapper builds a zip whose members are all STORED (so nested archive
// members qualify for the in-place read).
func storedWrapper(t *testing.T, members map[string][]byte) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zipenc.NewWriter(&buf)
	for name, data := range members {
		w, err := zw.CreateHeader(&zipenc.FileHeader{Name: name, Method: zipenc.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "outer.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestNestedStoredZipReadInPlace proves a STORED, unencrypted nested zip is
// read in place: same credentials as the spill path, and the spill hook never
// fires for it — while a DEFLATED inner member still spills (proving the hook
// and the eligibility gate are real). Without the in-place path the stored
// member spills too (RED).
func TestNestedStoredZipReadInPlace(t *testing.T) {
	inner := zipBytes(t, map[string][]byte{
		"v/Passwords.txt": []byte("URL: https://inplace.example/login\nUSER: u\nPASS: p\n"),
	})
	outer := storedWrapper(t, map[string][]byte{"nest/inner.zip": inner})
	// The same inner content inside a DEFLATED wrapper member, so the spill
	// fallback still has a test subject.
	var deflatedOuter bytes.Buffer
	zw := zipenc.NewWriter(&deflatedOuter)
	w, err := zw.CreateHeader(&zipenc.FileHeader{Name: "nest/deflated.zip", Method: zipenc.Deflate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(inner); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	deflatedPath := filepath.Join(t.TempDir(), "outer_deflated.zip")
	if err := os.WriteFile(deflatedPath, deflatedOuter.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	tempDir := t.TempDir()
	var spilled []string
	spillHook = func(name string) { spilled = append(spilled, name) }
	t.Cleanup(func() { spillHook = nil })

	creds, files, nested, issues := runZipFilesAt(t, outer, tempDir, []string{""}, nil)
	if files != 1 || nested != 1 || issues != 0 {
		t.Fatalf("counts = (%d files, %d nested, %d issues), want (1, 1, 0)", files, nested, issues)
	}
	if len(creds) != 1 {
		t.Fatalf("creds = %v, want the inner member's one credential", creds)
	}
	if len(spilled) != 0 {
		t.Fatalf("stored nested member was spilled: %v", spilled)
	}
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp files left behind: %v", entries)
	}

	// The DEFLATED wrapper still goes through the spill path.
	spilled = nil
	dcreds, dfiles, dnested, issues2 := runZipFilesAt(t, deflatedPath, t.TempDir(), []string{""}, nil)
	if len(spilled) != 1 {
		t.Fatalf("deflated nested member did not spill: %v", spilled)
	}
	if dfiles != files || dnested != nested || issues2 != 0 || len(dcreds) != 1 {
		t.Fatalf("deflated path results = (%d files, %d nested, %d issues, %d creds)", dfiles, dnested, issues2, len(dcreds))
	}
}

// TestNestedStoredZipDecoyIsolated proves a STORED nested member whose bytes
// are not a zip is recorded as an isolated issue (same as the spill path's
// signature sniff), never a crash or a ctx error.
func TestNestedStoredZipDecoyIsolated(t *testing.T) {
	inner := zipBytes(t, map[string][]byte{
		"v/Passwords.txt": []byte("URL: https://real.example/login\nUSER: u\nPASS: p\n"),
	})
	outer := storedWrapper(t, map[string][]byte{
		"nest/decoy.zip": []byte("this is definitely not a zip archive payload"),
		"nest/real.zip":  inner,
	})
	spillHook = func(string) {}
	t.Cleanup(func() { spillHook = nil })
	_, _, nested, issues := runZipFilesAt(t, outer, t.TempDir(), []string{""}, nil)
	if nested != 2 || issues != 1 {
		t.Fatalf("counts = (%d nested, %d issues), want (2, 1)", nested, issues)
	}
}

// TestNestedZipFanOutParity proves the depth-1 fan-out (a wrapper zip whose
// single nested zip has >= minParallelZipMembers members) yields exactly the
// sequential path's credentials. Without the depth-1 gate this fixture is
// read entirely on one core; with it the inner members run on the pool.
func TestNestedZipFanOutParity(t *testing.T) {
	inner := make(map[string][]byte, 12)
	for i := 0; i < 12; i++ {
		inner[fmt.Sprintf("v%02d/Passwords.txt", i)] =
			[]byte(fmt.Sprintf("URL: https://fan%02d.example/login\nUSER: u%02d\nPASS: p%02d\n", i, i, i))
	}
	outer := storedWrapper(t, map[string][]byte{"inner12.zip": zipBytes(t, inner)})

	seqCreds, seqFiles, seqNested, seqIssues := runZipFilesAt(t, outer, t.TempDir(), []string{""}, nil)
	parCreds, parFiles, parNested, parIssues := runZipFilesAt(t, outer, t.TempDir(), []string{""}, make(chan struct{}, 4))
	if seqFiles != 12 || seqNested != 1 || seqIssues != 0 {
		t.Fatalf("sequential counts = (%d, %d, %d), want (12, 1, 0)", seqFiles, seqNested, seqIssues)
	}
	if parFiles != seqFiles || parNested != seqNested || parIssues != seqIssues {
		t.Fatalf("parallel counts = (%d, %d, %d), want (%d, %d, %d)",
			parFiles, parNested, parIssues, seqFiles, seqNested, seqIssues)
	}
	if len(seqCreds) != 12 || len(parCreds) != 12 {
		t.Fatalf("creds sequential=%d parallel=%d, want 12 each", len(seqCreds), len(parCreds))
	}
	for i := range seqCreds {
		if seqCreds[i] != parCreds[i] {
			t.Fatalf("emit order diverges at %d:\n seq %s\n par %s", i, seqCreds[i], parCreds[i])
		}
	}
}

// TestParallelMembersDepthGate pins the fan-out gate: depth 0 and 1 with a
// budget and enough members fan out; everything else stays sequential.
// The depth-1 case is the nested fan-out (depth gate 0→≤1); a revert of that
// change fails here (RED).
func TestParallelMembersDepthGate(t *testing.T) {
	sem := make(chan struct{}, 1)
	for _, tc := range []struct {
		depth int
		n     int
		sem   chan struct{}
		want  bool
	}{
		{0, 8, sem, true},
		{1, 8, sem, true},
		{2, 8, sem, false},
		{1, 7, sem, false},
		{0, 8, nil, false},
	} {
		ec := extractCtx{sem: tc.sem, depth: tc.depth}
		if got := ec.parallelMembers(tc.n); got != tc.want {
			t.Errorf("parallelMembers(depth=%d, n=%d, sem!=nil=%v) = %v, want %v",
				tc.depth, tc.n, tc.sem != nil, got, tc.want)
		}
	}
}
