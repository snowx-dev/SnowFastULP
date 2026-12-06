package main

// Item-56 cookie-UX round pins (2026-12-01): coverage line, fold-up summary,
// victims.txt matched-domain column, feature-off hint. Report-surface only —
// the raw 7-column TSV section must stay untouched by all of it.

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// writeCookieUxFixtureZip: one credential member (clean exit) plus cookie
// rows across subdomain spellings and leading-dot hosts of TWO list entries,
// and one sysinfo member:
//
//	example.com  ← .example.com, accounts.example.com
//	claude.ai    ← .claude.ai, claude.ai (both host spellings fold to one)
func writeCookieUxFixtureZip(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	members := map[string]string{
		"victim/Passwords.txt": "URL: https://cred.example.com/login\nUSER: u\nPASS: p\n",
		"victim/Cookies/Chrome_Default.txt": "# Netscape HTTP Cookie File\n" +
			".example.com\tTRUE\t/\tFALSE\t1900000000\tSID\ts1\n" +
			"accounts.example.com\tTRUE\t/\tFALSE\t1900000001\tSID\ts2\n" +
			".claude.ai\tTRUE\t/\tFALSE\t1900000002\tSID\tc1\n" +
			"claude.ai\tTRUE\t/\tFALSE\t1900000003\tSID\tc2\n",
		"victim/System Information.txt": "IP: 1.2.3.4\nCountry: US\nHWID: HW-1\nDate: 2026-01-01\n",
	}
	for _, name := range []string{
		"victim/Passwords.txt",
		"victim/Cookies/Chrome_Default.txt",
		"victim/System Information.txt",
	} {
		entry, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(members[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// cookieUxRun runs one fixture through run() capturing stderr.
func cookieUxRun(t *testing.T, dir, zipPath, filterBody string) string {
	t.Helper()
	cfg := cookieRunConfig(t, dir, zipPath, "")
	if filterBody != "" {
		cfg.Cookies = writeCookieFilterFile(t, dir, filterBody)
	}
	var runErr error
	stderr := captureMonitorStderr(t, func() { runErr = run(cfg) })
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	return stderr
}

// Coverage line: one muted continuation under the Cookies row naming the
// silent entries; the leading-dot and bare hosts of claude.ai fold together.
func TestCookieCoverageLineRendersSilentNames(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieUxFixtureZip(t, zipPath)
	stderr := cookieUxRun(t, dir, zipPath, "example.com\nclaude.ai\nabsentdomain.invalid\n")
	plain := stripANSI(stderr)
	if !strings.Contains(plain, "domains hit 2/3 · 1 silent (absentdomain.invalid)") {
		t.Fatalf("recap missing the coverage line:\n%s", plain)
	}
	if !strings.Contains(plain, "4 matched cookies  ·  1 victim") {
		t.Fatalf("Cookies row wrong (want 4 rows folded to 2 entries):\n%s", plain)
	}
}

// Fold-up summary: subdomain spellings and leading-dot hosts roll up to the
// listed entry; the raw 7-column section stays verbatim.
func TestCookieFoldUpSummaryFile(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieUxFixtureZip(t, zipPath)
	cookieUxRun(t, dir, zipPath, "example.com\nclaude.ai\n")
	out := filepath.Join(dir, "out")
	raw, err := os.ReadFile(filepath.Join(out, "sfl_"+cookieStamp+"_cookies.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rawLines := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(rawLines) != 4 {
		t.Fatalf("raw section = %d row(s), want 4 (fold-up must not consume rows)", len(rawLines))
	}
	for _, ln := range rawLines {
		// Item 92: 12 columns, first 7 unchanged (append-only).
		if n := len(strings.Split(ln, "\t")); n != 12 {
			t.Fatalf("raw row has %d field(s), want 12: %q", n, ln)
		}
	}
	// The verbatim host spellings survive: both claude.ai forms stay rows.
	hosts := map[string]bool{}
	for _, ln := range rawLines {
		if f := strings.Split(ln, "\t"); len(f) == 12 { // item 92: 12 cols
			hosts[f[1]] = true
		}
	}
	if !hosts[".claude.ai"] || !hosts["claude.ai"] {
		t.Fatalf("raw section lost a verbatim host spelling:\n%s", raw)
	}
	dom, err := os.ReadFile(filepath.Join(out, "sfl_"+cookieStamp+"_cookie_domains.txt"))
	if err != nil {
		t.Fatalf("fold-up summary missing: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(dom), "\n"), "\n")
	// comment header + column header + 2 folded entries (2/2 tie → domain asc)
	want := []string{
		"claude.ai\t2\t1",
		"example.com\t2\t1",
	}
	if len(lines) != 4 || lines[2] != want[0] || lines[3] != want[1] {
		t.Fatalf("fold-up summary = %q, want header + %v", lines, want)
	}
}

// victims.txt gains the matched-domain set as a 6th column (folded entries).
func TestCookieVictimsDomainColumn(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieUxFixtureZip(t, zipPath)
	cookieUxRun(t, dir, zipPath, "example.com\nclaude.ai\n")
	vic, err := os.ReadFile(filepath.Join(dir, "out", "sfl_"+cookieStamp+"_victims.txt"))
	if err != nil {
		t.Fatal(err)
	}
	row := strings.Split(strings.TrimRight(string(vic), "\n"), "\n")[0]
	fields := strings.Split(row, "\t")
	if len(fields) != 6 {
		t.Fatalf("victims row has %d field(s), want 6: %q", len(fields), row)
	}
	if fields[5] != "claude.ai,example.com" {
		t.Fatalf("matched-domain set = %q, want \"claude.ai,example.com\"", fields[5])
	}
}

// cookieCoverage unit: first-entry semantics (the predicate's short-circuit
// arm) and leading-dot normalization.
func TestCookieCoverageHelper(t *testing.T) {
	f := sflog.NewCookieDomainFilter([]string{"a.com", "b.a.com", "gone.invalid"})
	rows := []sflog.CookieRow{
		{Domain: ".a.com"}, {Domain: "x.b.a.com"}, {Domain: "B.A.COM"},
	}
	hit, silent := cookieCoverage(f, rows)
	if strings.Join(hit, ",") != "a.com" {
		t.Fatalf("hit = %v, want [a.com] (first-entry folds the subdomain host)", hit)
	}
	if strings.Join(silent, ",") != "b.a.com,gone.invalid" {
		t.Fatalf("silent = %v, want [b.a.com gone.invalid]", silent)
	}
}

// Feature-off hint: a run that extracted data without -cookies says so once.
func TestCookieHintAbsentFilter(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieUxFixtureZip(t, zipPath)
	stderr := cookieUxRun(t, dir, zipPath, "")
	plain := stripANSI(stderr)
	if strings.Count(plain, "cookies: nothing exported") != 1 {
		t.Fatalf("hint wrong (exactly once):\n%s", plain)
	}
}

// Zero-match on a requested filter: the muted row plus the nothing-exported
// hint; no coverage line (nothing hit).
func TestCookieHintZeroMatch(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieUxFixtureZip(t, zipPath)
	stderr := cookieUxRun(t, dir, zipPath, "absentdomain.invalid\n")
	plain := stripANSI(stderr)
	if !strings.Contains(plain, "0 matched cookies") {
		t.Fatalf("zero-match Cookies row wrong:\n%s", plain)
	}
	if strings.Count(plain, "cookies: 0 matched — nothing exported") != 1 {
		t.Fatalf("zero-match hint wrong:\n%s", plain)
	}
	if strings.Contains(plain, "domains hit") {
		t.Fatalf("coverage line must not render with zero kept rows:\n%s", plain)
	}
	if strings.Contains(plain, "no -cookies filter") {
		t.Fatalf("absent-filter hint must not fire when -cookies is on:\n%s", plain)
	}
}

// A matching -cookies run renders NO hint lines.
func TestCookieHintQuietWhenActive(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieUxFixtureZip(t, zipPath)
	stderr := cookieUxRun(t, dir, zipPath, "example.com\n")
	plain := stripANSI(stderr)
	if strings.Contains(plain, "nothing exported") {
		t.Fatalf("hint must not fire on a matching run:\n%s", plain)
	}
}

// Session summary mirrors the recap: wording, coverage union across units,
// and the feature-off hint.
func TestCookieSessionSummaryCoverageAndHint(t *testing.T) {
	cookieRecapActive = true
	cookieFilter = sflog.NewCookieDomainFilter([]string{"example.com", "claude.ai", "gone.invalid"})
	defer func() {
		cookieRecapActive = false
		cookieFilter = nil
	}()
	totals := &monitorTotals{}
	totals.addRun("a.zip", 10, 2, 1, envStats{},
		cookieStats{entries: 3, victims: 1, hits: []string{"claude.ai"}})
	totals.addRun("b.zip", 1, 0, 0, envStats{},
		cookieStats{entries: 2, victims: 1, hits: []string{"example.com"}})
	lines := totals.summaryLines(95*time.Second, 80, 2, "", "")
	joined := stripANSI(strings.Join(lines, "\n"))
	if !strings.Contains(joined, "5 matched cookies") {
		t.Fatalf("session Cookies row wrong:\n%s", joined)
	}
	if !strings.Contains(joined, "domains hit 2/3 · 1 silent (gone.invalid)") {
		t.Fatalf("session coverage line wrong:\n%s", joined)
	}
	// Feature-off session: one hint line when unique data landed.
	cookieRecapActive = false
	off := &monitorTotals{}
	off.addRun("a.zip", 10, 2, 1, envStats{}, cookieStats{})
	offLines := off.summaryLines(95*time.Second, 80, 1, "", "")
	if strings.Count(stripANSI(strings.Join(offLines, "\n")),
		"cookies: nothing exported") != 1 {
		t.Fatalf("session hint wrong:\n%s", strings.Join(offLines, "\n"))
	}
}

// C1 (2026-12-01 reviewer fold): a dry-run recap box never renders the
// feature-off hint.
func TestCookieHintQuietInDryRun(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieUxFixtureZip(t, zipPath)
	cfg := cookieRunConfig(t, dir, zipPath, "")
	cfg.DryRun = true
	var runErr error
	stderr := captureMonitorStderr(t, func() { runErr = run(cfg) })
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	if strings.Contains(stripANSI(stderr), "nothing exported") {
		t.Fatalf("dry-run box must not render the hint:\n%s", stderr)
	}
}

// C3: under -monitor the per-unit recap boxes stay hint-free — the session
// summary owns the one line (otherwise -no-tui renders N+1).
func TestCookieHintPerUnitQuietUnderMonitor(t *testing.T) {
	watched := t.TempDir()
	writeCookieUxFixtureZip(t, filepath.Join(watched, "logs.zip"))
	h := newMonitorLoopHarness(t)
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 8*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if n := strings.Count(plain, "nothing exported"); n != 1 {
		t.Fatalf("hint lines = %d, want exactly 1 (session only, no per-unit):\n%s", n, plain)
	}
}

// D1: recap and victims.txt agree — two DIFFERENT machines sharing a folder
// base across two archives of one run count 1 in the recap and render 1
// victims.txt row (the item-3 property survives: it is the same base unit).
func TestCookieVictimCountAgreesWithSidecar(t *testing.T) {
	dir := t.TempDir()
	writeZip := func(name, sysinfo string) {
		t.Helper()
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		w := zip.NewWriter(f)
		for _, m := range []struct{ name, body string }{
			{"v1/Cookies/Chrome_Default.txt", "# Netscape HTTP Cookie File\n.example.com\tTRUE\t/\tFALSE\t1900000000\tSID\ts\n"},
			{"v1/information.txt", sysinfo},
		} {
			entry, err := w.Create(m.name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write([]byte(m.body)); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	writeZip("pack1.zip", "IP: 1.2.3.4\nCountry: US\nHWID: HW-1\nDate: 2026-01-01\n")
	writeZip("pack2.zip", "IP: 5.6.7.8\nCountry: BR\nHWID: HW-2\nDate: 2026-01-02\n")
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	// The two sysinfo dumps carry IDENTICAL member paths (v1/information.txt
	// in both packs), so the per-base winner's last tie-break is the
	// source-qualified key — repeat to pin the pick as run-order-stable.
	for iter := 0; iter < 5; iter++ {
		cfg := cookieRunConfig(t, dir, dir, filter) // both packs, one run
		cfg.OutputDir = filepath.Join(dir, fmt.Sprintf("out%d", iter))
		var runErr error
		stderr := captureMonitorStderr(t, func() { runErr = run(cfg) })
		if runErr != nil {
			t.Fatalf("iter %d: %v", iter, runErr)
		}
		_, victims, found := parseRecapCookiesRow(t, stderr)
		if !found || victims != 1 {
			t.Fatalf("iter %d: recap victims = %d (found=%v), want 1 (recap counts bases):\n%s",
				iter, victims, found, stderr)
		}
		vic, err := os.ReadFile(filepath.Join(cfg.OutputDir, "sfl_"+cookieStamp+"_victims.txt"))
		if err != nil {
			t.Fatal(err)
		}
		rows := strings.Split(strings.TrimRight(string(vic), "\n"), "\n")
		if len(rows) != 1 {
			t.Fatalf("iter %d: victims.txt rows = %d, want 1 (sidecar renders the same base unit):\n%s",
				iter, len(rows), vic)
		}
		if fields := strings.Split(rows[0], "\t"); fields[0] != "v1" || fields[1] != "1.2.3.4" {
			t.Fatalf("iter %d: victims row = %q, want the deterministic per-base winner (v1, IP 1.2.3.4)", iter, rows[0])
		}
	}
}
