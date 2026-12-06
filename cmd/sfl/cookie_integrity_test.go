package main

// R3 lane-C pins: every cookie surface reconciled against the ARTIFACTS on
// real-corpus fixture slices (read-only extractions from the fullz packs,
// re-archived natively: python-zipfile zip / rar slices). Fixtures live in
// /tmp/cookie-r3c/fixtures — hand-counted ground truth BEFORE any run; the
// pins assert those exact numbers json-PARSED, never by substring. The
// fixture archives carry real stolen credentials, so they stay OUT of the
// repo: a missing slice skips its pin.
//
// Hand-count ground truth (filter: google.com + absentdomain.invalid):
//
//	phantom  (@DemoCloudzip zip, victim-at-root):  2 cookie members read,
//	  36 rows, 8 matched, 1 matched victim (sysinfo-bearing), 0 dups,
//	  +1 deliberate over-cap member (33 MiB zeros → 1 IssueCookieCopy).
//	logs16   (Logs_16 November.rar, wrapper-first): 5 members read,
//	  78 rows, 9 matched (all in victim DZ), 1 matched victim — but DZ's
//	  information.txt parses NO sysinfo keys → victims.txt absent.
//	pegasus  (Pegasus Cloud.rar, wrapper + real shape): 11 members read
//	  (7 real + 4 byte-identical Browsers/ copies deduped), 189 rows,
//	  9 matched, 3 matched victims, all sysinfo parse.

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// cookieIntegrityWant is one arm's hand-counted ground truth. membersRead
// counts every cookie-class member READ (byte-identical dedup copies
// included — the sink bumps files per read); parsedMembers/failMembers split
// the debug cookie lines.
type cookieIntegrityWant struct {
	files, entries, victims int // summary cookies block / recap / live
	cookieRows              int // sfl_<stamp>_cookies.txt rows
	victimsRows             int // sfl_<stamp>_victims.txt rows (0 = file absent)
	sysinfoParsed           int // debug `sysinfo …: parsed` lines
	sysinfoUnparsed         int // debug `sysinfo …: unparseable` lines
	memberLines             int // debug `cookie …:` lines total
	memberRowsSum           int // Σ parsed rows over cookie lines
	issueCopies             int // issues-log cookie-copy rows == debug fail lines
	// Exit classification: 0 = clean (run returns nil); 3 = Partial — the
	// arm's IssueCookieCopy marks the source HadIssue (generic issue
	// counting), sidecars STILL written (locked contract).
	exitCode int
}

const cookieIntegrityFixtureDir = "/tmp/cookie-r3c/fixtures"

// skipWithoutCookieFixture guards the real-corpus slice: absent → skip, the
// archive never enters the repo (real credentials inside).
func skipWithoutCookieFixture(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(cookieIntegrityFixtureDir, name)
	if _, err := os.Stat(p); err != nil {
		t.Skipf("lane fixture slice missing (%s): re-extract into /tmp/cookie-r3c/fixtures", p)
	}
	return p
}

// freshHistoryDir satisfies the lane isolation rule: a fresh history DB per
// arm, always under the lane dir — never the user's store.
func freshHistoryDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp/cookie-r3c/history", "arm-")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

var (
	// Debug lines carry a leading HH:MM:SS.mmm timestamp stamp.
	reCookieLine   = regexp.MustCompile(`^\d{2}:\d{2}:\d{2}\.\d{3} cookie (.+): (\d+) row\(s\), (\d+) matched$`)
	reCookieFailed = regexp.MustCompile(`^\d{2}:\d{2}:\d{2}\.\d{3} cookie (.+): read failed: `)
	reSysinfoOK    = regexp.MustCompile(`^\d{2}:\d{2}:\d{2}\.\d{3} sysinfo .+: parsed$`)
	reSysinfoBad   = regexp.MustCompile(`^\d{2}:\d{2}:\d{2}\.\d{3} sysinfo .+: unparseable$`)
)

// cookieDebugCounts tallies the -debug log's bounded cookie member events.
type cookieDebugCounts struct {
	memberLines, failLines, sysParsed, sysUnparsed, rowsSum, matchSum int
}

