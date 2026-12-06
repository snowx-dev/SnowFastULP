package sflog

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// --- fixtures ---------------------------------------------------------------

const cookieTSV = ".youtube.com\tTRUE\t/\tTRUE\t1755529506\tSID\tsxyz\n" +
	"accounts.google.com\tTRUE\t/\tTRUE\t0\tLSID\tt123\n" +
	"example.com\tFALSE\t/\tFALSE\t1700000000\temptyval\t\n"

// memoryTSV is an F3 memory-scrape dump (BOM + CRLF + empty values).
const memoryTSV = "\xEF\xBB\xBF.youtube.com\tTRUE\t/\tTRUE\t1755529506\tSID\t\n" +
	"accounts.google.com\tTRUE\t/\tTRUE\t0\tLSID\t\n"

const sysinfoA = "Version: 6.9.1\nIP: 1.2.3.4\nCountry: Brazil\nDate: 2026-11-11\n"
const sysinfoB = "  _____ _____ \n / ____|  __ \\ \nIP: 5.6.7.8\nCountry: DE\nHWID: ABC-123\nStealed by Warden.\n"
const sysinfoJSON = "{\"ip\": \"9.9.9.9\", \"country\": \"US\", \"hwid\": \"HW-1\", \"date\": \"2026-01-02\"}"

// testFilter matches every domain used in the cookieTSV fixture.
func testFilter() *CookieDomainFilter {
	return NewCookieDomainFilter([]string{"youtube.com", "google.com", "example.com"})
}

// mkWrite writes body after creating the parent dirs (mustWrite can't nest).
func mkWrite(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, dir, name, body)
}

// zipBytesStore is zipBytes with stored (uncompressed) members so a test can
// corrupt a member's raw bytes in place.
func zipBytesStore(t *testing.T, members map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range members {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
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
	return buf.Bytes()
}

func runCookieEngine(t *testing.T, eng *Engine, path string) (ExtractStats, []SourceResult) {
	t.Helper()
	var out bytes.Buffer
	stats, results, err := eng.Run(context.Background(), path, &out)
	if err != nil {
		t.Fatal(err)
	}
	return stats, results
}

// --- filter semantics (Lane 1 owned) ----------------------------------------

func TestCookieDomainFilterMatching(t *testing.T) {
	f := NewCookieDomainFilter([]string{"", "# comment", ".Example.COM", "example.org"})
	cases := []struct {
		host string
		want bool
	}{
		{"example.com", true},
		{"www.Example.com", true},
		{"EXAMPLE.COM", true},
		{".example.com", true},
		{"nonexample.com", false},
		{"example.org", true},
		{"sub.example.org", true},
		{"badexample.org", false},
		{"example.org.evil.io", false},
	}
	for _, c := range cases {
		if got := f.Match(c.host); got != c.want {
			t.Errorf("Match(%q) = %v, want %v", c.host, got, c.want)
		}
	}
	if (&CookieDomainFilter{}).Match("youtube.com") {
		t.Error("empty filter must match nothing")
	}
}

// --- classifier pins ---------------------------------------------------------

func TestIsCookieFileTwoArm(t *testing.T) {
	yes := []string{
		"v1/Cookies/Google Chrome_Default.txt",
		"v1/Browsers/Chrome/Default/Cookies.txt",
		"deep/nest/v1/cookies/anything.log",
		"v1/COOKIES/x.txt",
	}
	for _, p := range yes {
		if !isCookieFile(p) {
			t.Errorf("isCookieFile(%q) = false, want true", p)
		}
	}
	no := []string{
		// substring is forbidden
		"v1/url_uniq_cookies.log",
		"v1/Cookies/Google Chrome_0_Memory.txt",
		"v1/Cookies/Google Chrome_0_MEMORY.txt",
		// wrong ext
		"v1/Cookies/dump.json",
		"cookies", // no ext, no component match
	}
	for _, p := range no {
		if isCookieFile(p) {
			t.Errorf("isCookieFile(%q) = true, want false", p)
		}
	}
}

// Password/env classes keep first-order precedence even under a Cookies dir.
func TestEngineCookiePasswordPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Passwords.txt":      []byte("URL: https://x.com\nUSER: u\nPASS: p\n"),
		"v1/Cookies/Chrome_Default.txt": []byte(cookieTSV),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	if stats.Credentials != 1 {
		t.Fatalf("Credentials = %d, want 1 (Passwords.txt stays a ULP source)", stats.Credentials)
	}
	if n := len(eng.CookieRows()); n != 3 {
		t.Fatalf("CookieRows = %d, want 3", n)
	}
}

// --- parser pins --------------------------------------------------------------

