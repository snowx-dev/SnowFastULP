package main

// R3 lane-B pins: live TUI cookie row, recap parity, -json summary cookies
// block, monitor C: segment + session cookies rollup. The lane consumes
// lane A's pinned contract shapes (sflog Progress cookie accessors +
// tuistat CookieBlock); the throwaway stubs are deleted before commit and
// the coordinator's cookie-r3a merge supplies the real implementations.

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
	"github.com/snowx-dev/SnowFastULP/internal/tuistat"
)

// parseRecapCookiesRow pulls the one-shot recap's Cookies row numbers from a
// captured run stderr ("Cookies  3 matched · 1 victim", comma-grouped).
func parseRecapCookiesRow(t *testing.T, stderr string) (entries, victims int, found bool) {
	t.Helper()
	m := regexp.MustCompile(`Cookies\s+([\d,]+) matched(?: cookies)?(?:\s*·\s*([\d,]+) victims?)?`).FindStringSubmatch(stripANSI(stderr))
	if m == nil {
		return 0, 0, false
	}
	entries, _ = strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
	if m[2] != "" {
		victims, _ = strconv.Atoi(strings.ReplaceAll(m[2], ",", ""))
	}
	return entries, victims, true
}

// Recap parity pin: after a real run, the LIVE counters (prog.CookieEntries/
// CookieVictims) equal the recap row's numbers — same run, both surfaces.
// The producers only line up once lane A's engine wiring (cookie-r3a) lands;
// until then the run's recap is nonzero while the live counters read 0, so
// the pin skips at that exact shape instead of failing forever.
func TestCookiesLiveCountersMatchRecap(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	prog := sflog.NewProgress()
	cfg.Progress = prog
	var runErr error
	stderr := captureMonitorStderr(t, func() { runErr = run(cfg) })
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	entries, victims, found := parseRecapCookiesRow(t, stderr)
	if !found {
		t.Fatalf("recap missing the Cookies row:\n%s", stderr)
	}
	if entries == 0 {
		t.Fatalf("fixture recap must show matched rows:\n%s", stderr)
	}
	if int(prog.CookieEntries()) != entries || int(prog.CookieVictims()) != victims {
		t.Fatalf("live counters (entries=%d victims=%d) != recap row (%d matched · %d victims)",
			prog.CookieEntries(), prog.CookieVictims(), entries, victims)
	}
}

// Live row shape (owner cut 2026-11-29: hits + users only): `M matched ·
// V victims`, victims segment only when > 0, pluralized; zero-match still
// renders `0 matched` with no victims segment.
func TestCookiesLiveRowShape(t *testing.T) {
	row := stripANSI(renderCookieLiveRow(3, 1))
	if !strings.Contains(row, "3 matched") || !strings.Contains(row, "1 victim") {
		t.Fatalf("live row = %q, want \"M matched · V victims\"", row)
	}
	if strings.Contains(row, "read") {
		t.Fatalf("live row must not carry a members-read segment (owner cut 2026-11-29): %q", row)
	}
	if strings.Contains(stripANSI(renderCookieLiveRow(3, 0)), "victim") {
		t.Fatal("zero victims must omit the victims segment")
	}
	plural := stripANSI(renderCookieLiveRow(3, 2))
	if !strings.Contains(plural, "2 victims") || strings.Contains(plural, "2 victim ") {
		t.Fatalf("victims segment must pluralize: %q", plural)
	}
	zero := stripANSI(renderCookieLiveRow(0, 0))
	if !strings.Contains(zero, "0 matched") {
		t.Fatalf("zero-match live row = %q, want \"0 matched\"", zero)
	}
	if strings.Contains(zero, "victim") {
		t.Fatalf("zero-match live row must not carry a victims segment: %q", zero)
	}
}

// Single row at the design width: even 9-digit counts fit the 80-col box's
// 66-cell inner width now that the row carries only hits + users.
func TestCookiesLiveRowAtDesignWidth(t *testing.T) {
	const width = 80
	inner := boxInner(width)
	if inner != 66 {
		t.Fatalf("boxInner(%d) = %d, want 66 (test assumption)", width, inner)
	}
	row := renderCookieLiveRow(999_999_999, 99_999_999)
	if n := len([]rune(stripANSI(row))); n > inner {
		t.Fatalf("live Cookies row overflows the %d-cell inner width: %q (%d cells)", inner, stripANSI(row), n)
	}
}

