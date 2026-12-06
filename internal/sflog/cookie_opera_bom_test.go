package sflog

import (
	"path/filepath"
	"strings"
	"testing"
)

// --- HIGH-1: Opera GX Stable structural dir -----------------------------------

// cookieTSVOperaGX is five filter-matching rows (mirrors the Pegasus phantom
// pair's matched count) so the dedup pin can assert a clean 5-row keep.
const cookieTSVOperaGX = "" +
	".youtube.com\tTRUE\t/\tTRUE\t1755529506\tSID\tsxyz\n" +
	"accounts.google.com\tTRUE\t/\tTRUE\t0\tLSID\tt123\n" +
	"example.com\tFALSE\t/\tFALSE\t1700000000\temptyval\t\n" +
	".google.com\tTRUE\t/\tTRUE\t1755529506\tNID\tnid1\n" +
	"www.youtube.com\tTRUE\t/\tTRUE\t1755529506\tVISITOR\tv1\n"

func TestCookieVictimIDOperaGXStable(t *testing.T) {
	// Wrapper/machine/Browsers/Opera GX Stable/Default/Cookies.txt must key
	// to the machine dir — never to the browser folder as a phantom victim.
	got := cookieVictimID("/abs/pack.zip",
		"Pegasus Cloud/machineA/Browsers/Opera GX Stable/Default/Cookies.txt", 0)
	if got != "machineA" {
		t.Fatalf("cookieVictimID = %q, want machineA (Opera GX Stable must be structural)", got)
	}
}

func TestEngineCookieOperaGXStableDedup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	body := []byte(cookieTSVOperaGX)
	writeZipMembers(t, path, map[string][]byte{
		"machineA/Cookies/Opera GX Stable [Default].txt":        body,
		"machineA/Browsers/Opera GX Stable/Default/Cookies.txt": body,
	})
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	rows := eng.CookieRows()
	if len(rows) != 5 {
		t.Fatalf("CookieRows = %d, want 5 (byte-identical Opera GX Stable pair dedups once)", len(rows))
	}
	for _, r := range rows {
		if r.Victim == "Opera GX Stable" {
			t.Fatalf("phantom victim %q in row %+v", r.Victim, r)
		}
		if r.Victim != "machineA" {
			t.Fatalf("Victim = %q, want machineA", r.Victim)
		}
	}
	if stats.CookieEntries != 5 || stats.CookieVictims != 1 {
		t.Fatalf("stats CookieEntries=%d CookieVictims=%d, want 5/1", stats.CookieEntries, stats.CookieVictims)
	}
}

// --- HIGH-2: mid-file BOM in domain cell --------------------------------------

func TestParseCookieTSVMidFileDomainBOM(t *testing.T) {
	in := "google.com\tTRUE\t/\tTRUE\t0\tA\ta\n" +
		"\ufeffaccounts.google.com\tTRUE\t/\tTRUE\t0\tB\tb\n"
	rows, _, _ := parseCookieTSV([]byte(in))
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2: %+v", len(rows), rows)
	}
	if rows[1].Domain != "accounts.google.com" {
		t.Fatalf("Domain = %q, want accounts.google.com (U+FEFF stripped)", rows[1].Domain)
	}
	if strings.ContainsRune(rows[1].Domain, '\ufeff') {
		t.Fatalf("Domain still carries BOM: %q", rows[1].Domain)
	}
}

func TestEngineCookieDomainBOMBare(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	// Bare-cell BOM on google.com — must Match filter google.com and be kept.
	body := "other.com\tTRUE\t/\tTRUE\t0\tX\tx\n" +
		"\ufeffgoogle.com\tTRUE\t/\tTRUE\t0\tA\ta\n"
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Chrome_Default.txt": []byte(body),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""},
		CookieFilter: NewCookieDomainFilter([]string{"google.com"})}
	_, _ = runCookieEngine(t, eng, path)
	rows := eng.CookieRows()
	if len(rows) != 1 {
		t.Fatalf("CookieRows = %d, want 1 (BOM bare cell must match google.com): %+v", len(rows), rows)
	}
	if rows[0].Domain != "google.com" {
		t.Fatalf("Domain = %q, want google.com", rows[0].Domain)
	}
}

func TestEngineCookieDomainBOMSubdomain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	body := "google.com\tTRUE\t/\tTRUE\t0\tA\ta\n" +
		"\ufeffaccounts.google.com\tTRUE\t/\tTRUE\t0\tB\tb\n"
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Chrome_Default.txt": []byte(body),
	})
	eng := &Engine{Workers: 2, Passwords: []string{""},
		CookieFilter: NewCookieDomainFilter([]string{"google.com"})}
	_, _ = runCookieEngine(t, eng, path)
	rows := eng.CookieRows()
	if len(rows) != 2 {
		t.Fatalf("CookieRows = %d, want 2: %+v", len(rows), rows)
	}
	var sub string
	for _, r := range rows {
		if strings.Contains(r.Domain, "accounts") || strings.ContainsRune(r.Domain, '\ufeff') {
			sub = r.Domain
		}
	}
	if sub != "accounts.google.com" {
		t.Fatalf("subdomain Domain = %q, want accounts.google.com (no BOM)", sub)
	}
}
