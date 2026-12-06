package main

// RED pins for the sfl `-cookies` surface (plan v2 UX/§8). Written against
// the untouched cmd surface: every pin below must fail before the -cookies
// implementation lands (flag/config validation, guard set, recap row,
// sidecar write path) and pass after.

import (
	"archive/zip"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

const cookieStamp = "20260626_210000"

// writeCookieFixtureZip builds a two-victim-archive fixture: one credential
// member (keeps the run's exit classification clean), two cookie members in
// both corpus shapes (component arm + Browsers arm), and one sysinfo member.
func writeCookieFixtureZip(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	members := map[string]string{
		"victim/Passwords.txt": "URL: https://cred.example.com/login\nUSER: u\nPASS: p\n",
		"victim/Cookies/Google Chrome_Default.txt": "# Netscape HTTP Cookie File\n" +
			".example.com\tTRUE\t/\tFALSE\t1900000000\tSID\ts3cret\n" +
			".example.com\tTRUE\t/\tFALSE\t1900000001\ttheme\tdark\n",
		"victim/Browsers/Firefox/Default/Cookies.txt": ".sub.example.com\tTRUE\t/\tFALSE\t1900000002\tTRACK\tt1\n",
		"victim/System Information.txt":               "IP: 1.2.3.4\nCountry: US\nHWID: HW-1\nDate: 2026-01-01\n",
	}
	// Deterministic entry order (sorted): the monitor all-skip pin re-drops
	// this fixture byte-identically so history fingerprints match.
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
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

func writeCookieFilterFile(t *testing.T, dir, body string) string {
	t.Helper()
	p := filepath.Join(dir, "domains.txt")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func cookieRunConfig(t *testing.T, dir, input, filter string) runConfig {
	t.Helper()
	return runConfig{
		Input: input, OutputDir: filepath.Join(dir, "out"), Cookies: filter,
		Workers: 1, NoTUI: true, NoUpdateCheck: true, RunStamp: cookieStamp,
	}
}

func cookieSidecarsIn(dir string) (int, []string) {
	matches, _ := filepath.Glob(filepath.Join(dir, "sfl_"+cookieStamp+"_cookies.txt"))
	victims, _ := filepath.Glob(filepath.Join(dir, "sfl_"+cookieStamp+"_victims.txt"))
	return len(matches) + len(victims), append(matches, victims...)
}

// The success-gated sidecar write: a committed classic run ships both files;
// the cookies TSV carries the pinned 7-column row schema.
func TestCookiesSidecarsWrittenOnCommittedPath(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n# comment\n\nsub.example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	n, paths := cookieSidecarsIn(filepath.Join(dir, "out"))
	if n != 2 {
		t.Fatalf("got %d sidecar file(s) %v, want both cookies+victims", n, paths)
	}
	// All three rows match (example.com suffix-matches sub.example.com, so
	// both member shapes contribute): 3 TSV rows, 7 fields each.
	got, err := os.ReadFile(filepath.Join(dir, "out", "sfl_"+cookieStamp+"_cookies.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(got), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("cookies TSV = %d row(s):\n%s", len(lines), got)
	}
	for _, ln := range lines {
		// Item 92: the raw cookies TSV is 12 columns — the first 7 are
		// byte-identical to the pre-item-92 shape (append-only prefix
		// compatibility); path/secure/httpOnly/host_only/capture append.
		if n := len(strings.Split(ln, "\t")); n != 12 {
			t.Fatalf("cookie row has %d field(s), want 12: %q", n, ln)
		}
	}
	if !strings.Contains(string(got), "example.com") || !strings.Contains(string(got), "s3cret") {
		t.Fatalf("cookies TSV missing matched domain/value:\n%s", got)
	}
	vic, err := os.ReadFile(filepath.Join(dir, "out", "sfl_"+cookieStamp+"_victims.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if first := strings.SplitN(string(vic), "\t", 2)[0]; first != "victim" {
		t.Fatalf("victims TSV first field = %q, want the victim dir name:\n%s", first, vic)
	}
}

// -odr (DryRun) is read-only by contract: cookie rows are parsed but NO
// sidecar file may land, not even empty ones.
func TestCookiesDryRunWritesNothing(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	lib := filepath.Join(dir, "library")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	cfg.OutputDir = ""
	cfg.LibraryDir = lib
	cfg.DryRun = true
	if err := run(cfg); err != nil {
		t.Fatalf("dry-run: %v", err)
	}
	if n, paths := cookieSidecarsIn(lib); n != 0 {
		t.Fatalf("dry-run wrote cookie sidecars: %v", paths)
	}
}

// Lazy both files: a filter that matches nothing ships neither sidecar.
func TestCookiesZeroMatchLazyBothFiles(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "nomatch.invalid\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	if n, paths := cookieSidecarsIn(filepath.Join(dir, "out")); n != 0 {
		t.Fatalf("zero-match run wrote sidecars: %v", paths)
	}
}

// An EMPTY domain file is legal: zero matches, clean run, no sidecars.
func TestCookiesEmptyDomainFileZeroMatches(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	if err := run(cfg); err != nil {
		t.Fatalf("empty filter must be a clean zero-match run, got: %v", err)
	}
	if n, paths := cookieSidecarsIn(filepath.Join(dir, "out")); n != 0 {
		t.Fatalf("empty-filter run wrote sidecars: %v", paths)
	}
}

// -json collision refusal: a -json target spelled as a (prospective) cookie
// sidecar path must be refused before the sink opens — the stream would
// truncate the end-of-run sidecar.
func TestCookiesJSONTargetRefusesCookiePaths(t *testing.T) {
	dir := t.TempDir()
	for _, kind := range []string{"cookies", "victims"} {
		cfg := runConfig{
			Input:     filepath.Join(dir, "in"),
			OutputDir: filepath.Join(dir, "out"),
			RunStamp:  cookieStamp,
			Cookies:   filepath.Join(dir, "domains.txt"),
			JSONOut:   filepath.Join(dir, "out", "sfl_"+cookieStamp+"_"+kind+".txt"),
		}
		err := validateJSONOutTarget(cfg)
		if err == nil {
			t.Fatalf("-json target %q must be refused (cookie %s sidecar collision)", cfg.JSONOut, kind)
		}
		var targetErr *jsonOutTargetError
		if !errors.As(err, &targetErr) {
			t.Fatalf("refusal must be a *jsonOutTargetError, got %T", err)
		}
	}
}

// Badge refusal: a -badge target naming the (prospective) cookie sidecar is
// refused — the badge write truncates its target at end of run.
func TestCookiesBadgeTargetRefusedCookieFile(t *testing.T) {
	dir := t.TempDir()
	for _, kind := range []string{"cookies", "victims"} {
		cfg := runConfig{
			Input:     filepath.Join(dir, "in"),
			OutputDir: filepath.Join(dir, "out"),
			RunStamp:  cookieStamp,
			Cookies:   filepath.Join(dir, "domains.txt"),
			Badge:     filepath.Join(dir, "out", "sfl_"+cookieStamp+"_"+kind+".txt"),
		}
		if err := validateBadgeTarget(cfg, cfg.RunStamp); err == nil {
			t.Fatalf("-badge target %q must be refused (cookie %s sidecar collision)", cfg.Badge, kind)
		}
	}
}

// Interrupted run ships nothing: a signal forced at finalize discards the
// uncommitted output and must leave no cookie sidecar behind.
func TestCookiesInterruptedRunShipsNothing(t *testing.T) {
	exitCode := restoreSignalSeams(t)
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	forced := false
	finalizeHook = func() { forced = true }
	signalForce = func() bool { return forced }
	if err := run(cfg); err != nil {
		t.Fatalf("interrupted run returned err=%v, want nil (exit code carries the outcome)", err)
	}
	if *exitCode != 130 {
		t.Fatalf("interrupted exit code = %d, want 130", *exitCode)
	}
	if n, paths := cookieSidecarsIn(filepath.Join(dir, "out")); n != 0 {
		t.Fatalf("interrupted run shipped cookie sidecars: %v", paths)
	}
}

// -del must never eat the sidecars: the run deletes its parsed source (the
// zip under the input root) while both cookie files survive in the output
// dir.
func TestCookiesDelSparesSidecars(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(input, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, input, filter)
	cfg.DeleteSources = true
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := os.Stat(zipPath); !os.IsNotExist(err) {
		t.Fatalf("parsed source must be deleted, stat err=%v", err)
	}
	if n, paths := cookieSidecarsIn(filepath.Join(dir, "out")); n != 2 {
		t.Fatalf("-del consumed cookie sidecars: n=%d paths=%v", n, paths)
	}
}

// -monitor per-unit exclusion: the unit's exact cookie sidecar paths must
// join cfg.Monitor.Outputs, so a restarted session never re-ingests prior
// cookie files.
func TestCookiesMonitorOutputsCarrySidecars(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	mon := &monitorRunResult{}
	cfg.Monitor = mon
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, kind := range []string{"cookies", "victims"} {
		want := filepath.Join(dir, "out", "sfl_"+cookieStamp+"_"+kind+".txt")
		found := false
		for _, p := range mon.Outputs {
			if p == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("Monitor.Outputs missing %s sidecar %q; got %v", kind, want, mon.Outputs)
		}
	}
}

// --- recap row ---

func cookieRecapStats() sflog.ExtractStats {
	return sflog.ExtractStats{
		Credentials: 10, CookieEntries: 12345, CookieVictims: 7, EnvCopied: 2,
	}
}

// Recap geometry: `Cookies  <N> matched · <M> victims` is ONE row, after
// Removed, before Envs, at the design width.
func TestCookiesRecapRowAfterRemovedBeforeEnvs(t *testing.T) {
	cookieRecapActive = true
	defer func() { cookieRecapActive = false }()
	rows := recapCountRows(cookieRecapStats(), 10, nil, nil)
	cookiesIdx, envsIdx := -1, -1
	for i, ln := range rows {
		if strings.Contains(ln, "Cookies") {
			cookiesIdx = i
		}
		if strings.Contains(ln, "Envs") {
			envsIdx = i
		}
	}
	if cookiesIdx == -1 {
		t.Fatalf("recap missing the Cookies row:\n%s", strings.Join(rows, "\n"))
	}
	if envsIdx == -1 || cookiesIdx > envsIdx {
		t.Fatalf("Cookies row must precede Envs:\n%s", strings.Join(rows, "\n"))
	}
	// Unique+Removed come before; the Cookies row carries both segments on
	// one line.
	joined := stripANSI(rows[cookiesIdx])
	if !strings.Contains(joined, "12,345 matched") || !strings.Contains(joined, "7 victims") {
		t.Fatalf("Cookies row shape = %q, want \"<N> matched · <M> victims\"", joined)
	}
	if strings.Count(strings.Join(rows, "\n"), "matched") != 1 {
		t.Fatalf("Cookies must render as a single row:\n%s", strings.Join(rows, "\n"))
	}
}

// Zero-match on a user-requested filter still renders, muted: `0 matched`,
// no victims segment.
func TestCookiesRecapRowZeroMatchMuted(t *testing.T) {
	cookieRecapActive = true
	defer func() { cookieRecapActive = false }()
	stats := sflog.ExtractStats{Credentials: 1}
	rows := recapCountRows(stats, 1, nil, nil)
	var cookiesRow string
	for _, ln := range rows {
		if strings.Contains(ln, "Cookies") {
			cookiesRow = ln
		}
	}
	if cookiesRow == "" {
		t.Fatalf("zero-match -cookies run must still render the row:\n%s", strings.Join(rows, "\n"))
	}
	stripped := stripANSI(cookiesRow)
	if !strings.Contains(stripped, "0 matched") {
		t.Fatalf("zero-match row = %q, want muted \"0 matched\"", stripped)
	}
	if strings.Contains(stripped, "0 victims") {
		t.Fatalf("zero-match row must not carry a victims segment: %q", stripped)
	}
}

// The row is activation-gated: no -cookies, no row — even when cookie
// counters are set (a stale-counter regression guard).
func TestCookiesRecapRowInactiveAbsent(t *testing.T) {
	stats := sflog.ExtractStats{Credentials: 1, CookieEntries: 5, CookieVictims: 2}
	rows := recapCountRows(stats, 1, nil, nil)
	for _, ln := range rows {
		if strings.Contains(ln, "Cookies") {
			t.Fatalf("row must render only when -cookies is active:\n%s", strings.Join(rows, "\n"))
		}
	}
}

// Single row at the design width: big counts must not stack the row.
func TestCookiesRecapRowAtDesignWidth(t *testing.T) {
	cookieRecapActive = true
	defer func() { cookieRecapActive = false }()
	const width = 80
	inner := boxInner(width)
	if inner != 66 {
		t.Fatalf("boxInner(%d) = %d, want 66 (test assumption)", width, inner)
	}
	stats := sflog.ExtractStats{Credentials: 999_999_999, CookieEntries: 999_999_999, CookieVictims: 99_999_999}
	rows := recapCountRows(stats, int64(stats.Emitted), nil, nil)
	for _, ln := range rows {
		if strings.Contains(ln, "Cookies") && len([]rune(stripANSI(ln))) > inner {
			t.Fatalf("Cookies row overflows the %d-cell inner width: %q", inner, stripANSI(ln))
		}
	}
	if strings.Count(strings.Join(rows, "\n"), "matched") != 1 {
		t.Fatalf("Cookies must not stack into multiple rows:\n%s", strings.Join(rows, "\n"))
	}
}

// --- fix-round pins -----------------------------------------------------------

// R2-F2: victims.txt rows are sorted by victim Name — identical input must
// ship identical row order run to run (the engine's victims map iterates in
// Go's randomized map order).
func TestCookiesVictimsRowsSortedByName(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	members := []struct{ name, body string }{
		{"victim/Passwords.txt", "URL: https://cred.example.com/login\nUSER: u\nPASS: p\n"},
	}
	names := []string{"v6", "v5", "v4", "v3", "v2", "v1"}
	for _, n := range names {
		members = append(members,
			struct{ name, body string }{n + "/System Information.txt", "IP: 1.2.3.4\nCountry: US\n"},
			struct{ name, body string }{n + "/Cookies/Chrome_Hit.txt", ".example.com	TRUE	/	FALSE	1900000000	SID	s3cret\n"})
	}
	for _, m := range members {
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
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "out", "sfl_"+cookieStamp+"_victims.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var firstFields []string
	for _, ln := range strings.Split(strings.TrimRight(string(got), "\n"), "\n") {
		firstFields = append(firstFields, strings.SplitN(ln, "\t", 2)[0])
	}
	sorted := append([]string(nil), firstFields...)
	sort.Strings(sorted)
	if strings.Join(firstFields, ",") != strings.Join(sorted, ",") {
		t.Fatalf("victims rows not sorted by name: %v", firstFields)
	}
	if len(firstFields) != len(names) {
		t.Fatalf("victims rows = %d, want %d", len(firstFields), len(names))
	}
}

// R2-F3: a victims-write failure must not orphan the cookies file — the run
// exits non-zero and NO cookie sidecar ships (the success-gate contract the
// write path itself documents).
func TestCookiesVictimsFailureRemovesCookiesFile(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-take every victims artifact name so CreateArtifactFile exhausts its
	// 1000-fallback loop: the victims create fails AFTER the cookies file was
	// already written.
	base := "sfl_" + cookieStamp + "_victims"
	for i := range 1000 {
		name := base + ".txt"
		if i > 0 {
			name = fmt.Sprintf("%s_%d.txt", base, i+1)
		}
		if err := os.Mkdir(filepath.Join(out, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := run(cfg); err == nil {
		t.Fatal("victims create failure must fail the run")
	}
	// The victims name dirs (this test's takeover) also match the victims
	// glob, so assert the cookies FILE specifically.
	cookiesPath := filepath.Join(out, "sfl_"+cookieStamp+"_cookies.txt")
	if _, err := os.Stat(cookiesPath); !os.IsNotExist(err) {
		t.Fatalf("orphaned cookies file after victims failure: %v", cookiesPath)
	}
}

// R2-F4: when CreateArtifactFile's `_2` fallback shifts the cookies sidecar
// (predicted name pre-taken), a -badge targeted at the ACTUAL shifted path
// must be skipped — the badge write would truncate the sidecar it targets.
// The pre-run guard only compares predicted names, so the post-write guard
// must compare actual paths.
func TestCookiesBadgeSkipsShiftedSidecarPath(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-take the predicted cookies name so the sidecar lands at _2.
	if _, err := os.Create(filepath.Join(out, "sfl_"+cookieStamp+"_cookies.txt")); err != nil {
		t.Fatal(err)
	}
	shifted := filepath.Join(out, "sfl_"+cookieStamp+"_cookies_2.txt")
	cfg.Badge = shifted
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	got, err := os.ReadFile(shifted)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || !strings.Contains(string(got), "example.com") {
		t.Fatalf("shifted cookies sidecar was truncated by the badge write:\n%q", got)
	}
}

// R3-F1: the victims segment pluralizes (1 victim, 2 victims).
func TestCookiesRecapVictimPlural(t *testing.T) {
	cookieRecapActive = true
	defer func() { cookieRecapActive = false }()
	stats := sflog.ExtractStats{Credentials: 1, CookieEntries: 3, CookieVictims: 1}
	rows := recapCountRows(stats, 1, nil, nil)
	var cookiesRow string
	for _, ln := range rows {
		if strings.Contains(ln, "Cookies") {
			cookiesRow = stripANSI(ln)
		}
	}
	if cookiesRow == "" {
		t.Fatalf("missing Cookies row:\n%s", strings.Join(rows, "\n"))
	}
	if !strings.Contains(cookiesRow, "1 victim") || strings.Contains(cookiesRow, "1 victims") {
		t.Fatalf("victim segment must pluralize: %q", cookiesRow)
	}
}

// --- flag/config argv validation (e2e, exit-code contract) ---

func TestCookiesFlagValidation(t *testing.T) {
	r := newExitRun(t)
	input := r.dir // exists; the flag errors precede any run
	cases := []struct {
		name string
		val  string
		code int
		want string
	}{
		{"empty value", "", 2, "requires a file path"},
		{"trailing separator", r.dir + "/", 2, "not a directory"},
		{"existing directory", r.dir, 2, "not a directory"},
		{"nonexistent file", filepath.Join(r.dir, "nope.txt"), 1, "cookies:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stderr, _, code := r.runSandboxed(t, "-cookies", tc.val, input)
			if code != tc.code {
				t.Fatalf("exit = %d, want %d\nstderr:\n%s", code, tc.code, stderr)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("stderr missing %q:\n%s", tc.want, stderr)
			}
		})
	}
}
