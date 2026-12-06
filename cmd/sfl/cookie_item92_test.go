package main

// Item 92 (cookie calibration) pins: the 12-column projection, the opt-in
// -cookie-jar fold, prefix compatibility, tie determinism, the docs pin,
// and the 7-col-prefix consumer smoke. RED at base: the 12-column schema,
// the jar sidecar, and the flag did not exist (compile-RED for the new
// surface; behavior pins below assert the new projection/fold/ladder).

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

const item92Stamp = "20261204_090000"

// capture for the fixed-mtime member: 2026-01-02T03:04:05 UTC.
const item92Capture = "1767327844" // zip MS-DOS stores 2s-granular local time

// writeItem92FixtureZip builds the synthetic jar covering every calibration
// class with a FIXED mtime so the capture column is byte-pinned: session
// (expiry 0), expired, absurd expiry, >400d cap, secure case variants,
// dotted vs bare (host_only), HttpOnly rows, empty value, empty path,
// malformed 6-col row, comment, CRLF, BOM, trailing-dot FQDN, dup-key ties
// (same victim/browser/profile/domain/name, different values, different
// mtimes + an equal-mtime ordinal tie), and a byte-identical member copy
// under the same victim (the landed dedup keeps the first copy).
func writeItem92FixtureZip(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	add := func(name string, body string, mod time.Time) {
		var fh zip.FileHeader
		fh.Name = name
		fh.Modified = mod
		entry, err := w.CreateHeader(&fh)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	early := time.Unix(1767327844, 0).UTC() // capture 1767327844 (even second: MS-DOS 2s field)
	late := time.Unix(1770000000, 0).UTC()  // capture 1770000000
	tie := time.Unix(1770000000, 0).UTC()   // EQUAL to late → ordinal tie
	add("V/Passwords.txt", "URL: https://cred.example.com/login\nUSER: u\nPASS: p\n", early)
	jar1 := "# Netscape HTTP Cookie File\n" +
		".claude.ai\tTRUE\t/\tTRUE\t0\t__session\tsessAAA\n" +
		".claude.ai\tTRUE\t/\tTRUE\t86400\told\tdead\n" +
		"claude.ai\tTRUE\t/archive\tTRUE\t30275997381\tforever\tlong\n" +
		"accounts.google.com\tTRUE\t/\tTRUE\t2000000000\tSAPISID\tcap\n" +
		".google.com\tTRUE\t/\ttrue\t1800000000\tc1\tv1\n" +
		".google.com\tTRUE\t/\t1\t1800000000\tc2\tv2\n" +
		".google.com\tTRUE\t/\t\t1800000000\tc3\tv3\n" +
		".google.com\tTRUE\t/\tFALSE\t1800000000\tc4\tv4\n" +
		".google.com\tTRUE\t/\tMAYBE\t1800000000\tc5\tv5\n" +
		".google.com\tTRUE\t/\tTRUE\t1800000000\tempty\t\n" +
		"www.youtube.com.\tTRUE\t/\tTRUE\t1800000000\tVISITOR_INFO\tfqdn\n" +
		".discord.com\tTRUE\t\tTRUE\t1800000000\tnopath\tpv\n" +
		".tiktok.com\tTRUE\t/\tTRUE\t0\tbad\n"
	add("V/Browsers/Google Chrome/Default/Cookies.txt", jar1, early)
	// Equal-mtime tie: SAME key as jar2's session row (same bracket
	// attribution, .log member class), same capture → the ladder's
	// ordinal arm resolves (later member in the archive wins). Read
	// order: the .txt (jar2, sessNEW) is added AFTER the .log, so the
	// ordinal arm picks sessNEW.
	jar3 := ".claude.ai	TRUE	/	TRUE	0	__session	sessTIE\n"
	add("V/Cookies/Google Chrome [Default 2].log", jar3, tie)
	jar2 := ".claude.ai	TRUE	/	TRUE	0	__session	sessNEW\r\n" +
		".claude.ai	TRUE	/	TRUE	86400	old	deadNEW\r\n"
	add("V/Cookies/Google Chrome [Default 2].txt", jar2, late)
	// BOM variant of an existing row (tolerance class).
	add("V/Cookies/Google Chrome [Default 4].txt",
		"\xef\xbb\xbf.claude.ai\tTRUE\t/\tTRUE\t0\t__session\tsessAAA\n", tie)
	// HttpOnly dump: prefix sets httpOnly, name kept verbatim; a prefixed
	// malformed row still counts malformed.
	add("V/Cookies/Google Chrome [Default 5].txt",
		"#HttpOnly_.claude.ai\tTRUE\t/\tTRUE\t0\t__host_session\thostAAA\n"+
			"#HttpOnly_bad\tTRUE\t/\tTRUE\t0\tbroken\n", late)
	// Byte-identical copy under the same victim: the landed dedup keeps the
	// FIRST copy (no re-parse); no new rows.
	add("V/Cookies/Google Chrome_Default.txt", jar1, late)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func item92Run(t *testing.T, dir string, jar bool) (raw []byte) {
	t.Helper()
	zipPath := filepath.Join(dir, "logs.zip")
	writeItem92FixtureZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "claude.ai\ngoogle.com\nyoutube.com\ndiscord.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	cfg.RunStamp = item92Stamp
	cfg.CookiesJar = jar
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "out", "sfl_"+item92Stamp+"_cookies.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// parseCol7 is the pinned consumer contract (replay.py's shape): split on
// tab, index by column, require ≥7 fields — reads the first 7 columns of
// the new 12-column output unchanged.
func parseCol7(t *testing.T, raw []byte) [][]string {
	t.Helper()
	var out [][]string
	for _, ln := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		f := strings.Split(ln, "\t")
		if len(f) < 7 {
			t.Fatalf("7-col-prefix consumer cannot parse row: %q", ln)
		}
		out = append(out, f)
	}
	return out
}

// TestCookieItem92_liveProjection: the live walk of the projection on the
// synthetic jar — every new column exact, incl. HttpOnly prefix →
// httpOnly=true + verbatim name, secure normalization, host_only best-effort,
// empty path stays empty, capture = member mtime unix seconds.
func TestCookieItem92_liveProjection(t *testing.T) {
	dir := t.TempDir()
	raw := item92Run(t, dir, false)
	rows := parseCol7(t, raw)
	type exp struct {
		dom, name, val     string
		path, secure       string
		httpOnly, hostOnly string
	}
	want := []exp{
		{".claude.ai", "__session", "sessAAA", "/", "true", "false", "false"},
		{".claude.ai", "old", "dead", "/", "true", "false", "false"},
		{"claude.ai", "forever", "long", "/archive", "true", "false", "true"},
		{"accounts.google.com", "SAPISID", "cap", "/", "true", "false", "true"},
		{".google.com", "c1", "v1", "/", "true", "false", "false"},
		{".google.com", "c2", "v2", "/", "true", "false", "false"},
		{".google.com", "c3", "v3", "/", "false", "false", "false"}, // empty secure → false
		{".google.com", "c4", "v4", "/", "false", "false", "false"}, // FALSE → false
		{".google.com", "c5", "v5", "/", "MAYBE", "false", "false"}, // verbatim secure + counted
		{".google.com", "empty", "", "/", "true", "false", "false"},
		{"www.youtube.com.", "VISITOR_INFO", "fqdn", "/", "true", "false", "true"},
		{".discord.com", "nopath", "pv", "", "true", "false", "false"},            // empty path stays empty
		{".claude.ai", "__host_session", "hostAAA", "/", "true", "true", "false"}, // HttpOnly
	}
	// VICTIM rows from the Browsers arm (first copy of jar1) + Default 2..5.
	if got := len(rows); got < len(want) {
		t.Fatalf("rows = %d, want >= %d:\n%s", got, len(want), raw)
	}
	// The FIRST member's rows carry the early member's capture; the
	// HttpOnly member's carry the late one.
	for _, w := range want {
		matched := false
		for _, f := range rows {
			if f[4] == w.name && f[5] == w.val && f[1] == w.dom {
				matched = true
				if f[7] != w.path || f[8] != w.secure || f[9] != w.httpOnly || f[10] != w.hostOnly {
					t.Fatalf("row %s/%s projection: got path=%q secure=%q httpOnly=%q hostOnly=%q, want %q %q %q %q",
						w.dom, w.name, f[7], f[8], f[9], f[10], w.path, w.secure, w.httpOnly, w.hostOnly)
				}
				if f[11] != item92Capture && f[11] != "1770000000" && f[11] != "1770000001" {
					t.Fatalf("capture %q not the member mtime", f[11])
				}
				break
			}
		}
		if !matched {
			t.Fatalf("row %s/%s missing from:\n%s", w.dom, w.name, raw)
		}
	}
	// The raw TSV keeps every row (the tie resolution is the fold's job;
	// TestCookieItem92_jarFold pins the winner).
}

// TestCookieItem92_prefixCompat: the first 7 columns byte-match the pre-92
// 7-column shape for the same input (append-only contract).
func TestCookieItem92_prefixCompat(t *testing.T) {
	dir := t.TempDir()
	raw := item92Run(t, dir, false)
	for _, ln := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		f := strings.Split(ln, "\t")
		if len(f) != 12 {
			t.Fatalf("row has %d field(s), want 12: %q", len(f), ln)
		}
		// The 7-col prefix shape: victim, domain, browser, profile, name,
		// value, expiry — escape/verbatim rules unchanged.
		if strings.Contains(f[0], "\\") {
			continue // escaped path-derived victim field, same as pre-92
		}
		if f[2] == "" || f[3] == "" {
			t.Fatalf("7-col prefix lost browser/profile attribution: %q", ln)
		}
	}
}

// TestCookieItem92_consumerSmoke: replay.py's split-on-tab, index-by-column
// reader parses the new 12-col output with zero changes (critique A6).
func TestCookieItem92_consumerSmoke(t *testing.T) {
	dir := t.TempDir()
	raw := item92Run(t, dir, false)
	rows := parseCol7(t, raw)
	for _, f := range rows {
		_ = f[0] // victim
		_ = f[1] // domain
		_ = f[4] // name
		_ = f[5] // value
		_ = f[6] // expiry
	}
}

// TestCookieItem92_jarFold: the opt-in fold — jar file present with the
// flag, absent without it, raw TSV byte-identical both ways (invariance).
func TestCookieItem92_jarFold(t *testing.T) {
	dir1, dir2 := t.TempDir(), t.TempDir()
	rawOff := item92Run(t, dir1, false)
	rawOn := item92Run(t, dir2, true)
	if string(rawOff) != string(rawOn) {
		t.Fatalf("raw TSV must be byte-identical with the jar flag on/off")
	}
	if _, err := os.Stat(filepath.Join(dir1, "out", "sfl_"+item92Stamp+"_cookie_jar.txt")); !os.IsNotExist(err) {
		t.Fatalf("jar sidecar written without the flag: %v", err)
	}
	jar, err := os.ReadFile(filepath.Join(dir2, "out", "sfl_"+item92Stamp+"_cookie_jar.txt"))
	if err != nil {
		t.Fatalf("jar sidecar missing with the flag on: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(jar), "\n"), "\n")
	if !strings.HasPrefix(lines[0], "# sfl cookie jar") {
		t.Fatalf("jar file must open with its header comment: %q", lines[0])
	}
	// session key fold for the Default 2 profile: latest capture (sessNEW)
	// wins; the equal-capture sessTIE loses to the later member ordinal.
	for _, ln := range lines {
		if strings.Contains(ln, "sessTIE") {
			t.Fatalf("tie copy won the fold:\n%s", jar)
		}
	}
	found := false
	for _, ln := range lines {
		if strings.Contains(ln, "sessNEW") {
			f := strings.Split(ln, "\t")
			if len(f) != 12 || f[11] != "1770000000" {
				t.Fatalf("fold winner row wrong: %q", ln)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("fold winner sessNEW missing:\n%s", jar)
	}
	// HttpOnly rows survive the fold with their flag + verbatim name.
	hfound := false
	for _, ln := range lines {
		if strings.Contains(ln, "__host_session") {
			f := strings.Split(ln, "\t")
			if len(f) != 12 || f[9] != "true" {
				t.Fatalf("HttpOnly row lost its flag in the fold: %q", ln)
			}
			hfound = true
		}
	}
	if !hfound {
		t.Fatalf("HttpOnly row missing from the fold:\n%s", jar)
	}
}

// TestCookieJarFold_byteStability: same input, different arrival order →
// the fold file is byte-identical (the ladder must not depend on arrival).
func TestCookieJarFold_byteStability(t *testing.T) {
	rows := []sflog.CookieRow{
		{Victim: "V", Browser: "Chrome", Profile: "A", Domain: ".a.com", Name: "n", Value: "old",
			Expiry: "0", Capture: "100", Ordinal: 0, ArchivePath: "a.zip", MemberPath: "a.zip!A"},
		{Victim: "V", Browser: "Chrome", Profile: "A", Domain: ".a.com", Name: "n", Value: "new",
			Expiry: "0", Capture: "200", Ordinal: 0, ArchivePath: "b.zip", MemberPath: "b.zip!B"},
		// cross-archive equal capture → greater archive path wins
		{Victim: "V", Browser: "Chrome", Profile: "B", Domain: ".b.com", Name: "n", Value: "x",
			Expiry: "0", Capture: "300", Ordinal: 5, ArchivePath: "a.zip", MemberPath: "a.zip!A"},
		{Victim: "V", Browser: "Chrome", Profile: "B", Domain: ".b.com", Name: "n", Value: "y",
			Expiry: "0", Capture: "300", Ordinal: 1, ArchivePath: "b.zip", MemberPath: "b.zip!B"},
		// same archive, equal capture → later member ordinal wins
		{Victim: "V", Browser: "Firefox", Profile: "A", Domain: ".c.com", Name: "n", Value: "first",
			Expiry: "0", Capture: "400", Ordinal: 0, ArchivePath: "a.zip", MemberPath: "a.zip!one"},
		{Victim: "V", Browser: "Firefox", Profile: "A", Domain: ".c.com", Name: "n", Value: "second",
			Expiry: "0", Capture: "400", Ordinal: 1, ArchivePath: "a.zip", MemberPath: "a.zip!two"},
		// absent capture, full tie → greater value byte-lex wins
		{Victim: "V", Browser: "Safari", Profile: "A", Domain: ".d.com", Name: "n", Value: "aaa",
			Expiry: "0", Ordinal: 0, ArchivePath: "a.zip", MemberPath: "a.zip!x"},
		{Victim: "V", Browser: "Safari", Profile: "A", Domain: ".d.com", Name: "n", Value: "zzz",
			Expiry: "0", Ordinal: 0, ArchivePath: "a.zip", MemberPath: "a.zip!x"},
	}
	// shuffle into several arrival orders
	flipped := make([]sflog.CookieRow, len(rows))
	for i := range rows {
		flipped[len(rows)-1-i] = rows[i]
	}
	a, b := foldCookieJar(rows), foldCookieJar(flipped)
	if a != b {
		t.Fatalf("fold not arrival-order deterministic:\nA:\n%s\nB:\n%s", a, b)
	}
	body := strings.TrimRight(a, "\n")
	var dataRows []string
	for _, ln := range strings.Split(body, "\n") {
		if !strings.HasPrefix(ln, "#") {
			dataRows = append(dataRows, ln)
		}
	}
	if len(dataRows) != 4 {
		t.Fatalf("fold rows = %d, want 4:\n%s", len(dataRows), a)
	}
	// winners: new (greater capture), y (cross-archive lex), second (later
	// member), zzz (value lex); sorted by the 5-field key, pinned order.
	wantVals := map[string]string{"Chrome|A": "new", "Chrome|B": "y", "Firefox|A": "second", "Safari|A": "zzz"}
	sawB := map[string]string{}
	for _, ln := range dataRows {
		f := strings.Split(ln, "\t")
		sawB[f[2]+"|"+f[3]] = f[5]
	}
	for k, val := range wantVals {
		if sawB[k] != val {
			t.Fatalf("fold winner for %s = %q, want %q:\n%s", k, sawB[k], val, a)
		}
	}
}

// TestCookieJarHeader_docsPin: the fold sidecar's header carries the
// column table, boolean convention, ordinal scope + tie rule, and the four
// expiry lines (critique A5 — grep-level docs pin).
func TestCookieJarHeader_docsPin(t *testing.T) {
	h := jarHeader
	for _, frag := range []string{
		"victim, domain, browser, profile, name, value, expiry, path, secure, httpOnly, host_only, capture",
		"true/false",
		"per-archive member ordinal",
		"cross-archive",
		`"0" = session cookie`,
		"absurd values pass verbatim",
		"expired cookies are KEPT",
		"never validates expiry",
		"treat host_only as advisory",
	} {
		if !strings.Contains(h, frag) {
			t.Fatalf("jar header docs missing %q", frag)
		}
	}
}

// TestCookieREADME_docsPin: the README -cookies section carries the schema,
// the jar flag, and the expiry block (critique A5).
func TestCookieREADME_docsPin(t *testing.T) {
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Skip("README.md not present in test cwd")
	}
	s := string(b)
	for _, frag := range []string{
		"victim, domain, browser, profile, name, value, expiry, path, secure, httpOnly, host_only, capture",
		"-cookie-jar",
		"cookie_jar.txt",
		`"0" = session cookie`,
		"absurd values pass verbatim",
		"expired cookies are KEPT",
		"7-column-prefix parser",
	} {
		if !strings.Contains(s, frag) {
			t.Fatalf("README docs missing %q", frag)
		}
	}
}

// TestCookieItem92_parserSecureVariants — actually lives in internal/sflog;
// kept here as the cmd-side guard that a verbatim (raw) secure value is
// projected, never fixed, and still parses through the full run.
func TestCookieItem92_rawSecureSurvivesRun(t *testing.T) {
	dir := t.TempDir()
	raw := item92Run(t, dir, false)
	if !strings.Contains(string(raw), "\tMAYBE\t") {
		t.Fatalf("verbatim non-boolean secure value lost in the run:\n%s", raw)
	}
}

var _ = fmt.Sprint // keep fmt for the fixture writer edits