func TestParseCookieTSVTolerant(t *testing.T) {
	in := "\xEF\xBB\xBF# HTTP Cookie File\r\n" +
		"#HttpOnly_.youtube.com\tTRUE\t/\tTRUE\t1755529506\tSID\tsxyz\r\n" +
		".youtube.com\tTRUE\t/\tTRUE\t0\tLSID\tt123\r\n" +
		"example.com\tFALSE\t/\tFALSE\t1700000000\temptyval\t\r\n" +
		"garbage line without tabs\n" +
		"a\tb\tc\t\n"
	rows, _, _ := parseCookieTSV([]byte(in))
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3: %+v", len(rows), rows)
	}
	if rows[0].Domain != ".youtube.com" || rows[0].Name != "SID" || rows[0].Value != "sxyz" {
		t.Errorf("row0 = %+v", rows[0])
	}
	if rows[2].Value != "" {
		t.Errorf("empty value row must be kept, got %+v", rows[2])
	}
	if rows[2].Expiry != "1700000000" {
		t.Errorf("expiry must be verbatim, got %q", rows[2].Expiry)
	}
}

// --- attribution pins ---------------------------------------------------------

func TestCookieAttributionShapes(t *testing.T) {
	cases := []struct {
		path             string
		browser, profile string
		arm              int
	}{
		{"v1/Browsers/Google Chrome/Default/Cookies.txt", "Google Chrome", "Default", 0},
		{"v1/Cookies/Google Chrome [Default].txt", "Google Chrome", "Default", 1},
		{"v1/Cookies/Google Chrome_Default.txt", "Google Chrome", "Default", 2},
		{"v1/Cookies/unknown-shape.txt", "", "", 3},
	}
	for _, c := range cases {
		b, p, arm := cookieAttribution(c.path)
		if b != c.browser || p != c.profile || arm != c.arm {
			t.Errorf("cookieAttribution(%q) = %q,%q,%d want %q,%q,%d", c.path, b, p, arm, c.browser, c.profile, c.arm)
		}
	}
}

func TestCookieVictimID(t *testing.T) {
	if got := cookieVictimID("/abs/pack.zip", "v1/Cookies/a.txt", 0); got != "v1" {
		t.Errorf("top-level victim = %q, want v1", got)
	}
	// Nested: victim is still the top component of the full path.
	if got := cookieVictimID("/abs/outer.zip!inner.zip", "Cookies/a.txt", 1); got != "outer.zip" {
		t.Errorf("nested victim = %q, want outer.zip", got)
	}
}

// --- sysinfo pins -------------------------------------------------------------

func TestParseSysinfoFamilies(t *testing.T) {
	cases := []struct {
		name string
		body string
		want CookieVictim
	}{
		{"information.txt", sysinfoA, CookieVictim{IP: "1.2.3.4", Country: "Brazil", Date: "2026-11-11"}},
		{"System Information.txt", sysinfoB, CookieVictim{IP: "5.6.7.8", Country: "DE", HWID: "ABC-123"}},
		{"pc_info.json", sysinfoJSON, CookieVictim{IP: "9.9.9.9", Country: "US", HWID: "HW-1", Date: "2026-01-02"}},
	}
	for _, c := range cases {
		v, ok := parseSysinfo([]byte(c.body))
		if !ok {
			t.Fatalf("%s: parseSysinfo = not ok", c.name)
		}
		if v.IP != c.want.IP || v.Country != c.want.Country || v.HWID != c.want.HWID || v.Date != c.want.Date {
			t.Errorf("%s: got %+v want %+v", c.name, v, c.want)
		}
	}
	if _, ok := parseSysinfo([]byte("ad banner only\ntotally unrelated\nno keys here\n")); ok {
		t.Error("garbage sysinfo must not parse (no victim row, never an issue)")
	}
}

// --- walker pins (engine-level) ----------------------------------------------

// F1 (zip): a cookie-only archive must still be read — no early return.
func TestEngineCookieOnlyZipYieldsRows(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{"v1/Cookies/Google Chrome_Default.txt": []byte(cookieTSV)})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	rows := eng.CookieRows()
	if len(rows) != 3 {
		t.Fatalf("CookieRows = %d, want 3 (cookie-only zip must not early-return)", len(rows))
	}
	if rows[0].Victim != "v1" || rows[0].Browser != "Google Chrome" || rows[0].Profile != "Default" {
		t.Errorf("row = %+v", rows[0])
	}
	if stats.CookieFiles != 1 || stats.CookieEntries != 3 {
		t.Fatalf("stats cookie counters = %+v", stats)
	}
}

// F1 (7z): cookie-only 7z must not be treated as empty (hadMembers).
func TestEngineCookieOnlySevenZipYieldsRows(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	mkWrite(t, dir, "v1/Cookies/Google Chrome_Default.txt", cookieTSV)
	cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-bd", "pack.7z", "v1")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("7z create failed: %v\n%s", err, out)
	}
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, filepath.Join(dir, "pack.7z"))
	if n := len(eng.CookieRows()); n != 3 {
		t.Fatalf("CookieRows = %d, want 3 (cookie-only 7z must not read as empty)", n)
	}
	if stats.CookieFiles != 1 || stats.CookieEntries != 3 {
		t.Fatalf("stats cookie counters = %+v", stats)
	}
}

