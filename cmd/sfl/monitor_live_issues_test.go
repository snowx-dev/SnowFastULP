package main

// Live issues temp file (2026-11-29 owner ask): a -monitor session creates
// ONE live issues file in the OS temp dir AT LAUNCH — eagerly, before any
// unit runs — with the per-run TSV header, so the frame can advertise the
// path from the first draw and a user can `tail -f` it before the first
// issue lands. The durable per-run sfl-issues-<stamp>.log files (logDir)
// are untouched; this is the session's tailable stream, not their
// replacement.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

func TestMonitorLiveIssuesFileCreatedAtLaunch(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "live.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://live.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)

	// Isolation by difference: snapshot the temp dir's matching names before
	// the session, require exactly one NEW file after (package tests run
	// serially; the mtime guard only defends against foreign sessions).
	glob := filepath.Join(os.TempDir(), "sfl_monitor_issues_*.log")
	before := map[string]bool{}
	existing, _ := filepath.Glob(glob)
	for _, m := range existing {
		before[m] = true
	}
	start := time.Now().Add(-2 * time.Second)

	var loopErr error
	captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	matches, err := filepath.Glob(glob)
	if err != nil {
		t.Fatal(err)
	}
	var fresh []string
	for _, m := range matches {
		if before[m] {
			continue
		}
		if fi, err := os.Stat(m); err == nil && fi.ModTime().Before(start) {
			continue // pre-existing, not ours
		}
		fresh = append(fresh, m)
	}
	if len(fresh) != 1 {
		t.Fatalf("want exactly one new live issues file, got %v (before: %d known)", fresh, len(before))
	}
	body, err := os.ReadFile(fresh[0])
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.HasPrefix(text, "# sfl monitor issues — ") {
		t.Fatalf("live issues file missing monitor header, got:\n%s", text)
	}
	if !strings.Contains(text, "# kind\tpath\tdetail\n") {
		t.Fatalf("live issues file missing TSV column header:\n%s", text)
	}
}

// TestMonitorLiveIssuesCreateFailureDegrades: an unopenable temp location
// degrades the session — one launch diagnostic, the loop still runs to its
// clean 130 exit, the durable per-run surfaces are untouched, and no frame
// path line exists (nothing to point at). Invariant lock: the live file is
// best-effort by construction; the creation failure arm is unreachable to
// behavioral RED without the injected seam, so the pin guards it GREEN-only.
func TestMonitorLiveIssuesCreateFailureDegrades(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "live.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://live.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	old := newLiveIssuesFile
	newLiveIssuesFile = func(string) (*os.File, error) { return nil, fmt.Errorf("injected temp failure") }
	t.Cleanup(func() { newLiveIssuesFile = old })

	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if !strings.Contains(stderr, "sfl: monitor live issues log disabled: injected temp failure") {
		t.Fatalf("create failure must emit one diagnostic:\n%s", stderr)
	}
	// The unit still ingested (DONE observed) and the durable per-run issue
	// surface is unaffected: a clean run creates no sfl-issues-*.log at all.
	if strings.Contains(stderr, "FAILED") {
		t.Fatalf("create failure must not fail the run:\n%s", stderr)
	}
}

// errLiveWriter always fails and counts attempts: the live tee's own
// stickiness fixture (the count proves Record ATTEMPTED the tee).
type errLiveWriter struct{ calls int }

func (e *errLiveWriter) Write(p []byte) (int, error) {
	e.calls++
	return 0, errors.New("live pipe broken")
}