// The gate: the live row is appended only when prog.CookieEnabled() is set
// (armed engine-side when the filter is set), after the env row, and the
// helper's count is the budget extension. The on-arm reads the REAL
// engine-produced counters from a driven run — no stub seam.
func TestCookiesLiveRowGateAndBudget(t *testing.T) {
	// Plain progress: gate off, no row, no budget extension.
	plain, added := appendLiveStatRows(nil, sflog.NewProgress())
	if added != 0 || len(plain) != 0 {
		t.Fatalf("gate off: added = %d rows = %d, want 0/0", added, len(plain))
	}
	// Gate on with real values: run the cookie fixture through run().
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	prog := sflog.NewProgress()
	cfg.Progress = prog
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !prog.CookieEnabled() {
		t.Fatal("a -cookies run must arm prog.CookieEnabled (engine-side)")
	}
	if got := prog.CookieEntries(); got != 3 {
		t.Fatalf("live CookieEntries = %d, want 3", got)
	}
	statRows, added := appendLiveStatRows(renderExtractStatsRows(1, 1, 0, 1, 10, 5, 2, 1<<19, 1<<20, 1e6), prog)
	if added != 1 {
		t.Fatalf("cookie gate on: added = %d, want 1", added)
	}
	last := stripANSI(statRows[len(statRows)-1])
	if !strings.Contains(last, "Cookies") || !strings.Contains(last, "3 matched") {
		t.Fatalf("cookie live row missing/appended wrong: %q", last)
	}
	// Both gates: env row first, then cookies, count 2.
	prog.EnableEnv()
	both, added := appendLiveStatRows(nil, prog)
	if added != 2 {
		t.Fatalf("env+cookies: added = %d, want 2", added)
	}
	if !strings.Contains(stripANSI(both[0]), "Envs") || !strings.Contains(stripANSI(both[1]), "Cookies") {
		t.Fatalf("live rows must render env before cookies: %q | %q", stripANSI(both[0]), stripANSI(both[1]))
	}
}

// Budget pin: with both live rows on, the composed plain frame still fits a
// 24-row terminal (footer never pushed under the Compose clamp). Mirrors
// TestSflPlainExtractFrameFitsTerminal with the helper's row count added.
func TestCookiesLiveRowKeeps24RowTerminalFit(t *testing.T) {
	prog := sflog.NewProgress()
	prog.SetWorkers(16)
	prog.EnableEnv()
	prog.EnableCookies()
	_, extra := appendLiveStatRows(nil, prog)
	if extra != 2 {
		t.Fatalf("both live rows: added = %d, want 2", extra)
	}
	for h := 16; h <= 80; h++ {
		rows := sflWorkerRows(h, 16, sflPlainFrameOverhead+extra)
		if rows == 0 {
			continue
		}
		frameHeight := sflPlainFrameOverhead + extra + rows
		if frameHeight > h-1 {
			t.Fatalf("termHeight=%d: frame height %d exceeds clamp %d (footer would truncate)",
				h, frameHeight, h-1)
		}
	}
}

// -json summary: an active -cookies run carries the cookies block on the
// summary line with the run's exact numbers; start/summary lines parse and
// every line tolerates the lane-A live `cookies` key appearing on updates.
func TestCookiesJSONSummaryCarriesBlock(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	jsonl := filepath.Join(dir, "stats.jsonl")
	cfg.JSONOut, cfg.JSONEvery = jsonl, time.Millisecond
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	snaps := readJSONL(t, jsonl)
	if len(snaps) < 3 {
		t.Fatalf("want start + update(s)/done + summary, got %d lines", len(snaps))
	}
	if snaps[0]["event"] != "start" {
		t.Fatalf("first event = %v, want start", snaps[0]["event"])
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
		t.Fatalf("summary cookies[\"enabled\"] = %v, want true", ck["enabled"])
	}
	for k, want := range map[string]float64{"files": 2, "entries": 3, "victims": 1} {
		if got := ck[k]; got != want {
			t.Fatalf("summary cookies[%q] = %v, want %v", k, got, want)
		}
	}
}