// RAR single: cookie member parsed through the rar stream.
func TestEngineCookieOnlyRarYieldsRows(t *testing.T) {
	rarBin, err := exec.LookPath("rar")
	if err != nil {
		t.Skip("no rar packer found")
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "v1"), 0o755)
	sub := filepath.Join(dir, "v1")
	mkWrite(t, sub, "Cookies/Google Chrome_Default.txt", cookieTSV)
	cmd := exec.Command(rarBin, "a", "-m0", "-ep1", "-idq", "pack.rar", "v1")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("rar pack failed: %v\n%s", err, out)
	}
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, filepath.Join(dir, "pack.rar"))
	if n := len(eng.CookieRows()); n != 3 {
		t.Fatalf("CookieRows = %d, want 3", n)
	}
	if rows := eng.CookieRows(); rows[0].Victim != "v1" {
		t.Errorf("victim = %q, want v1", rows[0].Victim)
	}
	if stats.CookieFiles != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

// RAR volumes: cookie member spanning volumes is still parsed.
func TestEngineCookieRarVolumesYieldRows(t *testing.T) {
	rarBin, err := exec.LookPath("rar")
	if err != nil {
		t.Skip("no rar packer found")
	}
	dir := t.TempDir()
	body := strings.Repeat(cookieTSV, 120) // ~30KB -> spans -v10000 volumes
	os.MkdirAll(filepath.Join(dir, "v1"), 0o755)
	sub := filepath.Join(dir, "v1")
	mkWrite(t, sub, "Cookies/Google Chrome_Default.txt", body)
	cmd := exec.Command(rarBin, "a", "-m0", "-ep1", "-v10000", "-idq", "pack.part1.rar", "v1")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("rar pack failed: %v\n%s", err, out)
	}
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	runCookieEngine(t, eng, filepath.Join(dir, "pack.part1.rar"))
	if n := len(eng.CookieRows()); n != 360 {
		t.Fatalf("CookieRows = %d, want 360 (volumes path)", n)
	}
}

// F8/nested: cookie inside zip-inside-zip; the victim is the inner member
// path's deepest non-structural ancestor (fix round 2 — the outer base only
// covers all-structural inner paths).
func TestEngineCookieNestedZipYieldsRows(t *testing.T) {
	dir := t.TempDir()
	inner := zipBytes(t, map[string][]byte{"v1/Cookies/Google Chrome_Default.txt": []byte(cookieTSV)})
	path := filepath.Join(dir, "outer.zip")
	writeZipMembers(t, path, map[string][]byte{"victims/mid.zip": inner})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	rows := eng.CookieRows()
	if len(rows) != 3 {
		t.Fatalf("CookieRows = %d, want 3 (nested recursion must carry the sink)", len(rows))
	}
	if rows[0].Victim != "v1" {
		t.Errorf("nested victim = %q, want v1 (the inner path's machine dir)", rows[0].Victim)
	}
	if stats.CookieFiles != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

// F2 (zip): wrong-then-correct password emits real rows via the probe set.
func TestEngineCookieWrongThenCorrectPassword(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "locked.zip")
	writeEncryptedTestZip(t, path, "secret", "v1/Cookies/Google Chrome_Default.txt", cookieTSV)
	eng := &Engine{Workers: 2, Passwords: []string{"wrong", "secret"}, CookieFilter: testFilter()}
	runCookieEngine(t, eng, path)
	if n := len(eng.CookieRows()); n != 3 {
		t.Fatalf("CookieRows = %d, want 3 (cookie members must join the probe set)", n)
	}
}

// F2 (7z): a wrong password on a cookie member fails the ATTEMPT, never garbage.
func TestEngineCookieSevenZipWrongPasswordFailsAttempt(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	mkWrite(t, dir, "v1/Cookies/Google Chrome_Default.txt", cookieTSV)
	cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-psecret", "-mhe=off", "-bd", "pack.7z", "v1")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("7z create failed: %v\n%s", err, out)
	}
	eng := &Engine{Workers: 2, Passwords: []string{"wrong"}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, filepath.Join(dir, "pack.7z"))
	if len(eng.CookieRows()) != 0 {
		t.Fatalf("CookieRows = %d, want 0 (wrong password must fail the attempt, no garbage rows)", len(eng.CookieRows()))
	}
	// Stored+AES members decode garbage under a wrong password and trip the
	// member CRC instead of a decode error; the sweep still exhausts and the
	// archive is skipped (never silently parsed as no-ulp).
	if stats.SkippedArchives != 1 || stats.PasswordNotFound+stats.ParseErrors != 1 {
		t.Fatalf("stats = %+v, want the attempt failed", stats)
	}
	// R1-2: the failed attempt must not count the cookie file (the callback
	// used to bump s.files before the member CRC check).
	if stats.CookieFiles != 0 {
		t.Errorf("CookieFiles = %d, want 0 (failed attempts must not count)", stats.CookieFiles)
	}
	for _, is := range stats.Issues {
		if is.Kind == IssueCookieCopy {
			t.Fatalf("wrong password must fail the attempt, not record an isolated cookie issue: %+v", is)
		}
	}
}