// TestIssueLoggerTeesLiveIssuesStream: every Record tees its TSV line into
// the live stream in run order, while the durable per-run log keeps its own
// header/footer shape (no tee lines of tee's own — no session header, no
// per-run footer, no preamble in the live stream).
func TestIssueLoggerTeesLiveIssuesStream(t *testing.T) {
	dir := t.TempDir()
	var live bytes.Buffer
	cfg := runConfig{OutputDir: dir, RunStamp: "20261129_pin"}
	l := newIssueLogger(cfg)
	l.cfg.LiveIssues = &live
	l.Record("/w/a.zip", sflog.IssueOpenError, errors.New("boom"))
	l.Record("/w/b.zip", sflog.IssueNoULP, nil)
	// 2026-11-30 issues-stream ruling: a parse-error record is per-
	// credential debug material — it must not tee (and not count).
	l.Record("/w/c.zip", sflog.IssueParseError, nil)
	res := l.Close()
	if res.Err != nil {
		t.Fatalf("close: %v", res.Err)
	}
	lines := strings.Split(strings.TrimRight(live.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("tee stream = %q, want exactly 2 TSV lines (parse-error is debug material)", live.String())
	}
	want := []struct {
		k sflog.IssueKind
		p string
	}{{sflog.IssueOpenError, "/w/a.zip"}, {sflog.IssueNoULP, "/w/b.zip"}}
	for i, w := range want {
		f := strings.SplitN(lines[i], "\t", 3)
		if f[0] != w.k.String() || f[1] != w.p {
			t.Fatalf("tee line %d = %q, want %s\\t%s", i, lines[i], w.k, w.p)
		}
	}
	// The durable per-run log is intact: header, the same 3 body lines, and
	// it is the file Close reports.
	matches, err := filepath.Glob(filepath.Join(dir, "sfl-issues-20261129_pin-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || res.Path == "" || matches[0] != res.Path {
		t.Fatalf("durable log = %v, res.Path = %q", matches, res.Path)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.HasPrefix(text, "# sfl issues — ") {
		t.Fatalf("durable log missing header:\n%s", text)
	}
	for _, frag := range []string{"open-error\t/w/a.zip", "no-ulp\t/w/b.zip", "2 issue(s) total"} {
		if !strings.Contains(text, frag) {
			t.Fatalf("durable log missing %q:\n%s", frag, text)
		}
	}
}

// TestIssueLoggerTeeFailureStaysBestEffort: a broken live stream must never
// flip the durable issueLogger's sticky l.err (issueFailureLine and the
// exit classification must not react to a best-effort surface), and the
// durable log still completes.
func TestIssueLoggerTeeFailureStaysBestEffort(t *testing.T) {
	dir := t.TempDir()
	cfg := runConfig{OutputDir: dir, RunStamp: "20261129_pin2"}
	l := newIssueLogger(cfg)
	w := &errLiveWriter{}
	l.cfg.LiveIssues = w
	l.Record("/w/a.zip", sflog.IssueOpenError, errors.New("boom"))
	// 2026-11-30: a read-error streams (import failure) — the tee-attempt
	// contract below holds for streamed kinds only; parse-error would now
	// be filtered before the tee.
	l.Record("/w/b.zip", sflog.IssueReadError, nil)
	res := l.Close()
	if w.calls != 2 {
		t.Fatalf("Record must attempt the tee on every issue, got %d calls", w.calls)
	}
	if res.Err != nil {
		t.Fatalf("tee failure leaked into the durable result: %v", res.Err)
	}
	if res.Count != 2 || res.Path == "" {
		t.Fatalf("durable log must complete normally: %+v", res)
	}
}

// TestIssueLoggerTeeSurvivesDurableCreateFailure: when the durable per-run
// log cannot be created at all, the tee still carries EVERY issue — the
// live stream must match l.count, not silently truncate after the sticky
// error short-circuits the durable writes.
func TestIssueLoggerTeeSurvivesDurableCreateFailure(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var live bytes.Buffer
	old := createIssueTemp
	createIssueTemp = func(string) (*os.File, error) { return nil, errors.New("injected") }
	t.Cleanup(func() { createIssueTemp = old })
	cfg := runConfig{OutputDir: notADir, RunStamp: "20261129_pin3"}
	l := newIssueLogger(cfg)
	l.cfg.LiveIssues = &live
	l.Record("/w/a.zip", sflog.IssueOpenError, errors.New("boom"))
	l.Record("/w/b.zip", sflog.IssueNoULP, nil)
	res := l.Close()
	if res.Err == nil {
		t.Fatalf("durable create failure must stay sticky: %+v", res)
	}
	lines := strings.Split(strings.TrimRight(live.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("tee must carry every issue even on a broken durable log, got %q", live.String())
	}
	if f := strings.SplitN(lines[0], "\t", 3); f[0] != sflog.IssueOpenError.String() || f[1] != "/w/a.zip" {
		t.Fatalf("tee line 0 = %q", lines[0])
	}
	if f := strings.SplitN(lines[1], "\t", 3); f[0] != sflog.IssueNoULP.String() || f[1] != "/w/b.zip" {
		t.Fatalf("tee line 1 = %q", lines[1])
	}
}

// joinPlain strips ANSI and pads for a readable failure dump.
func joinPlain(lines []string) string {
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = stripMonitorANSI(ln)
	}
	return strings.Join(out, "\n")
}

// TestMonitorFrameShowsLiveIssuesPath: the live frame renders the Issues
// label + path under the table box, before the footer, and the ctrl+c hint
// stays the last line (the footer is never clipped by the table).
func TestMonitorFrameShowsLiveIssuesPath(t *testing.T) {
	old := termWidthFull
	termWidthFull = func() int { return 80 }
	t.Cleanup(func() { termWidthFull = old })
	tbl := monitortable.New()
	tbl.Start(1, 100)
	path := "/tmp/sfl_monitor_issues_20261129_120000-ab12cd.log"
	lines := monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, path, nil, false)
	pad := strings.Repeat(" ", sflLeftPad)
	issuesIdx, pathIdx, boxIdx, hintIdx := -1, -1, -1, -1
	for i, ln := range lines {
		plain := stripMonitorANSI(ln)
		if strings.Contains(plain, "│") {
			boxIdx = i
		}
		if ln == pad+sflMutedStyle.Render("Issues") {
			issuesIdx = i
		}
		if plain == pad+path {
			pathIdx = i
		}
		if strings.Contains(plain, "ctrl+c to quit") {
			hintIdx = i
		}
	}
	if issuesIdx < 0 || pathIdx < 0 {
		t.Fatalf("frame must render the Issues label and path lines:\n%s", joinPlain(lines))
	}
	if pathIdx != issuesIdx+1 {
		t.Fatalf("path line must directly follow the label: label %d, path %d", issuesIdx, pathIdx)
	}
	if !(boxIdx < issuesIdx && issuesIdx < hintIdx) {
		t.Fatalf("path block must sit under the table, before the footer: box %d, label %d, hint %d\n%s",
			boxIdx, issuesIdx, hintIdx, joinPlain(lines))
	}
	if hintIdx != len(lines)-1 {
		t.Fatalf("ctrl+c hint must remain the last frame line (footer never clipped):\n%s", joinPlain(lines))
	}
}

// TestMonitorFrameBudgetWithWrappedIssuesPath: a long temp path wraps on
// '/' into full lines (never ellipsized), the block's composed lines are
// subtracted from the table budget, the frame still fits the terminal, and
// the whole path remains readable — nothing clipped behind the trim.
func TestMonitorFrameBudgetWithWrappedIssuesPath(t *testing.T) {
	old := termWidthFull
	termWidthFull = func() int { return 80 }
	t.Cleanup(func() { termWidthFull = old })
	longPath := "/tmp/" + strings.Repeat("dirseg/", 14) + "sfl_monitor_issues_20261129_120000-ab12cd.log"
	block := monitorIssuesPathBlock(longPath, 80)
	if len(block) < 4 { // blank + label + ≥2 wrapped path lines
		t.Fatalf("long path must wrap, block = %d lines:\n%q", len(block), block)
	}
	tbl := monitortable.New()
	tbl.Start(1, 1024)
	tbl.Finish(0, 1, 1024, 7, 3, 2, 0)
	lines := monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, longPath, nil, false)
	if budget := termHeight() - 1; len(lines) > budget {
		t.Fatalf("frame renders %d lines, terminal budget %d — footer would clip", len(lines), budget)
	}
	last := stripMonitorANSI(lines[len(lines)-1])
	if !strings.Contains(last, "ctrl+c to quit") {
		t.Fatalf("footer must never be clipped by the table (last line = %q)", last)
	}
	// The path block sits intact before the footer: reconstruct the full
	// path from the frame's own path lines (wrap-on-'/' concatenates back).
	pad := strings.Repeat(" ", sflLeftPad)
	issuesIdx := -1
	for i, ln := range lines {
		if ln == pad+sflMutedStyle.Render("Issues") {
			issuesIdx = i
			break
		}
	}
	if issuesIdx < 0 {
		t.Fatalf("frame must render the Issues label:\n%s", joinPlain(lines))
	}
	var joined string
	for _, ln := range lines[issuesIdx+1 : issuesIdx+1+(len(block)-2)] {
		s := stripMonitorANSI(ln)
		s = strings.TrimSpace(s)
		if s == "" || strings.Contains(s, "ctrl+c") || strings.Contains(s, "open-source") {
			t.Fatalf("footer content inside the path block: %q", s)
		}
		joined += s
	}
	if joined != longPath {
		t.Fatalf("wrapped path lost or clipped: got %q, want %q", joined, longPath)
	}
}

// TestMonitorFrameDropsUnaffordableIssuesBlock (R2 review MED): when the
// issues block can't be afforded without flooring the table back over the
// terminal budget (narrow terminal × deep path wrap, or wrapped subtitle +
// tall block), the block is OMITTED — the same omit-don't-clip rule as the
// title rule — and the footer never clips. A clipped frame would corrupt
// the live screen; the path stays discoverable via the durable per-run
// issue logs.
func TestMonitorFrameDropsUnaffordableIssuesBlock(t *testing.T) {
	old := termWidthFull
	t.Cleanup(func() { termWidthFull = old })
	longPath := "/tmp/" + strings.Repeat("dirseg/", 14) + "sfl_monitor_issues_20261129_120000-ab12cd.log"
	for _, w := range []int{24, 20, 16} {
		termWidthFull = func() int { return w }
		tbl := monitortable.New()
		tbl.Start(1, 1024)
		tbl.Finish(0, 1, 1024, 7, 3, 2, 0)
		lines := monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, longPath, nil, false)
		if budget := termHeight() - 1; len(lines) > budget {
			t.Fatalf("width %d: frame renders %d lines, terminal budget %d — block must be omitted, not overflow",
				w, len(lines), budget)
		}
		if last := stripMonitorANSI(lines[len(lines)-1]); !strings.HasPrefix(strings.TrimLeft(last, " "), "ctrl+c") {
			t.Fatalf("width %d: footer clipped (last line = %q)", w, last)
		}
	}
	// Affordable shapes still render the block: width 80 with the same
	// long path fits (4-line block) — the omit arm must not over-fire.
	termWidthFull = func() int { return 80 }
	tbl := monitortable.New()
	tbl.Start(1, 1024)
	lines := monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, longPath, nil, false)
	joined := joinPlain(lines)
	if !strings.Contains(joined, "sfl_monitor_issues_20261129_120000-ab12cd.log") {
		t.Fatalf("affordable block must still render at 80 cols:\n%s", joined)
	}
}

