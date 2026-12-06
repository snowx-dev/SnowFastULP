package sflog

// RED pins for the land-now correctness round (C-03, 2026-12-01): a single
// line over the scanner cap (maxScanLineLen) must not fail the whole loose
// source. The parser skips the line, counts it, and reports it; the source
// completes done-with-warning. Fail-safe: a partially-processed source is
// NOT fully processed — HistoryComplete stays false so -del never
// authorizes it (only fully-processed sources stay delete-eligible).
//
// A skipped overlong line inside a labeled Key: value block must also RESET
// the in-progress block (labeledScan.line/flush semantics): otherwise the
// next record's PASS would complete the previous record's URL+USER and
// splice two adjacent records together.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// giantLine is one line over the scanner cap.
func giantLine() string {
	return "x.example:u3:" + strings.Repeat("z", 4<<20+1) + "\n"
}

// runLooseFixture writes body as a loose .txt under a fresh input dir and
// runs the engine over it, collecting issues and results.
func runLooseFixture(t *testing.T, body string) (string, []Issue, []SourceResult) {
	t.Helper()
	dir := t.TempDir()
	input := filepath.Join(dir, "creds")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(input, "pws.txt")
	if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var issues []Issue
	e := &Engine{Workers: 1, Passwords: []string{""}, OnIssue: func(path string, kind IssueKind, err error) {
		issues = append(issues, Issue{Path: path, Kind: kind, Err: err})
	}}
	var out bytes.Buffer
	_, results, err := e.Run(context.Background(), input, &out)
	if err != nil {
		t.Fatalf("Engine.Run error = %v, want the source to complete (skip + report, not fail)", err)
	}
	return out.String(), issues, results
}

// TestLooseFileSkipsOverlongLine: one over-cap line among good lines — the
// good data must survive, the skip must be counted and reported, and the
// source must complete done-with-warning without losing its delete
// authorization.
func TestLooseFileSkipsOverlongLine(t *testing.T) {
	out, issues, results := runLooseFixture(t,
		"a.example:u1:p1\nb.example:u2:p2\n"+giantLine()+"c.example:u4:p4\n")
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	r := results[0]
	if !r.OK || !r.HadIssue || r.HistoryComplete {
		t.Fatalf("result = OK=%v HadIssue=%v HistoryComplete=%v, want done-with-warning (OK, HadIssue, NOT history-complete/-del eligible)", r.OK, r.HadIssue, r.HistoryComplete)
	}
	if len(issues) != 1 {
		t.Fatalf("issues = %+v, want exactly the overlong-line report", issues)
	}
	if issues[0].Err == nil || !strings.Contains(issues[0].Err.Error(), "skipped") {
		t.Fatalf("issue = %+v, want a skip count in the report", issues[0])
	}
	for _, want := range []string{"a.example:u1:p1", "b.example:u2:p2", "c.example:u4:p4"} {
		if !strings.Contains(out, want) {
			t.Fatalf("good line %q missing from output %q: the source must not fail on one bad line", want, out)
		}
	}
	if strings.Contains(out, "u3") {
		t.Fatalf("overlong line leaked into output: %q", out)
	}
}

// TestLabeledBlockResetsOnOverlongLine: an over-cap PASSWORD line mid-block
// must reset the labeled block — record one is lost (its PASS was the
// skipped line) and record two must NOT be spliced onto record one's
// URL+USER.
func TestLabeledBlockResetsOnOverlongLine(t *testing.T) {
	out, issues, results := runLooseFixture(t,
		"URL: https://one.example/login\nUSER: u1\nPASS: "+giantLine()+
			"URL: https://two.example/login\nUSER: u2\nPASS: p2\n")
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	r := results[0]
	if !r.OK || !r.HadIssue || r.HistoryComplete {
		t.Fatalf("result = OK=%v HadIssue=%v HistoryComplete=%v, want done-with-warning", r.OK, r.HadIssue, r.HistoryComplete)
	}
	if len(issues) != 1 {
		t.Fatalf("issues = %+v, want exactly the overlong-line report", issues)
	}
	if strings.Contains(out, "u1") {
		t.Fatalf("record one's USER survived without its PASS (spliced/incomplete record): %q", out)
	}
	if !strings.Contains(out, "u2") || !strings.Contains(out, "two.example") {
		t.Fatalf("record two missing from output: %q — adjacent records must not be lost to the skip", out)
	}
}