// Dedup: byte-identical copies collapse per victim; the Browsers/ arm wins the
// attribution; same-domain/name/value rows across profiles are KEPT.
func TestEngineCookieDedupWinnerAndCrossProfile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Google Chrome [Default].txt":        []byte(cookieTSV),
		"v1/Browsers/Google Chrome/Default/Cookies.txt": []byte(cookieTSV),
		"v2/Cookies/Chrome_Default.txt":                 []byte(cookieTSV),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	rows := eng.CookieRows()
	// v1 copy deduped (3 rows), v2 same content kept (3 rows).
	if len(rows) != 6 {
		t.Fatalf("CookieRows = %d, want 6", len(rows))
	}
	nV1, nV2, browser := 0, 0, ""
	for _, r := range rows {
		switch r.Victim {
		case "v1":
			nV1++
			browser = r.Browser
		case "v2":
			nV2++
		}
	}
	if nV1 != 3 || nV2 != 3 {
		t.Fatalf("rows per victim = %d/%d, want 3/3", nV1, nV2)
	}
	if browser != "Google Chrome" {
		t.Errorf("dedup winner must carry the Browsers/ arm attribution, browser = %q", browser)
	}
	if stats.CookieFiles != 3 || stats.CookieEntries != 6 {
		t.Fatalf("stats = %+v", stats)
	}
}

// F5: `_memory` basename files are excluded entirely (not by empty values).
func TestEngineCookieMemoryExcluded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Google Chrome_0_Memory.txt": []byte(memoryTSV),
		"v1/Cookies/Google Chrome_0_MEMORY.txt": []byte(memoryTSV),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	if len(eng.CookieRows()) != 0 || stats.CookieFiles != 0 {
		t.Fatalf("rows=%d files=%d, want 0/0 (memory dumps excluded)", len(eng.CookieRows()), stats.CookieFiles)
	}
}

// F6: sysinfo is a second member class feeding CookieVictims; garbage is never an issue.
func TestEngineCookieSysinfoVictims(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Google Chrome_Default.txt": []byte(cookieTSV),
		"v1/information.txt":                   []byte(sysinfoA),
		"v2/System Information.txt":            []byte(sysinfoB),
		"v2/Cookies/Chrome_Default.txt":        []byte(cookieTSV),
		"v3/pc_info.json":                      []byte(sysinfoJSON),
		"v4/information.txt":                   []byte("ad banner only, no keys"),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	victims := eng.MatchedVictimRows()
	// item-56 D1 (2026-12-01): the victims surface is the MATCHED-base set
	// (recap unit) — v3 has parsed sysinfo but zero matched rows and gets
	// no row anywhere.
	if len(victims) != 2 {
		t.Fatalf("MatchedVictimRows = %d (%+v), want 2 (v1, v2; v3 has sysinfo but no matched rows)", len(victims), victims)
	}
	if v := victims["v1"]; v.IP != "1.2.3.4" || v.Country != "Brazil" {
		t.Errorf("v1 = %+v", v)
	}
	if v := victims["v2"]; v.IP != "5.6.7.8" || v.HWID != "ABC-123" {
		t.Errorf("v2 = %+v", v)
	}
	if _, ok := victims["v3"]; ok {
		t.Error("sysinfo-only victim with zero matched rows must get no row (D1 matched-base surface)")
	}
	if _, ok := victims["v4"]; ok {
		t.Error("unparseable sysinfo must yield no victim row")
	}
	for _, is := range stats.Issues {
		if is.Path == "v4/information.txt" {
			t.Errorf("unparseable sysinfo must never be an issue: %+v", is)
		}
	}
}

// The victims surface counts/renders only victims holding ≥1 matched row
// (2026-11-28 user decision: sysinfo parses regardless of the domain filter,
// so a victim with metadata but zero matched rows counts nowhere; item-56
// D1 2026-12-01: MatchedVictimRows is the victims.txt source — matched bases
// only).
func TestEngineCookieVictimCounterCountsMatchedOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		// v1: sysinfo + a cookie file whose domains ALL fail the filter.
		"v1/information.txt":         []byte(sysinfoA),
		"v1/Cookies/Chrome_Away.txt": []byte(".offfilter.example	TRUE	/	TRUE	1755529506	SID	sxyz\n"),
		// v2: sysinfo + a matching cookie file.
		"v2/System Information.txt": []byte(sysinfoB),
		"v2/Cookies/Chrome_Hit.txt": []byte(cookieTSV),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: NewCookieDomainFilter([]string{"youtube.com", "google.com", "example.com"})}
	stats, _ := runCookieEngine(t, eng, path)
	if stats.CookieVictims != 1 {
		t.Errorf("CookieVictims = %d, want 1 (v2 only; v1 has sysinfo but zero matched rows)", stats.CookieVictims)
	}
	if _, ok := eng.MatchedVictimRows()["v1"]; ok {
		t.Error("MatchedVictimRows must exclude v1 (sysinfo but zero matched rows)")
	}
	if _, ok := eng.MatchedVictimRows()["v2"]; !ok {
		t.Error("MatchedVictimRows must expose v2")
	}
	if rows := eng.CookieRows(); len(rows) == 0 {
		t.Error("v2's matched rows must survive")
	}
}