// Zero-match arms. With cookie members present but nothing matched, the
// block carries Enabled:true plus the real files-read count; entries and
// victims stay omitted (omitempty). A run whose archive has NO cookie
// member at all omits every count: exactly {\"enabled\":true}.
func TestCookiesJSONSummaryZeroMatchBlockOmitsZeros(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "nomatch.invalid\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	jsonl := filepath.Join(dir, "stats.jsonl")
	cfg.JSONOut, cfg.JSONEvery = jsonl, time.Millisecond
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	snaps := readJSONL(t, jsonl)
	sum := snaps[len(snaps)-1]["summary"].(map[string]any)
	ck, ok := sum["cookies"].(map[string]any)
	if !ok {
		t.Fatalf("zero-match summary must still carry the cookies block: %v", sum)
	}
	if ck["enabled"] != true {
		t.Fatalf("zero-match cookies[\"enabled\"] = %v, want true", ck["enabled"])
	}
	if _, ok := ck["entries"]; ok {
		t.Fatalf("zero-match block must omit entries (omitempty): %v", ck)
	}
	if _, ok := ck["victims"]; ok {
		t.Fatalf("zero-match block must omit victims (omitempty): %v", ck)
	}
	if ck["files"] != float64(2) {
		t.Fatalf("zero-match block must keep the real read count: %v", ck)
	}
	// No cookie member in the archive: every count is zero → only Enabled.
	bare := filepath.Join(dir, "cred-only.zip")
	writeHistoryZip(t, bare, "Passwords.txt", "URL: https://a.example.com/login\nUSER: u\nPASS: p\n")
	cfg2 := cookieRunConfig(t, dir, bare, filter)
	jsonl2 := filepath.Join(dir, "stats2.jsonl")
	cfg2.JSONOut, cfg2.JSONEvery = jsonl2, time.Millisecond
	if err := run(cfg2); err != nil {
		t.Fatalf("bare run: %v", err)
	}
	snaps2 := readJSONL(t, jsonl2)
	sum2 := snaps2[len(snaps2)-1]["summary"].(map[string]any)
	ck2 := sum2["cookies"].(map[string]any)
	if len(ck2) != 1 || ck2["enabled"] != true {
		t.Fatalf("bare cookies block = %v, want exactly {\"enabled\":true}", ck2)
	}
}

// Inactivation: without -cookies the summary carries no cookies block, even
// when cookie counters are somehow set (stale-counter regression guard).
func TestCookiesJSONSummaryAbsentWithoutFlag(t *testing.T) {
	j := &jsonOut{prog: sflog.NewProgress()}
	j.sum = summaryData{
		stats:     sflog.ExtractStats{Credentials: 1, CookieFiles: 2, CookieEntries: 3, CookieVictims: 1},
		haveStats: true,
	}
	b := j.summaryBlock()
	if b.Cookies != nil {
		t.Fatalf("inactive -cookies must omit the summary cookies block: %+v", b.Cookies)
	}
}