func countCookieDebugLines(t *testing.T, dir string) cookieDebugCounts {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(dir, "sfl_debug_"+cookieStamp+"-*.log"))
	if len(matches) != 1 {
		t.Fatalf("want exactly one debug log in %s, got %v", dir, matches)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var c cookieDebugCounts
	for _, ln := range strings.Split(string(data), "\n") {
		switch {
		case reCookieLine.MatchString(ln):
			m := reCookieLine.FindStringSubmatch(ln)
			c.memberLines++
			n, _ := strconv.Atoi(m[2])
			k, _ := strconv.Atoi(m[3])
			c.rowsSum += n
			c.matchSum += k
		case reCookieFailed.MatchString(ln):
			c.memberLines++
			c.failLines++
		case reSysinfoOK.MatchString(ln):
			c.sysParsed++
		case reSysinfoBad.MatchString(ln):
			c.sysUnparsed++
		}
	}
	return c
}

// countCookieCopyIssues reads the run's issues log (cookie-copy rows only).
func countCookieCopyIssues(t *testing.T, dir string) int {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(dir, "sfl-issues-"+cookieStamp+"-*.log"))
	if len(matches) == 0 {
		return 0
	}
	if len(matches) != 1 {
		t.Fatalf("want at most one issues log in %s, got %v", dir, matches)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ln := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(ln, "cookie-copy\t") {
			n++
		}
	}
	return n
}

// cookieIntegrityStats reads the artifact pair for one arm.
func cookieIntegrityStats(t *testing.T, dir string, want cookieIntegrityWant) {
	t.Helper()
	ckPath := filepath.Join(dir, "sfl_"+cookieStamp+"_cookies.txt")
	data, err := os.ReadFile(ckPath)
	if err != nil {
		ents, _ := os.ReadDir(dir)
		names := make([]string, 0, len(ents))
		for _, e := range ents {
			names = append(names, e.Name())
		}
		t.Fatalf("cookies sidecar missing (%v); out dir holds: %s", err, strings.Join(names, ", "))
	}
	rows := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(rows) != want.cookieRows {
		t.Fatalf("cookies.txt rows = %d, want %d (hand count)", len(rows), want.cookieRows)
	}
	for _, ln := range rows {
		if n := len(strings.Split(ln, "\t")); n != 7 {
			t.Fatalf("cookie row has %d field(s), want 7: %q", n, ln)
		}
	}
	vicPath := filepath.Join(dir, "sfl_"+cookieStamp+"_victims.txt")
	vicData, err := os.ReadFile(vicPath)
	if want.victimsRows == 0 {
		if err == nil {
			t.Fatalf("victims.txt must be absent with 0 sysinfo-bearing matched victims, got:\n%s", vicData)
		}
		return
	}
	if err != nil {
		t.Fatalf("victims sidecar missing: %v", err)
	}
	vrows := strings.Split(strings.TrimRight(string(vicData), "\n"), "\n")
	if len(vrows) != want.victimsRows {
		t.Fatalf("victims.txt rows = %d, want %d (hand count)", len(vrows), want.victimsRows)
	}
	for _, ln := range vrows {
		if n := len(strings.Split(ln, "\t")); n != 6 {
			t.Fatalf("victims row has %d field(s), want 6 (matched-domain set is the 6th): %q", n, ln)
		}
	}
}

// runCookieIntegrityArm drives one fixture through run() with every lane
// isolation enabled and returns (stderr recap, jsonl snaps, live counters).
func runCookieIntegrityArm(t *testing.T, fixture, filterBody string, exitCode int) (string, []map[string]any, string, *sflog.Progress) {
	t.Helper()
	dir := t.TempDir()
	fixturePath := skipWithoutCookieFixture(t, fixture)
	filter := writeCookieFilterFile(t, dir, filterBody)
	cfg := cookieRunConfig(t, dir, fixturePath, filter)
	cfg.Debug = true
	cfg.History = true
	cfg.HistoryPath = freshHistoryDir(t)
	cfg.JSONOut = filepath.Join(dir, "stats.jsonl")
	cfg.JSONEvery = time.Millisecond
	prog := sflog.NewProgress()
	cfg.Progress = prog
	var runErr error
	stderr := captureMonitorStderr(t, func() { runErr = run(cfg) })
	switch exitCode {
	case 0:
		if runErr != nil {
			t.Fatalf("run: %v", runErr)
		}
	case 3:
		oe, ok := runErr.(*runOutcome)
		if !ok || oe.code != exitcode.Partial {
			t.Fatalf("run err = %v (%T), want Partial(3) outcome", runErr, runErr)
		}
	default:
		t.Fatalf("unsupported exitCode %d", exitCode)
	}
	return filepath.Join(dir, "out"), readJSONL(t, cfg.JSONOut), stderr, prog
}