// Cookie read failure: isolated IssueCookieCopy, the source still records.
func TestEngineCookieReadFailureIssuesNotFatal(t *testing.T) {
	dir := t.TempDir()
	raw := zipBytesStore(t, map[string][]byte{"v1/Cookies/Google Chrome_Default.txt": []byte(cookieTSV)})
	// Corrupt the stored member's bytes so its CRC check fails on read.
	i := bytes.Index(raw, []byte(cookieTSV))
	if i < 0 {
		t.Fatal("fixture: cookie body not found")
	}
	raw[i] ^= 0xFF
	path := filepath.Join(dir, "corrupt.zip")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, results := runCookieEngine(t, eng, path)
	if len(eng.CookieRows()) != 0 {
		t.Fatalf("CookieRows = %d, want 0 (corrupt member)", len(eng.CookieRows()))
	}
	found := false
	for _, is := range stats.Issues {
		if is.Kind == IssueCookieCopy {
			found = true
		}
	}
	if !found {
		t.Fatalf("no IssueCookieCopy in issues (%+v)", stats.Issues)
	}
	if len(results) != 1 || !results[0].OK {
		t.Fatalf("source must still record: %+v", results)
	}
}

// No filter = feature off: zero cost, no rows, cookie members ignored.
func TestEngineCookieDisabledWithoutFilter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{"v1/Cookies/Google Chrome_Default.txt": []byte(cookieTSV)})
	eng := &Engine{Workers: 2, Passwords: []string{""}}
	stats, _ := runCookieEngine(t, eng, path)
	if len(eng.CookieRows()) != 0 {
		t.Fatalf("CookieRows = %d, want 0", len(eng.CookieRows()))
	}
	if stats.CookieFiles != 0 || stats.CookieEntries != 0 || stats.CookieVictims != 0 {
		t.Fatalf("stats = %+v", stats)
	}
}

// Denominator/progress sanity: a cookie-only run still completes its byte bar.
func TestEngineCookieProgressReachesTotal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Google Chrome_Default.txt": []byte(cookieTSV),
		"v1/Cookies/Big_Dump.txt":              []byte(strings.Repeat(cookieTSV, 500)),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter(), Progress: NewProgress()}
	var out bytes.Buffer
	if _, _, err := eng.Run(context.Background(), path, &out); err != nil {
		t.Fatal(err)
	}
	p := eng.Progress
	if p.total.Load() == 0 || p.done.Load() != p.total.Load() {
		t.Fatalf("progress done=%d total=%d", p.done.Load(), p.total.Load())
	}
}

// IssueCookieCopy maps in IssueKind.String + Engine accessors are nil-safe.
func TestEngineCookieAccessorsNilSafe(t *testing.T) {
	eng := &Engine{}
	if r := eng.CookieRows(); len(r) != 0 {
		t.Fatalf("rows = %v", r)
	}
	if v := eng.MatchedVictimRows(); len(v) != 0 {
		t.Fatalf("victims = %v", v)
	}
	if IssueCookieCopy.String() != "cookie-copy" {
		t.Errorf("String() = %q", IssueCookieCopy.String())
	}
}

// --- fix-round-2 pins ---------------------------------------------------------

// F1: the victim is the DEEPEST non-structural ancestor of the member path —
// wrapped packs key their machines one level under the pack folder, and the
// wrapper (or a browser tree) must never swallow them.
func TestCookieVictimIDDeepestNonStructural(t *testing.T) {
	cases := []struct {
		display, name string
		depth         int
		want          string
	}{
		// unchanged shapes
		{"/abs/pack.zip", "v1/Cookies/a.txt", 0, "v1"},
		{"/abs/pack.zip", "AE[HWID][ts]/Cookies/Chrome_Default.txt", 0, "AE[HWID][ts]"},
		{"/abs/pack.zip", "Telegram @Sample_Cloud - {11}/Browser/Cookies/Edge_Default_x.txt", 0, "Telegram @Sample_Cloud - {11}"},
		{"/abs/pack.zip", "v1/Browsers/Google Chrome/Profile 1/Cookies.txt", 0, "v1"},
		// all-structural member path: today's fallback (first component)
		{"/abs/pack.zip", "Cookies/x.txt", 0, "Cookies"},
		// wrapped pack: the machine dir one level under the wrapper
		{"/abs/pack.zip", "Logs_16 November/AE[HWID][ts]/Cookies/Chrome [Profile 3].txt", 0, "AE[HWID][ts]"},
		// nested archive: the inner member path's victim dir
		{"/abs/outer.zip!inner.zip", "Wrapper/AE[HWID][ts]/Cookies/a.txt", 1, "AE[HWID][ts]"},
		// nested archive, all-structural member path: today's outer base
		{"/abs/outer.zip!inner.zip", "Cookies/a.txt", 1, "outer.zip"},
	}
	for _, c := range cases {
		if got := cookieVictimID(c.display, c.name, c.depth); got != c.want {
			t.Errorf("cookieVictimID(%q, %q, %d) = %q, want %q", c.display, c.name, c.depth, got, c.want)
		}
	}
}

