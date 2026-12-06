package main

// Round 13 review-lane C LOW-4: the sfu parity pin mirrored for sfl —
// every path the -json guard refuses, the badge guard refuses too, so the
// two sets cannot drift. Both arms share validateJSONOutTarget /
// validateBadgeTarget, so this covers the one-shot and the -monitor check.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBadgeProtectedCoversJSONGuard(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "Passwords.txt"),
		[]byte("URL: https://a.example\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pw := filepath.Join(dir, "pw.txt")
	if err := os.WriteFile(pw, []byte("secret1\nsecret2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := runConfig{Input: in, Password: pw, RunStamp: "20261123_kx3v9r"}
	for _, target := range []string{in, filepath.Join(in, "a.txt"), pw} {
		cfg.JSONOut = target
		if err := validateJSONOutTarget(cfg); err == nil {
			t.Fatalf("fixture: -json guard must refuse %q", target)
		}
		cfg.Badge = target // the guard early-returns with the flag off
		if err := validateBadgeTarget(cfg, cfg.RunStamp); err == nil {
			t.Errorf("badge guard accepts %q, which the -json guard refuses", target)
		}
		cfg.Badge = ""
	}
}
