package main

// RED pins for the incoming-features verdict round (2026-11-30): the cookie
// sidecar writer's path-derived fields and the domain filter list's BOM
// handling. Each test must FAIL at base 358f029 for exactly its finding.

import (
	"archive/zip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// writeVerdict3TabZip builds a one-victim archive whose member folder name
// carries a literal TAB — legal inside zip member names — so the victim
// folder name flows raw into the sidecar's first TSV column.
func writeVerdict3TabZip(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	members := map[string]string{
		"v\tx/Passwords.txt":                     "URL: https://cred.example.com/login\nUSER: u\nPASS: p\n",
		"v\tx/Cookies/Google Chrome_Default.txt": ".example.com\tTRUE\t/\tFALSE\t1900000000\tSID\ts3cret\n",
	}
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

// readVerdictCookies reads the run's cookies sidecar.
func readVerdictCookies(t *testing.T, dir string) []string {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(dir, "out", "sfl_"+cookieStamp+"_cookies.txt"))
	if err != nil {
		t.Fatalf("cookies sidecar: %v", err)
	}
	return strings.Split(strings.TrimRight(string(got), "\n"), "\n")
}

// TestVerdict3_tsv_tab_escaping: the TSV writer (cookies.go:73) prints
// path-derived fields (Victim) verbatim, so a tab in a member folder name
// breaks the 7-column schema of every row under that victim. Tabs and
// newlines in path-derived fields must be escaped, not injected.
func TestVerdict3_tsv_tab_escaping(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeVerdict3TabZip(t, zipPath)
	filter := writeCookieFilterFile(t, dir, "example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	lines := readVerdictCookies(t, dir)
	if len(lines) != 1 {
		t.Fatalf("expected 1 matched row, got %d: %q", len(lines), lines)
	}
	// Item 92: 12 columns (first 7 unchanged); the victim field's tab must
	// still be escaped so the column count survives.
	if n := len(strings.Split(lines[0], "\t")); n != 12 {
		t.Fatalf("cookie TSV row has %d field(s), want 12 — path-derived tab must be escaped: %q", n, lines[0])
	}
}

// TestVerdict4_domain_list_bom: cookieDomainLines (cookies.go:41) does not
// strip a leading UTF-8 BOM, so the filter's first entry is inert
// (NewCookieDomainFilter keeps the BOM inside the domain token and it can
// never suffix-match). A BOM-prefixed list must behave like a bare one.
func TestVerdict4_domain_list_bom(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "logs.zip")
	writeCookieFixtureZip(t, zipPath) // hosts: .example.com ×2, .sub.example.com ×1
	// First entry carries the BOM; second entry suffix-matches only the
	// sub row. At base this yields 1 matched row; correct behavior is 3.
	filter := writeCookieFilterFile(t, dir, "\ufeffexample.com\nsub.example.com\n")
	cfg := cookieRunConfig(t, dir, zipPath, filter)
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	lines := readVerdictCookies(t, dir)
	if len(lines) != 3 {
		t.Fatalf("BOM-prefixed first domain entry is inert: %d matched row(s), want 3:\n%q", len(lines), lines)
	}
}
