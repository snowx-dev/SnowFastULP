package main

// Run-status UX pins (2026-11-30 owner spec): a run's row must key its
// verdict on TOP-LEVEL archive issues only. A nested member's password miss
// lands in the tmp issue log + debug and never tints the row; a top-level
// archive issue on a batch that carried data renders an orange DONE row with
// its stats; zero-data failures keep the red FAILED row. RED-validated:
// TestMonitorUnitIssueWithDataRendersOrangeDone failed against base
// (15f9a5b), which rendered FAILED 'password?' with the salvage cells.

import (
	"archive/zip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// writeOuterWithNested builds outer.zip holding a stored encrypted-inner
// member (raw inner.zip bytes) plus a plain credential member, the
// motivating shape: the top-level archive ingests while one nested member's
// password misses.
func writeOuterWithNested(t *testing.T, path string, innerBytes []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	w, err := zw.Create("inner.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(innerBytes); err != nil {
		t.Fatal(err)
	}
	w, err = zw.Create("Passwords.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("URL: https://good.example\nUSER: u\nPASS: p\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestMonitorUnitIssueWithDataRendersOrangeDone: a batch whose clean unit
// ingested (U counted) and whose second unit missed its TOP-LEVEL password
// renders DONE (orange) with the GREEN data shape (U: on the identity line,
// D/R/S/C below) and NO "password?" anywhere in the table (2026-12-05 owner
// ask, upstream issue #2: the amber DONE token already carries the verdict, the
// reason lives in the issue log + debug). RED at the pre-item-126 tip: the
// DONE data cell was the substituted reason, pushing U to its own line.
func TestMonitorUnitIssueWithDataRendersOrangeDone(t *testing.T) {
	watched := t.TempDir()
	good := filepath.Join(watched, "good.zip")
	writeHistoryZip(t, good, "Passwords.txt", "URL: https://good.example\nUSER: u\nPASS: p\n")
	locked := filepath.Join(watched, "locked.zip")
	writeEncryptedRunZip(t, locked, "fixture-password", "Passwords.txt", "URL: locked.example\nUSER: u\nPASS: p\n")

	cfg := monitorTestConfig(t, watched)
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	if err := os.WriteFile(cfg.Password, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var armed bool
	stderr, _ := monitorHistorySession(t, cfg, func(log string) bool {
		// Two-step stop: the fail: line logs microseconds before the row
		// renders — flip on the NEXT poll so the DONE row is on screen.
		if !strings.Contains(log, "fail: "+locked) {
			return false
		}
		if armed {
			return true
		}
		armed = true
		return false
	})
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if strings.Contains(plain, "FAILED") {
		t.Fatalf("a batch with ingested data must not render FAILED on a unit-level issue:\n%s", stderr)
	}
	if !regexp.MustCompile(`(?m)^ +[0-9]+ +[0-9:]+ +1 +[0-9.]+ ?[BKMGT]* +DONE [0-9:]+ +U:`).MatchString(plain) {
		t.Fatalf("want an orange DONE row with the green-DONE data shape (U: on the identity line):\n%s", stderr)
	}
	if strings.Contains(plain, "password?") {
		t.Fatalf("the typed reason must not render in the table (it lives in the issue log):\n%s", stderr)
	}
	if !strings.Contains(plain, "R:") {
		t.Fatalf("the batch's U/D/R stats must still render on the DONE row:\n%s", stderr)
	}
	// The orange DONE row's top-level issue is written to the run's durable
	// tmp issue log (contract unchanged: one line, same style).
	issueText := globLogDir(t, cfg, "sfl-issues-*.log")
	if !strings.Contains(issueText, locked) {
		t.Fatalf("the top-level password miss must land in the run issue log:\n%s", issueText)
	}
}

// TestMonitorNestedMemberMissNeverTintsDone: the motivating case — an
// archive that parses and ingests while ONE nested member's password misses.
// The row stays DONE (green: no reason cell), shows its U/D/R stats, and the
// nested miss lands in the run issue log + the debug log only. Guard pin:
// base already rendered DONE here via the salvage arm; this pins that the
// nested miss never regresses the row to FAILED or orange.
func TestMonitorNestedMemberMissNeverTintsDone(t *testing.T) {
	watched := t.TempDir()
	// The nested member: an encrypted inner zip the run's password list
	// cannot open (the motivating multi-GB pack shape, small).
	innerPath := filepath.Join(t.TempDir(), "inner.zip")
	writeEncryptedRunZip(t, innerPath, "ice", "victim/Passwords.txt", "URL: a.com\nUSER: u\nPASS: p\n")
	innerBytes, err := os.ReadFile(innerPath)
	if err != nil {
		t.Fatal(err)
	}
	outer := filepath.Join(watched, "outer.zip")
	writeOuterWithNested(t, outer, innerBytes)

	cfg := monitorTestConfig(t, watched)
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	if err := os.WriteFile(cfg.Password, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var armed bool
	stderr, log := monitorHistorySession(t, cfg, func(log string) bool {
		// Two-step stop: the fail: line logs microseconds before the row
		// renders — flip on the NEXT poll so the DONE row is on screen.
		if !strings.Contains(log, "fail: "+outer) {
			return false
		}
		if armed {
			return true
		}
		armed = true
		return false
	})
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if strings.Contains(plain, "FAILED") {
		t.Fatalf("a nested member's password miss must never fail the run row:\n%s", stderr)
	}
	if strings.Contains(plain, "password?") {
		t.Fatalf("a nested miss must not tint the DONE row orange:\n%s", stderr)
	}
	if !regexp.MustCompile(`(?m)^ +[0-9]+ +[0-9:]+ +1 +[0-9.]+ ?[BKMGT]* +DONE [0-9:]+ +U:`).MatchString(plain) {
		t.Fatalf("the ingested archive's stats must render on a green DONE row:\n%s", stderr)
	}
	issueText := globLogDir(t, cfg, "sfl-issues-*.log")
	// 2026-11-30 issues-stream ruling (dev/0.4): the stream carries only
	// top-level import failures — the nested miss is debug material and
	// must NOT reach the run issue log (the UnitIssue taxonomy drives the
	// row color; this filter drives the stream; the two are complementary).
	if strings.Contains(issueText, "outer.zip!inner.zip") {
		t.Fatalf("a nested member miss must never stream into the run issue log:\n%s", issueText)
	}
	if !globContains(t, cfg, "password-not-found") {
		t.Fatalf("the nested miss must leave a debug event:\n%s", log)
	}
}

// globLogDir returns the concatenated content of every logDir file matching
// pattern (the run artifacts live under the session debug dir).
func globLogDir(t *testing.T, cfg runConfig, pattern string) string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(logDir(cfg), pattern))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		return ""
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// globContains reports whether any logDir file contains substr.
func globContains(t *testing.T, cfg runConfig, substr string) bool {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(logDir(cfg), "*.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if strings.Contains(string(data), substr) {
			return true
		}
	}
	return false
}