// assertCookieSummaryBlock: the parsed summary cookies block equals the hand
// count; every update tick's live cookies block never exceeds it; the done
// line's live block equals it.
func assertCookieSummaryBlock(t *testing.T, snaps []map[string]any, want cookieIntegrityWant) {
	t.Helper()
	if len(snaps) < 2 {
		t.Fatalf("json stream too short: %d line(s)", len(snaps))
	}
	last := snaps[len(snaps)-1]
	if last["event"] != "summary" {
		t.Fatalf("last event = %v, want summary", last["event"])
	}
	sum, ok := last["summary"].(map[string]any)
	if !ok {
		t.Fatalf("summary block missing: %v", last)
	}
	ck, ok := sum["cookies"].(map[string]any)
	if !ok {
		t.Fatalf("summary cookies block missing: %v", sum)
	}
	if ck["enabled"] != true {
		t.Fatalf("cookies[enabled] = %v, want true", ck["enabled"])
	}
	for k, w := range map[string]int{"files": want.files, "entries": want.entries, "victims": want.victims} {
		if w == 0 {
			// omitempty: a zero count must be ABSENT from the block.
			if _, ok := ck[k]; ok {
				t.Fatalf("summary cookies[%q] = %v, want omitted (zero)", k, ck[k])
			}
			continue
		}
		if got := int(toF(t, ck, k)); got != w {
			t.Fatalf("summary cookies[%q] = %v, want %d (hand count)", k, ck[k], w)
		}
	}
	// Live surfaces: update ticks never exceed the final summary; the done
	// snapshot equals it. Zero ticks are legal (fast run), never fabricated.
	var lastLive map[string]any
	for _, s := range snaps {
		ev, _ := s["event"].(string)
		if ev != "update" && ev != "done" {
			continue
		}
		live, ok := s["cookies"].(map[string]any)
		if !ok {
			continue
		}
		for k, w := range map[string]int{"entries": want.entries, "victims": want.victims, "files": want.files} {
			f, ok := live[k].(float64)
			if !ok {
				// omitempty: absent = 0. On a mid-run tick a counter can
				// legitimately still be 0 (its final value is nonzero) —
				// 0 cannot exceed the summary; the done line's equality
				// check below is the strict final-value assertion.
				continue
			}
			if got := int(f); got > w {
				t.Fatalf("%s tick live cookies[%q] = %d exceeds summary %d", ev, k, got, w)
			}
		}
		if ev == "done" {
			lastLive = live
		}
	}
	if lastLive != nil {
		for k, w := range map[string]int{"files": want.files, "entries": want.entries, "victims": want.victims} {
			if w == 0 {
				if _, ok := lastLive[k]; ok {
					t.Fatalf("done live cookies[%q] = %v, want omitted (zero)", k, lastLive[k])
				}
				continue
			}
			if got := int(toF(t, lastLive, k)); got != w {
				t.Fatalf("done live cookies[%q] = %v, want %d (== summary)", k, lastLive[k], w)
			}
		}
	}
}

func toF(t *testing.T, m map[string]any, k string) float64 {
	t.Helper()
	f, ok := m[k].(float64)
	if !ok {
		t.Fatalf("cookies[%q] missing/not numeric: %v", k, m)
	}
	return f
}

