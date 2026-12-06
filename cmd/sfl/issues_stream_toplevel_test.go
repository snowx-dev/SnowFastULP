package main

// RED pins for the 2026-12-01 owner ruling, part 1: a TOP-LEVEL archive unit
// that failed to parse (a truncated/still-downloading container that is now
// stable, so it keeps its failure) streams EXACTLY ONE parse-error line into
// BOTH surfaces — the durable per-run sfl-issues-<stamp>.log and the live
// monitor tee. Per-credential gate rejects and nested member paths stay out
// (existing pins cover those sides).

import (
	"archive/zip"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTruncatedCredentialZip writes a valid one-member credential zip
// truncated to frac of its bytes: a top-level archive unit whose parse fails
// at the unreadable container directory.
func writeTruncatedCredentialZip(t *testing.T, dir string, frac float64) string {
	t.Helper()
	full := filepath.Join(dir, "full.zip")
	f, err := os.Create(full)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("Passwords.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("URL: https://a.example.com/\nUSER: u\nPASS: p\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "cut.zip")
	if err := os.WriteFile(src, raw[:int(float64(len(raw))*frac)], 0o600); err != nil {
		t.Fatal(err)
	}
	return src
}

func TestIssuesStreamTopLevelUnitParseFailureStreams(t *testing.T) {
	src := writeTruncatedCredentialZip(t, t.TempDir(), 0.6)
	h := newIssuesStreamHarness(t)
	tee := &bytes.Buffer{}
	h.iss.cfg.LiveIssues = tee
	if _, _, err := h.engine.Run(context.Background(), src, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	res := h.iss.Close()
	if res.Count != 1 || res.Path == "" {
		t.Fatalf("the top-level parse failure must stream exactly one line: %+v", res)
	}
	durable, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(durable); !strings.Contains(got, "parse-error\t"+src) {
		t.Fatalf("the durable issues log must carry the unit's parse-error line:\n%s", got)
	}
	if got := tee.String(); !strings.Contains(got, "parse-error\t"+src) {
		t.Fatalf("the live monitor tee must carry the same line:\n%s", got)
	}
}