// F1 engine-level: two machines under one wrapper get distinct victims, and
// each machine's victims.txt row carries ITS sysinfo (never a shared key).
func TestEngineCookieWrapperVictimDepth(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"Logs_16 November/AE[AAA][t1]/Cookies/Chrome_Default.txt": []byte(cookieTSV),
		"Logs_16 November/AE[AAA][t1]/System Information.txt":     []byte(sysinfoB),
		"Logs_16 November/AE[BBB][t2]/Cookies/Chrome_Default.txt": []byte(cookieTSV),
		"Logs_16 November/AE[BBB][t2]/System Information.txt":     []byte(sysinfoA),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	if stats.CookieVictims != 2 {
		t.Fatalf("CookieVictims = %d, want 2 (wrapper must not merge the machines)", stats.CookieVictims)
	}
	rows := eng.CookieRows()
	if len(rows) != 6 {
		t.Fatalf("CookieRows = %d, want 6", len(rows))
	}
	n1, n2 := 0, 0
	for _, r := range rows {
		switch r.Victim {
		case "AE[AAA][t1]":
			n1++
		case "AE[BBB][t2]":
			n2++
		default:
			t.Errorf("row carries unexpected victim label %q", r.Victim)
		}
	}
	if n1 != 3 || n2 != 3 {
		t.Fatalf("rows per victim = %d/%d, want 3/3", n1, n2)
	}
	victims := eng.MatchedVictimRows()
	if v := victims["AE[AAA][t1]"]; v.IP != "5.6.7.8" {
		t.Errorf("victims[AE[AAA][t1]] = %+v, want its own sysinfo (IP 5.6.7.8)", v)
	}
	if v := victims["AE[BBB][t2]"]; v.IP != "1.2.3.4" {
		t.Errorf("victims[AE[BBB][t2]] = %+v, want its own sysinfo (IP 1.2.3.4)", v)
	}
}

// F2: the added sysinfo basenames classify (exact base, case-insensitive);
// near-misses stay excluded.
func TestIsSysinfoFileCoverage(t *testing.T) {
	yes := []string{
		"information.txt", "System Information.txt", "sysinfo2.txt", "pc_info.json",
		"system_info.txt", "System_Info.txt", "userinformation.txt", "UserInformation.txt",
		"userinfo.txt", "Userinfo.txt", "sysinfo.txt", "Sysinfo.txt", "info.txt", "Info.txt",
		"AE[HWID][ts]/system_info.txt",
	}
	for _, p := range yes {
		if !isSysinfoFile(p) {
			t.Errorf("isSysinfoFile(%q) = false, want true", p)
		}
	}
	no := []string{
		"myinfo.txt", "info.txt.bak", "appinfo.txt", "sysinfo.txt.exe",
		"userinfobak.txt", "system_info (copy).txt",
	}
	for _, p := range no {
		if isSysinfoFile(p) {
			t.Errorf("isSysinfoFile(%q) = true, want false", p)
		}
	}
}

// F2 guards: bullet keys (the real system_info.txt shape) parse; Date comes
// only from an exact Date/date key — never build.date; a YAML info.txt
// without IP/Country keys parses to nothing.
func TestParseSysinfoBulletAndYAMLGuards(t *testing.T) {
	// bullet-key shape: "\t- IP:" style keys
	v, ok := parseSysinfo([]byte("Network Info:\r\n\t- IP: 203.0.113.7\r\n\t- Country: AR\r\n\t- HWID: HW-9\r\n\t- Local Time: 2026-09-23 20:12:32\r\n"))
	if !ok {
		t.Fatal("bullet-key sysinfo must parse")
	}
	if v.IP != "203.0.113.7" || v.Country != "AR" || v.HWID != "HW-9" || v.Date != "" {
		t.Errorf("bullet-key parse = %+v", v)
	}
	// guard (a): a build.date-suffixed key never wins Date
	v, ok = parseSysinfo([]byte("IP: 203.0.113.7\nbuild.date: 2020-01-01\n"))
	if !ok || v.Date != "" {
		t.Errorf("build.date must not become Date: ok=%v v=%+v", ok, v)
	}
	// guard (b): YAML info.txt with no IP/Country keys → parse fails (no row)
	if _, ok := parseSysinfo([]byte("\xEF\xBB\xBFbuild:\r\n  date: 15.07.2026\r\n  tag: R2\r\n  path: C:\\Windows\\install.exe\r\n")); ok {
		t.Error("YAML info.txt without IP/Country keys must not parse (no victim row)")
	}
	// yaml shape: build.date (nested) never wins Date even with a country key
	v, ok = parseSysinfo([]byte("build:\r\n  date: 15.07.2026\r\n  ip-address: 102.218.86.222\r\n  country: AO\r\nos:\r\n  local-date: 18.07.2026 15:43:55\r\n"))
	if !ok {
		t.Fatal("YAML info.txt with ip-address/country/local-date must parse")
	}
	if v.IP != "102.218.86.222" || v.Country != "AO" || v.Date != "18.07.2026 15:43:55" {
		t.Errorf("YAML parse = %+v (build.date must never be Date, local-date must be)", v)
	}
	// guard (c): plain ip:/country: keys parse like every other sysinfo
	v, ok = parseSysinfo([]byte("ip: 203.0.113.9\ncountry: BR\n"))
	if !ok || v.IP != "203.0.113.9" || v.Country != "BR" {
		t.Errorf("plain-key YAML = ok=%v %+v", ok, v)
	}
}