// assertCookieRecapAndLive: the recap Cookies row == summary == hand count,
// and the live counters equal the same numbers.
func assertCookieRecapAndLive(t *testing.T, stderr string, prog *sflog.Progress, want cookieIntegrityWant) {
	t.Helper()
	entries, victims, found := parseRecapCookiesRow(t, stderr)
	if !found {
		t.Fatalf("recap missing the Cookies row:\n%s", stderr)
	}
	if entries != want.entries || victims != want.victims {
		t.Fatalf("recap row (%d matched · %d victims) != hand count (%d · %d)", entries, victims, want.entries, want.victims)
	}
	if int(prog.CookieFiles()) != want.files || int(prog.CookieEntries()) != want.entries || int(prog.CookieVictims()) != want.victims {
		t.Fatalf("live counters (files=%d entries=%d victims=%d) != hand count (%d · %d · %d)",
			prog.CookieFiles(), prog.CookieEntries(), prog.CookieVictims(), want.files, want.entries, want.victims)
	}
}

// assertCookieDebugReconciles: bounded member lines, failure lines ==
// IssueCookieCopy rows, and the lines' M sums == the artifact rows.
func assertCookieDebugReconciles(t *testing.T, outDir string, want cookieIntegrityWant) {
	t.Helper()
	c := countCookieDebugLines(t, outDir)
	if c.memberLines != want.memberLines {
		t.Fatalf("debug cookie member lines = %d, want %d (members read, bounded)", c.memberLines, want.memberLines)
	}
	if c.sysParsed != want.sysinfoParsed || c.sysUnparsed != want.sysinfoUnparsed {
		t.Fatalf("debug sysinfo lines parsed/unparsed = %d/%d, want %d/%d",
			c.sysParsed, c.sysUnparsed, want.sysinfoParsed, want.sysinfoUnparsed)
	}
	// 2026-11-30 issues-stream ruling: cookie-copy failures on ARCHIVE
	// MEMBERS are nested-member noise — debug material, never a streamed
	// row. The kind still fires (the debug fail lines below reconcile with
	// want.issueCopies); the issues log carries none of them.
	if got := countCookieCopyIssues(t, outDir); got != 0 {
		t.Fatalf("issues-log cookie-copy rows = %d, want 0 (member copy failures are debug material)", got)
	}
	if c.failLines != want.issueCopies {
		t.Fatalf("debug read-failed lines = %d, want %d (== IssueCookieCopy count)", c.failLines, want.issueCopies)
	}
	if c.matchSum != want.cookieRows {
		t.Fatalf("debug Σ matched = %d, want %d (== cookies.txt rows)", c.matchSum, want.cookieRows)
	}
	if c.rowsSum != want.memberRowsSum {
		t.Fatalf("debug Σ rows parsed = %d, want %d (hand count)", c.rowsSum, want.memberRowsSum)
	}
}

// DemoCloudzip zip arm: victim-at-root ([BR]K4BBWNYN…, clean root
// passwords.txt), 4 cookie members + information.txt, plus ONE deliberate
// over-cap cookie member (33 MiB zeros → read failed → isolated
// IssueCookieCopy). The issue marks the source HadIssue → exit 3 (generic
// issue classification); sidecars are STILL written.
func TestCookieIntegrityPhantomZip(t *testing.T) {
	want := cookieIntegrityWant{
		files: 4, entries: 99, victims: 1,
		cookieRows: 99, victimsRows: 1,
		sysinfoParsed: 1,
		memberLines:   5, memberRowsSum: 2135,
		issueCopies: 1, exitCode: exitcode.Partial,
	}
	out, snaps, stderr, prog := runCookieIntegrityArm(t, "phantom.zip", "google.com\nabsentdomain.invalid\n", want.exitCode)
	assertCookieSummaryBlock(t, snaps, want)
	assertCookieRecapAndLive(t, stderr, prog, want)
	cookieIntegrityStats(t, out, want)
	assertCookieDebugReconciles(t, out, want)
}