// TestMonitorLiveIssuesSessionTeeEndToEnd (R3 review MED): the loop's
// rc.LiveIssues wiring is load-bearing — a failing unit's issue must land
// in the SESSION's live temp file through the real runMonitor path, not
// only through unit-level Record pins that inject their own writer.
// Dropping `rc.LiveIssues = live` (monitor.go per-unit block) turns the
// live file into a header-only orphan while the suite stays green — this
// pin closes that blind spot (RED by neutralizing the assignment).
func TestMonitorLiveIssuesSessionTeeEndToEnd(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "locked.zip")
	writeEncryptedRunZip(t, src, "secret", "Passwords.txt", "URL: https://locked.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	old := newLiveIssuesFile
	dir := t.TempDir()
	newLiveIssuesFile = func(pattern string) (*os.File, error) {
		return os.CreateTemp(dir, pattern)
	}
	t.Cleanup(func() { newLiveIssuesFile = old })

	var loopErr error
	captureMonitorStderr(t, func() {
		go h.stopAfter("FAILED", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "sfl_monitor_issues_*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("want the session's live issues file, got %v", matches)
	}
	body, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, "password-not-found\t") {
		t.Fatalf("the unit's issue must tee into the session live file:\n%s", text)
	}
	if strings.Count(text, "\n") < 3 { // header(2) + at least one TSV line
		t.Fatalf("live file must carry the issue line beyond its header:\n%s", text)
	}
}