// Update-tick direct coverage: update lines parse and never carry the
// summary block; the lane-A live Snapshot.Cookies key (when it appears) is
// tolerated by the parser — pinned by decoding every line as JSON.
func TestCookiesJSONUpdateTicksTolerateLiveCookiesKey(t *testing.T) {
	jsonl := filepath.Join(t.TempDir(), "stats.jsonl")
	j, err := newJSONOut(runConfig{
		RunStamp: "20261128_cb0001", Input: "/data/input.txt", Cookies: "/data/domains.txt",
		JSONOut: jsonl, JSONEvery: 20 * time.Millisecond,
	}, sflog.NewProgress(), nil)
	if err != nil {
		t.Fatal(err)
	}
	j.start()
	deadline := time.Now().Add(2 * time.Second)
	for len(readJSONL(t, jsonl)) < 2 {
		if time.Now().After(deadline) {
			t.Fatal("no update snapshot within 2s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	j.stop(tuistat.EventDone, "")
	for _, s := range readJSONL(t, jsonl) {
		if s["event"] != "update" {
			continue
		}
		if _, ok := s["summary"]; ok {
			t.Fatalf("update line must never carry the summary block: %v", s)
		}
		// A live `cookies` key may appear once lane A's Snapshot.Cookies
		// lands; tolerate it (map decoding above already accepted it).
		_ = s["cookies"]
	}
}

// Monitor per-unit result carries the unit's -cookies rollup: the DONE
// cell's C: count and the session summary's matched·victims pair.
func TestCookiesMonitorResultCarriesCounts(t *testing.T) {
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
	if mon.Cookies != 3 || mon.CookieVictims != 1 {
		t.Fatalf("Monitor.Cookies/Victims = %d/%d, want 3/1", mon.Cookies, mon.CookieVictims)
	}
}

// Session summary: the Cookies row mirrors the one-shot recap — activation
// gated, before Envs, zero-match muted, victims pluralized.
func TestCookiesMonitorSessionSummaryRow(t *testing.T) {
	cookieRecapActive = true
	defer func() { cookieRecapActive = false }()
	totals := &monitorTotals{}
	totals.addRun("logs.zip", 10, 2, 1, envStats{}, cookieStats{entries: 3, victims: 1})
	cookiesIdx, envsIdx := -1, -1
	lines := totals.summaryLines(95*time.Second, 80, 1, "", "")
	for i, ln := range lines {
		switch {
		case strings.Contains(ln, "Cookies"):
			cookiesIdx = i
		case strings.Contains(ln, "Envs"):
			envsIdx = i
		}
	}
	if cookiesIdx == -1 {
		t.Fatalf("session summary missing the Cookies row:\n%s", strings.Join(lines, "\n"))
	}
	if envsIdx != -1 && cookiesIdx > envsIdx {
		t.Fatalf("Cookies row must precede Envs:\n%s", strings.Join(lines, "\n"))
	}
	joined := stripANSI(strings.Join(lines, "\n"))
	if !strings.Contains(joined, "3 matched") || !strings.Contains(joined, "1 victim") {
		t.Fatalf("session Cookies row shape:\n%s", joined)
	}
	// Zero-match stays visible, muted, no victims segment.
	zeros := &monitorTotals{}
	zeros.addRun("logs.zip", 0, 0, 0, envStats{}, cookieStats{})
	zeros.addRun("more.zip", 1, 0, 0, envStats{}, cookieStats{})
	z := stripANSI(strings.Join(zeros.summaryLines(time.Second, 80, 1, "", ""), "\n"))
	if !strings.Contains(z, "0 matched") || strings.Contains(z, "victim") {
		t.Fatalf("zero-match session row = %q, want muted \"0 matched\" without victims", z)
	}
	// Inactive: no row, even with counters set.
	cookieRecapActive = false
	off := &monitorTotals{}
	off.addRun("logs.zip", 1, 0, 0, envStats{}, cookieStats{entries: 5, victims: 2})
	if o := strings.Join(off.summaryLines(time.Second, 80, 1, "", ""), "\n"); strings.Contains(o, "Cookies") {
		t.Fatalf("row must render only when -cookies is active:\n%s", o)
	}
}

// Monitor loop end to end: the DONE data cell carries the unit's C: segment
// and the session summary carries the matched·victims pair.
func TestMonitorDoneCellCarriesCookieSegment(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	zipPath := filepath.Join(watched, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filterDir := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.Cookies = writeCookieFilterFile(t, filterDir, "example.com\n")
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 8*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if n := strings.Count(plain, "C:3"); n != 1 {
		t.Fatalf("DONE data cell must carry exactly one C:3 segment, got %d:\n%s", n, plain)
	}
	if strings.Count(plain, "S:") != 0 {
		t.Fatalf("a -cookies run without -env must not render S:\n%s", plain)
	}
	if !strings.Contains(plain, "3 matched cookies  ·  1 victim") {
		t.Fatalf("session summary missing the Cookies row:\n%s", plain)
	}
}
