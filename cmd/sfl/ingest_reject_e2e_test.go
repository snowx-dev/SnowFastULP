package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

// The sfl emit gate owns built-in grammar rejects before library ingest. A
// password over the shared cap is reported against the source, never staged
// into the library, while valid siblings still commit. The reject is a
// parse-quality outcome: since the 2026-09-30 decision it no longer
// withholds history — the source records — and since the 2026-11-29 UX lock
// a run that ingested data exits clean ("if data came in it's good"). Since
// the 2026-11-30 issues-stream ruling the reject never reaches an issues
// file: it is per-credential DEBUG material, aggregated one line per member.
func TestEmitGateRejectsBeforeLibraryIngest(t *testing.T) {
	r := newExitRun(t)
	r.out = "" // -od replaces -o; the two flags are mutually exclusive
	input := filepath.Join(r.dir, "Passwords.txt")
	longPassword := strings.Repeat("p", 65)
	body := "URL: a.com\nUSER: u\nPASS: " + longPassword + "\n" +
		"URL: b.com\nUSER: u2\nPASS: short\n"
	if err := os.WriteFile(input, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	lib := filepath.Join(r.dir, "lib") + string(os.PathSeparator)
	db := filepath.Join(r.dir, "history.sqlite3")
	joutPath := filepath.Join(r.dir, "stats.ndjson")
	stderr, _, code := r.runSandboxed(t, "-debug", "-debug-reject", "-json", joutPath, "-od", lib, "-history", "-history-path", db, "-no-tui", input)
	if code != exitcodeClean {
		t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, exitcodeClean, stderr)
	}
	if !strings.Contains(stderr, "1 extract rejected") {
		t.Errorf("human recap must count the extraction rejection without a percent:\n%s", stderr)
	}
	frames := readJSONL(t, joutPath)
	lines := frames[len(frames)-1]["summary"].(map[string]any)["lines"].(map[string]any)
	if lines["rejected"] != float64(1) || lines["removed"] != float64(1) {
		t.Errorf("partial summary must count one rejected record: %v", lines)
	}

	streamRaw, err := os.ReadFile(joutPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(streamRaw), "library ingest rejected") {
		t.Fatalf("built-in reject leaked into library ingest:\n%s", streamRaw)
	}

	entries, err := os.ReadDir(strings.TrimSuffix(lib, string(os.PathSeparator)))
	if err != nil {
		t.Fatal(err)
	}
	// 2026-11-30 issues-stream ruling: the gate reject is per-credential
	// DEBUG material — no issues log at all; the aggregated per-member line
	// carries the reason in the -debug log instead.
	var rejectArtifact string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "sfl-issues-") && strings.HasSuffix(e.Name(), ".log") {
			t.Fatalf("emit-gate rejects must not create an issues log: %s", e.Name())
		}
		if strings.HasPrefix(e.Name(), "sfl_ingest_rejected_") && strings.HasSuffix(e.Name(), ".txt") {
			rejectArtifact = filepath.Join(r.dir, "lib", e.Name())
		}
	}
	dbgMatches, _ := filepath.Glob(filepath.Join(r.dir, "lib", "sfl_debug_*.log"))
	if len(dbgMatches) == 0 {
		t.Fatalf("no debug log in library dir for the aggregate check:\n%s", stderr)
	}
	dbgRaw, derr := os.ReadFile(dbgMatches[0])
	if derr != nil {
		t.Fatal(derr)
	}
	if dbg := string(dbgRaw); !strings.Contains(dbg, "credentials rejected: malformed=0, password>64=1") {
		t.Fatalf("debug log missing the aggregated per-member reject line:\n%s", dbg)
	}
	if rejectArtifact != "" {
		rejects, err := os.ReadFile(rejectArtifact)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rejects), longPassword) || strings.Contains(string(rejects), "password>64") {
			t.Fatalf("emit-gate rejection was duplicated into ingest artifact:\n%s", rejects)
		}
	}
}

// TestEmitGateRejectStillRecordsHistory pins the 2026-09-30 decision: a
// gate-rejected credential is parse quality, so its source still records in
// history and a rerun skips it.
func TestEmitGateRejectStillRecordsHistory(t *testing.T) {
	r := newExitRun(t)
	r.out = "" // -od replaces -o; the two flags are mutually exclusive
	input := filepath.Join(r.dir, "Passwords.txt")
	body := "URL: a.com\nUSER: u\nPASS: " + strings.Repeat("p", 65) + "\n" +
		"URL: b.com\nUSER: u2\nPASS: short\n"
	if err := os.WriteFile(input, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	candidate, err := history.FingerprintFile(context.Background(), input, nil)
	if err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(r.dir, "lib") + string(os.PathSeparator)
	db := filepath.Join(r.dir, "history.sqlite3")
	_, _, code := r.runSandboxed(t, "-od", lib, "-history", "-history-path", db, input)
	if code != exitcodeClean {
		t.Fatalf("exit = %d, want %d (yielding parse-issue run is clean)", code, exitcodeClean)
	}
	assertHistoryHit(t, db, candidate.ID, true)
}