// F2 engine-level: a victim whose sysinfo is system_info.txt ships its
// victims.txt row (cookies were already extracted while the owner was lost).
func TestEngineCookieSystemInfoVictim(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"AE[HWID][ts]/cookies/Chrome_Default.txt": []byte(cookieTSV),
		"AE[HWID][ts]/system_info.txt":            []byte("Network Info:\r\n\t- IP: 203.0.113.7\r\n\t- Country: AR\r\n\t- HWID: HW-9\r\n"),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	v, ok := eng.MatchedVictimRows()["AE[HWID][ts]"]
	if !ok {
		t.Fatalf("no victims row for the system_info.txt victim (stats = %+v)", stats)
	}
	if v.IP != "203.0.113.7" || v.Country != "AR" || v.HWID != "HW-9" {
		t.Errorf("victims row = %+v", v)
	}
}

// F3: the dual-sysinfo winner is deterministic — information.txt outranks
// pc_info.json regardless of archive order, across repeated runs.
func TestEngineCookieSysinfoDualWinner(t *testing.T) {
	for run := 0; run < 3; run++ {
		dir := t.TempDir()
		path := filepath.Join(dir, "pack.zip")
		writeZipMembers(t, path, map[string][]byte{
			"v1/pc_info.json":               []byte(`{"ip": "198.51.100.20", "country": "CA", "hwid": "HW-2"}`),
			"v1/information.txt":            []byte(sysinfoA),
			"v1/Cookies/Chrome_Default.txt": []byte(cookieTSV),
		})
		eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
		runCookieEngine(t, eng, path)
		if v := eng.MatchedVictimRows()["v1"]; v.IP != "1.2.3.4" || v.Country != "Brazil" {
			t.Fatalf("run %d: victims[v1] = %+v, want information.txt fields", run, v)
		}
	}
}

// F4: the exact-basename arm extends to `<prefix> Cookies.txt` spellings;
// url_uniq cookies logs and non-cookie basenames stay excluded.
func TestIsCookieFileSuffixArm(t *testing.T) {
	yes := []string{
		"AE[HWID][ts]/[Simple Checker]/Ebay/(2 Ebay) Cookies.txt",
		"xavier (2) cookies.txt",
		"v1/Cookies/Chrome_Default.txt",
	}
	for _, p := range yes {
		if !isCookieFile(p) {
			t.Errorf("isCookieFile(%q) = false, want true", p)
		}
	}
	no := []string{
		"v1/url_uniq_cookies.log",
		"v1/cookies.txt.bak",
		"v1/mycookies_log.txt",
		"v1/url_uniq_cookies.log.bak",
	}
	for _, p := range no {
		if isCookieFile(p) {
			t.Errorf("isCookieFile(%q) = true, want false", p)
		}
	}
}

// F4 engine-level: a `(2 Ebay) Cookies.txt` member carrying a matching row
// must be extracted.
func TestEngineCookieSuffixArmRow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"AE[HWID][ts]/[Simple Checker]/Ebay/(2 Ebay) Cookies.txt": []byte(cookieTSV),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	rows := eng.CookieRows()
	if len(rows) != 3 || stats.CookieFiles != 1 {
		t.Fatalf("rows=%d files=%d, want 3/1 ((2 Ebay) Cookies.txt must be read)", len(rows), stats.CookieFiles)
	}
}

// F5: a trailing-dot FQDN host matches (single trim, both dot forms), and
// exact duplicate entries collapse.
func TestCookieDomainFilterTrailingDot(t *testing.T) {
	f := NewCookieDomainFilter([]string{"youtube.com", "youtube.com", ".YOUTUBE.com"})
	for _, h := range []string{"youtube.com.", ".youtube.com.", "WWW.YOUTUBE.COM.", "www.youtube.com."} {
		if !f.Match(h) {
			t.Errorf("Match(%q) = false, want true (trailing dot)", h)
		}
	}
	if len(f.domains) != 1 {
		t.Errorf("duplicate entries not deduped: %v", f.domains)
	}
	// a double trailing dot stays junk (single trim)
	if NewCookieDomainFilter([]string{"youtube.com"}).Match("youtube.com..") {
		t.Error("double trailing dot must not match")
	}
}

// F6: pc_info.json's LocalTime feeds the Date column (exact keys only).
func TestParseSysinfoJSONLocalTime(t *testing.T) {
	v, ok := parseSysinfo([]byte(`{"ip": "9.9.9.9", "localtime": "2026-06-26 19:11:41"}`))
	if !ok || v.Date != "2026-06-26 19:11:41" {
		t.Errorf("LocalTime date = ok=%v %+v", ok, v)
	}
	// build.date-style JSON keys stay excluded (exact-key guard)
	if v, ok := parseSysinfo([]byte(`{"ip": "9.9.9.9", "build.date": "2020-01-01"}`)); !ok || v.Date != "" {
		t.Errorf("JSON build.date must not become Date: ok=%v %+v", ok, v)
	}
}

// --- fix-round pins -----------------------------------------------------------