// Logs_16 November rar arm: wrapper-first multi-victim (3 machines). 9
// matched rows all sit in victim DZ — whose information.txt parses no
// sysinfo keys — so the recap shows 1 victim while victims.txt is ABSENT
// (matched ∩ sysinfo-parsed = 0): the two surfaces must not be conflated.
func TestCookieIntegrityLogs16Rar(t *testing.T) {
	want := cookieIntegrityWant{
		files: 5, entries: 9, victims: 1,
		cookieRows: 9, victimsRows: 0,
		sysinfoParsed: 2, sysinfoUnparsed: 1,
		memberLines: 5, memberRowsSum: 78,
		issueCopies: 0, exitCode: 0,
	}
	out, snaps, stderr, prog := runCookieIntegrityArm(t, "logs16.rar", "google.com\nabsentdomain.invalid\n", want.exitCode)
	assertCookieSummaryBlock(t, snaps, want)
	assertCookieRecapAndLive(t, stderr, prog, want)
	cookieIntegrityStats(t, out, want)
	assertCookieDebugReconciles(t, out, want)
}

// Pegasus Cloud rar arm: real wrapper shape, 3 victims, 11 cookie member
// reads (4 byte-identical Browsers/ copies dedup to `0 row(s), 0 matched`
// lines), 9 matched rows, 3 sysinfo-bearing matched victims → victims.txt
// carries 3 rows.
func TestCookieIntegrityPegasusRar(t *testing.T) {
	want := cookieIntegrityWant{
		files: 11, entries: 9, victims: 3,
		cookieRows: 9, victimsRows: 3,
		sysinfoParsed: 3,
		memberLines:   11, memberRowsSum: 189,
		issueCopies: 0, exitCode: 0,
	}
	out, snaps, stderr, prog := runCookieIntegrityArm(t, "pegasus.rar", "google.com\nabsentdomain.invalid\n", want.exitCode)
	assertCookieSummaryBlock(t, snaps, want)
	assertCookieRecapAndLive(t, stderr, prog, want)
	cookieIntegrityStats(t, out, want)
	assertCookieDebugReconciles(t, out, want)
}

// Zero-match arm (-cookies FILE = empty list): legal zero matches — no
// sidecar files, muted recap row (0 matched, no victims segment), summary
// block keeps enabled + the real read count with entries/victims omitted.
func TestCookieIntegrityZeroMatch(t *testing.T) {
	// phantom.zip carries the over-cap member, so the arm exits 3 like its
	// match arm (exit identical to the match arm); zero MATCH still holds.
	out, snaps, stderr, prog := runCookieIntegrityArm(t, "phantom.zip", "", exitcode.Partial)
	want := cookieIntegrityWant{files: 4, entries: 0, victims: 0}
	assertCookieSummaryBlock(t, snaps, want)
	entries, victims, found := parseRecapCookiesRow(t, stderr)
	if !found {
		t.Fatalf("zero-match recap must still render the muted Cookies row:\n%s", stderr)
	}
	if entries != 0 || victims != 0 {
		t.Fatalf("zero-match recap row = %d matched · %d victims, want 0/0", entries, victims)
	}
	if int(prog.CookieEntries()) != 0 || int(prog.CookieVictims()) != 0 || int(prog.CookieFiles()) != 4 {
		t.Fatalf("zero-match live counters = files=%d entries=%d victims=%d, want 4/0/0",
			prog.CookieFiles(), prog.CookieEntries(), prog.CookieVictims())
	}
	ckPath := filepath.Join(out, "sfl_"+cookieStamp+"_cookies.txt")
	if _, err := os.Stat(ckPath); err == nil {
		t.Fatal("zero-match arm must create NO sidecar files (lazy write)")
	}
	vicPath := filepath.Join(out, "sfl_"+cookieStamp+"_victims.txt")
	if _, err := os.Stat(vicPath); err == nil {
		t.Fatal("zero-match arm must create NO victims sidecar")
	}
	// JSON summary omits the zero counts (omitempty) but keeps enabled+files.
	last := snaps[len(snaps)-1]
	ck := last["summary"].(map[string]any)["cookies"].(map[string]any)
	if ck["enabled"] != true || toF(t, ck, "files") != 4 {
		t.Fatalf("zero-match cookies block = %v, want enabled+files=4", ck)
	}
	if _, ok := ck["entries"]; ok {
		t.Fatalf("zero-match block must omit entries: %v", ck)
	}
	if _, ok := ck["victims"]; ok {
		t.Fatalf("zero-match block must omit victims: %v", ck)
	}
}
