package main

// Park disposition pins (monitor-exit4-park, boss decisions 2026-12-03): a
// batch whose every read line was rejected (email:pass combolists — exit 4,
// NothingUsable) parks: ONE final "FAILED — not ULP format (0/N lines
// parsed)" row, per-member detail in the live issues file, no re-run on
// later polls, park state persisting across monitor restarts via the
// rejected-seen history record. Runtime failures (§II.14.8,
// TestMonitorFailedRowRetries) keep the transient retry — pins elsewhere.
//
// These pins use EXISTING API only (stderr text, issues file, history DB
// via a shared workdir) so they carry true behavioral RED against the
// pre-fix tree: at tip the reason is "no lines" and repeats every poll, and
// no park/rejected issue lines exist. Unit-level pins for the new
// vocabulary/render symbols live in monitor_park_unit_test.go.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
)

// parkComboLines is an email:password combolist — no host/URL field, so the
// strict grammar rejects every line (the owner's deterministic exit-4
// class). Same shape as the live-session fixtures.
var parkComboLines = []string{
	"alice@example.com:pw123456",
	"bob@example.com:hunter22",
	"carol@example.com:letmein99",
}

func writeParkComboFixture(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(parkComboLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// parkRowRe matches the park-class FAILED row's reason cell in a pipe
// snapshot: FAILED, the elapsed clock, then the parameterized reason.
var parkRowRe = regexp.MustCompile(`FAILED [0-9:]+ +not ULP format \(0/[0-9]+ lines parsed\)`)

// legacyRowRe matches the pre-park reason cell.
var legacyRowRe = regexp.MustCompile(`FAILED [0-9:]+ +no lines`)

// findParkIssuesFile locates the monitor session's live issues file by
// CONTENT (os.CreateTemp honors TMPDIR; files are attributed by the fixture
// paths they carry, never by glob timing — isolation rules). want is a
// substring that must appear in the file (a fixture path).
func findParkIssuesFile(t *testing.T, want string) (string, string) {
	t.Helper()
	entries, err := filepath.Glob(filepath.Join(os.TempDir(), "sfu_monitor_issues_*.log"))
	if err != nil {
		t.Fatalf("glob issues files: %v", err)
	}
	for _, p := range entries {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if strings.Contains(string(b), want) {
			return p, string(b)
		}
	}
	return "", ""
}

// TestMonitorNotULPParkRowRenderedOnce: the park-class batch renders exactly
// ONE FAILED row carrying the parameterized reason — never repeated per poll.
func TestMonitorNotULPParkRowRenderedOnce(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	src := writeParkComboFixture(t, watch, "combo.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	// Stability gate ~3s + poll interval: wait for the first FAILED row,
	// then hold past two more polls to prove the row does not repeat.
	p.waitStderr(t, "FAILED", 20*time.Second)
	time.Sleep(7 * time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	out := p.stderr.String()
	if n := len(parkRowRe.FindAllString(out, -1)); n != 1 {
		t.Fatalf("want exactly 1 park-class FAILED row, got %d\nstderr:\n%s", n, out)
	}
	if n := len(legacyRowRe.FindAllString(out, -1)); n != 0 {
		t.Fatalf("legacy \"no lines\" reason must not render for the park class, got %d\nstderr:\n%s", n, out)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("parked file must be KEPT: %v", err)
	}
}

// TestMonitorParkSuppressesAcrossRestart: the park state (rejected-seen
// history record) suppresses the member on later polls AND in a fresh
// monitor session over the same history DB — no second session runs, so no
// second park row ever renders.
func TestMonitorParkSuppressesAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	src := writeParkComboFixture(t, watch, "combo.txt")

	p1 := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p1.waitStderr(t, "FAILED", 20*time.Second)
	time.Sleep(2 * time.Second)
	if code := p1.interrupt(t); code != 130 {
		t.Fatalf("session 1 exit = %d, want 130\nstderr:\n%s", code, p1.stderr.String())
	}

	// Session 2: same workdir → same -history-path (monitorCmd pins the DB
	// at workdir/hist.db). The parked member must never re-run.
	p2 := startMonitorSession(t, dir, watch, "-monitor", "1s")
	time.Sleep(9 * time.Second)
	if code := p2.interrupt(t); code != 130 {
		t.Fatalf("session 2 exit = %d, want 130\nstderr:\n%s", code, p2.stderr.String())
	}
	out := p2.stderr.String()
	if strings.Contains(out, "FAILED") {
		t.Fatalf("parked member must not re-run after restart, got FAILED rows:\n%s", out)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("parked file must be KEPT across restarts: %v", err)
	}
}

// TestMonitorParkedBatchIssuesDetailOnce: the classifying poll writes one
// per-member park line into the session's live issues file (name, lines
// read, reject reason) — exactly once, never per poll.
func TestMonitorParkedBatchIssuesDetailOnce(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	src := writeParkComboFixture(t, watch, "combo.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p.waitStderr(t, "FAILED", 20*time.Second)
	time.Sleep(7 * time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}

	issuesPath, issues := findParkIssuesFile(t, src)
	if issuesPath == "" {
		t.Fatalf("no issues file carries the fixture %s", src)
	}
	parkRe := regexp.MustCompile(`(?m)^park: ` + regexp.QuoteMeta(src) + ` `)
	if n := len(parkRe.FindAllString(issues, -1)); n != 1 {
		t.Fatalf("want exactly 1 park line for %s in %s, got %d:\n%s", src, issuesPath, n, issues)
	}
	for _, want := range []string{"lines-read=3", "rejected=3", "malformed=3", "file kept"} {
		if !strings.Contains(issues, want) {
			t.Fatalf("park line missing %q in %s:\n%s", want, issuesPath, issues)
		}
	}
}

// TestMonitorMixedBatchRejectedIssueDetail: a mixed batch (clean + garbage
// members) stays ONE DONE row with no new terminal rows, and each
// non-parsed member gets exactly one "rejected:" issues-file line.
func TestMonitorMixedBatchRejectedIssueDetail(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := writeParkComboFixture(t, watch, "combo.txt")
	writeMonitorFixture(t, watch, "clean.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p.waitStderr(t, "DONE", 20*time.Second)
	time.Sleep(5 * time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}

	out := p.stderr.String()
	if strings.Contains(out, "FAILED") {
		t.Fatalf("mixed batch must not render a FAILED row:\n%s", out)
	}
	issuesPath, issues := findParkIssuesFile(t, bad)
	if issuesPath == "" {
		t.Fatalf("no issues file carries the fixture %s", bad)
	}
	rejRe := regexp.MustCompile(`(?m)^rejected: ` + regexp.QuoteMeta(bad) + ` `)
	if n := len(rejRe.FindAllString(issues, -1)); n != 1 {
		t.Fatalf("want exactly 1 rejected line for %s in %s, got %d:\n%s", bad, issuesPath, n, issues)
	}
	if !strings.Contains(issues, "lines-read=3") || !strings.Contains(issues, "file kept") {
		t.Fatalf("rejected line missing detail in %s:\n%s", issuesPath, issues)
	}
}

// TestMonitorParkOneShotParity: the rejected-seen park record never
// satisfies the one-shot skip predicate — after a monitor session parked the
// member, a one-shot over the SAME history DB still RE-RUNS the bytes and
// exits 4 NOTHING PARSED (never skip-with-exit-0; store Lookup filters
// outcome IN (completed, rejected-skip), and rejected-seen is neither).
func TestMonitorParkOneShotParity(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	src := writeParkComboFixture(t, watch, "combo.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p.waitStderr(t, "FAILED", 20*time.Second)
	time.Sleep(2 * time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("monitor exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}

	stdout, stderr, code := runMonitorOnce(t, dir, "-history", src)
	if code != exitcode.NothingUsable {
		t.Fatalf("one-shot after park: exit = %d, want %d (NOTHING PARSED — a park record must never skip)\nstderr:\n%s",
			code, exitcode.NothingUsable, stderr)
	}
	if !strings.Contains(stderr, "NOTHING PARSED") {
		t.Fatalf("one-shot after park must re-run and report NOTHING PARSED\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
}

// TestMonitorParkedGrowthReopens: a parked member whose content CHANGES
// carries a new history identity — it must re-run, classify fresh, and park
// again (one fresh row per identity; the parked old identity never returns).
func TestMonitorParkedGrowthReopens(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	src := writeParkComboFixture(t, watch, "combo.txt")

	p1 := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p1.waitStderr(t, "FAILED", 20*time.Second)
	time.Sleep(2 * time.Second)
	if code := p1.interrupt(t); code != 130 {
		t.Fatalf("session 1 exit = %d, want 130\nstderr:\n%s", code, p1.stderr.String())
	}

	// Growth: different content, still unparseable — a NEW identity.
	body, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, append(body, []byte("frank@example.com:growthish\n")...), 0o644); err != nil {
		t.Fatal(err)
	}

	p2 := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p2.waitStderr(t, "FAILED", 20*time.Second)
	time.Sleep(2 * time.Second)
	if code := p2.interrupt(t); code != 130 {
		t.Fatalf("session 2 exit = %d, want 130\nstderr:\n%s", code, p2.stderr.String())
	}
	out := p2.stderr.String()
	if n := len(parkRowRe.FindAllString(out, -1)); n != 1 {
		t.Fatalf("grown member must re-run and park with exactly 1 fresh row, got %d\nstderr:\n%s", n, out)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("grown member must be KEPT: %v", err)
	}
}
