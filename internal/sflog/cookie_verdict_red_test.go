package sflog

// RED pins for the incoming-features verdict round (2026-11-30). Each test
// must FAIL at base 358f029 for exactly its finding's acceptance criterion,
// then flip green as the fix lands.

import (
	"os"
	"path/filepath"
	"testing"
)

// TestVerdict2_malformed_rows_surfaced: a cookie TSV row without exactly 7
// tab columns is dropped with no counter and no issue (cookie.go:160-162) —
// silent data loss. The valid rows must still be kept, AND the malformed
// row's drop must be surfaced (issue/counter), not swallowed.
func TestVerdict2_malformed_rows_surfaced(t *testing.T) {
	dir := t.TempDir()
	body := "# Netscape HTTP Cookie File\n" +
		".example.com	TRUE	/	FALSE	1900000000	SID	s3cret\n" +
		".example.com	TRUE	/	FALSE	1900000001	theme	dark\n" +
		// 6 columns: a real-world truncated row.
		".example.com	TRUE	/	FALSE	1900000002	orphan\n"
	raw := zipBytesStore(t, map[string][]byte{
		// The credential member keeps the run's exit classification clean,
		// so at base the ONLY possible issue would be the malformed drop.
		"v/Passwords.txt":                     []byte("URL: https://cred.example.com/login\nUSER: u\nPASS: p\n"),
		"v/Cookies/Google Chrome_Default.txt": []byte(body),
	})
	path := filepath.Join(dir, "cookies.zip")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	eng := &Engine{Workers: 1, Passwords: []string{""}, CookieFilter: testFilter()}
	stats, _ := runCookieEngine(t, eng, path)
	if got := len(eng.CookieRows()); got != 2 {
		t.Fatalf("valid rows must survive the malformed sibling: %d row(s), want 2", got)
	}
	if len(stats.Issues) == 0 {
		t.Fatalf("malformed cookie row was dropped with no surfaced issue or counter (silent data loss)")
	}
}

// TestVerdict2_cr_only_lines: a file using CR-only line endings is one line
// to the parser (cookie.go:146 splits on \n), so every record but the last
// collapses into a single non-conforming line and is dropped. CR-only files
// must parse like LF/CRLF files.
func TestVerdict2_cr_only_lines(t *testing.T) {
	rows, _, _ := parseCookieTSV([]byte(
		".example.com\tTRUE\t/\tFALSE\t1900000000\tSID\ts3cret\r" +
			".example.com\tTRUE\t/\tFALSE\t1900000001\ttheme\tdark\r"))
	if len(rows) != 2 {
		t.Fatalf("CR-only file parsed as %d row(s), want 2 — CR-only line endings collapsed the records", len(rows))
	}
	if rows[0].Name != "SID" || rows[1].Name != "theme" {
		t.Fatalf("CR-only rows mis-parsed: %+v", rows)
	}
}

// TestVerdict4_midline_bom_comment: a BOM at the start of any line after the
// first bypasses the comment check (cookie.go:151 checks '#' before the
// per-column BOM strip at :162), so a BOM-prefixed comment line shaped like
// a data row is ingested as data. A line whose BOM is stripped must go
// through the same comment logic as a bare line.
func TestVerdict4_midline_bom_comment(t *testing.T) {
	body := "# Netscape HTTP Cookie File\n" +
		// BOM'd comment line carrying 7 tab-separated fields: at base it
		// slips past the '#' check and is ingested as a data row.
		"\ufeff# bogus\tseven\tcols\tto\tmimic\treal\trow\n" +
		".example.com\tTRUE\t/\tFALSE\t1900000000\tSID\ts3cret\n"
	rows, _, _ := parseCookieTSV([]byte(body))
	if len(rows) != 1 {
		t.Fatalf("BOM-prefixed comment line ingested as data: %d row(s), want 1 (%+v)", len(rows), rows)
	}
	if rows[0].Name != "SID" {
		t.Fatalf("wrong row kept: %+v", rows[0])
	}
}