// R1-1: two archives in ONE run carrying the same victim folder name must not
// merge into one machine: distinct sysinfo stays distinct, and the second
// pack's byte-identical cookie file is a distinct (victim, hash) copy that is
// NOT dedup-dropped. item-56 (2026-12-01): the victim COUNT reads distinct
// BASE names, so the recap reports 1 victim here and MatchedVictimRows (the
// victims.txt source) carries one row per base — while the rendered row
// labels still separate v1/v1#2.
func TestEngineCookieVictimCollisionAcrossArchives(t *testing.T) {
	dir := t.TempDir()
	writeZipMembers(t, filepath.Join(dir, "pack1.zip"), map[string][]byte{
		"v1/Information.txt":            []byte(sysinfoA),
		"v1/Cookies/Chrome_Default.txt": []byte(cookieTSV),
	})
	writeZipMembers(t, filepath.Join(dir, "pack2.zip"), map[string][]byte{
		"v1/Information.txt":            []byte(sysinfoB),
		"v1/Cookies/Chrome_Default.txt": []byte(cookieTSV),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, dir)
	if stats.CookieVictims != 1 {
		t.Fatalf("CookieVictims = %d, want 1 (distinct BASE names; same folder base = one victim)", stats.CookieVictims)
	}
	rows := eng.CookieRows()
	if len(rows) != 6 {
		t.Fatalf("CookieRows = %d, want 6 (pack2's byte-identical cookie file must not dedup-drop)", len(rows))
	}
	// item-56 D1 (2026-12-01): the recap counts BASES, so MatchedVictimRows —
	// the victims.txt source — collapses to ONE row per base too (recap and
	// sidecar agree): the deterministic per-base sysinfo winner (equal ranks
	// keep the smaller member path → pack1, IP 1.2.3.4). The ROW labels still
	// separate v1/v1#2 so the two machines stay attributable in cookies.txt.
	victims := eng.MatchedVictimRows()
	if len(victims) != 1 {
		t.Fatalf("MatchedVictimRows = %d entries (%+v), want 1 (one row per base)", len(victims), victims)
	}
	v1, ok1 := victims["v1"]
	if !ok1 || v1.IP != "1.2.3.4" {
		t.Fatalf("victims[v1] = %+v, want the deterministic per-base winner (pack1's sysinfo, IP 1.2.3.4): %+v", v1, victims)
	}
	n1, n2 := 0, 0
	for _, r := range rows {
		switch r.Victim {
		case "v1":
			n1++
		case "v1#2":
			n2++
		default:
			t.Errorf("row carries unexpected victim label %q", r.Victim)
		}
	}
	if n1 != 3 || n2 != 3 {
		t.Fatalf("rows per victim = %d/%d, want 3/3", n1, n2)
	}
}

// R2-F1: an isolated cookie-copy failure must NOT inflate parseErrors (the
// -json rejects.malformed source); it lives under its own issue kind.
func TestEngineCookieCopyIssueNotParseError(t *testing.T) {
	dir := t.TempDir()
	raw := zipBytesStore(t, map[string][]byte{"v1/Cookies/Google Chrome_Default.txt": []byte(cookieTSV)})
	i := bytes.Index(raw, []byte(cookieTSV))
	if i < 0 {
		t.Fatal("fixture: cookie body not found")
	}
	raw[i] ^= 0xFF
	path := filepath.Join(dir, "corrupt.zip")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	if stats.ParseErrors != 0 {
		t.Fatalf("ParseErrors = %d, want 0 (cookie-copy failures are their own kind)", stats.ParseErrors)
	}
	found := false
	for _, is := range stats.Issues {
		if is.Kind == IssueCookieCopy {
			found = true
		}
	}
	if !found {
		t.Fatal("no IssueCookieCopy in issues")
	}
}

// R1-3: a failed cookie member read on a SOLID archive must drain the member
// remainder so the next member still decodes (mirror of the cred path's
// h.Solid drain). The reachable non-fatal cookie failure is the 32 MiB cap —
// CRC/decode failures end the attempt by classification — so this pin
// exercises the undrained window through the cap-fire.
func TestEngineCookieSolidRarFailedMemberDrains(t *testing.T) {
	rarBin, err := exec.LookPath("rar")
	if err != nil {
		t.Skip("no rar packer found")
	}
	dir := t.TempDir()
	mkWrite(t, dir, "v1/Cookies/Big.txt", strings.Repeat(cookieTSV, 260000)) // ~34 MiB > cap
	mkWrite(t, dir, "v1/Cookies/Good.txt", cookieTSV)
	// -s + real compression: the stored (-m0) shape gives every member an
	// independent stream, so the solid window only exists with compression.
	cmd := exec.Command(rarBin, "a", "-s", "-m5", "-ep1", "-idq", "pack.rar", "v1")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("rar pack failed: %v\n%s", err, out)
	}
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, filepath.Join(dir, "pack.rar"))
	rows := eng.CookieRows()
	if len(rows) != 3 {
		t.Fatalf("CookieRows = %d, want 3 (Good member must survive the cap-fire before it)", len(rows))
	}
	if stats.CookieFiles != 1 {
		t.Errorf("CookieFiles = %d, want 1 (Big exceeded the cap; only the verified read counts)", stats.CookieFiles)
	}
}
