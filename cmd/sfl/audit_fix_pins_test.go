package main

// Scrutizer deep-audit fold pins (2026-12-01 addendum, fixes 3a/4/5). Each
// pin is RED at base c48e803 and GREEN after its fix; the fix-1/2 pins live
// beside the code they pin (internal/history, internal/sflog).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func auditReplaceFile(t *testing.T, path, body string) {
	t.Helper()
	writeHistoryZip(t, path, "Passwords.txt", body)
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
}

// Audit fix 3a pin (Proof A verbatim): a lone .001 runs standalone, fails,
// and is RECORDED — the next poll's history-hit skip then MARKS it seen (the
// poison). When .002 arrives, the poisoned key keeps .001 filtered forever
// and .002 (a non-first part carries no set) pends alone: the set NEVER
// forms. After 3a the skip marks nothing, so .001 stays a candidate and the
// arriving .002 re-forms and re-runs the set.
func TestAuditSplitSetPartReplacementRerunsSet(t *testing.T) {
	newMonitorLoopHarness(t)
	watched := t.TempDir()
	parts := writeSplitZip(t, watched, "set.zip", "Passwords.txt",
		"URL: https://set-one.example\nUSER: u\nPASS: p\n", 2)
	head, tail := parts[0], parts[1]
	tailBytes, err := os.ReadFile(tail)
	if err != nil {
		t.Fatal(err)
	}
	// Phase 1: the head part alone. Remove the tail so the set is a
	// single-part standalone unit (complete) that runs and fails.
	if err := os.Remove(tail); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	tailArrived := false
	_, log := monitorHistorySession(t, cfg, func(log string) bool {
		if strings.Count(log, "run: end "+head) >= 2 {
			return true
		}
		if !tailArrived &&
			strings.Count(log, "run: end "+head) >= 1 &&
			strings.Count(log, "sweep: ") >= 2 {
			tailArrived = true
			// Phase 2: the tail arrives (original bytes, fresh mtime).
			// The head's identity stays stable — only its SEEN state
			// differs between base (marked) and fixed (unmarked).
			if err := os.WriteFile(tail, tailBytes, 0o644); err != nil {
				t.Error(err)
			}
			future := time.Now().Add(5 * time.Second)
			if err := os.Chtimes(tail, future, future); err != nil {
				t.Error(err)
			}
		}
		return false
	})
	if got := strings.Count(log, "run: start "+head); got < 2 {
		t.Errorf("an arriving .002 must re-form and re-run the set with .001: head runs=%d:\n%s", got, log)
	}
	if got := strings.Count(log, "run: start "+tail); got != 0 {
		t.Errorf(".002 must never run standalone as garbage: runs=%d:\n%s", got, log)
	}
}

// Audit fix 4 pin: after a password-miss park, REPLACING the archive at the
// same path re-runs it on the next poll without any password change — the
// path-keyed passwordSeen park must not suppress the new identity.
func TestAuditPasswordParkEvictsOnReplacement(t *testing.T) {
	newMonitorLoopHarness(t)
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	if err := os.WriteFile(cfg.Password, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(watched, "locked.zip")
	writeEncryptedRunZip(t, source, "fixture-password", "Passwords.txt",
		"URL: https://locked-one.example\nUSER: u\nPASS: p\n")
	replaced := false
	_, log := monitorHistorySession(t, cfg, func(log string) bool {
		if strings.Count(log, "run: end "+source) >= 2 {
			return true
		}
		if !replaced &&
			strings.Count(log, "run: end "+source) >= 1 &&
			strings.Count(log, "sweep: ") >= 2 {
			replaced = true
			writeEncryptedRunZip(t, source, "fixture-password", "Passwords.txt",
				"URL: https://locked-two.example\nUSER: u\nPASS: "+strings.Repeat("q", 40)+"\n")
			future := time.Now().Add(5 * time.Second)
			if err := os.Chtimes(source, future, future); err != nil {
				t.Error(err)
			}
		}
		return false
	})
	if got := strings.Count(log, "run: start "+source); got < 2 {
		t.Errorf("a replaced archive must re-run despite the password park: runs=%d:\n%s", got, log)
	}
}

// Audit fix 5 pin: a LITERAL wrong password (-p) records its hash; a restart
// with a corrected literal re-runs the archive (nil==nil was a permanent
// silent skip).
func TestAuditLiteralPasswordRetryAcrossSessions(t *testing.T) {
	newMonitorLoopHarness(t)
	watched := t.TempDir()
	source := filepath.Join(watched, "locked.zip")
	writeEncryptedRunZip(t, source, "fixture-password", "Passwords.txt",
		"URL: https://literal.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.Password = "wrongpass" // literal: not an existing file path
	// Per-session output dirs isolate each session's debug log (logDir
	// globs sfl_monitor_debug_*.log; two sessions in one dir collide).
	out1 := filepath.Join(t.TempDir(), "out1")
	out2 := filepath.Join(t.TempDir(), "out2")
	for _, dir := range []string{out1, out2} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg.OutputDir = out1
	_, log1 := monitorHistorySession(t, cfg, func(log string) bool {
		return strings.Count(log, "run: end "+source) >= 1
	})
	if got := strings.Count(log1, "run: start "+source); got != 1 {
		t.Fatalf("want exactly one first-session run:\n%s", log1)
	}
	// Restart with the corrected literal, same history DB.
	cfg.OutputDir = out2
	cfg.Password = "fixture-password"
	_, log2 := monitorHistorySession(t, cfg, func(log string) bool {
		return strings.Count(log, "run: end "+source) >= 1
	})
	if got := strings.Count(log2, "run: start "+source); got != 1 {
		t.Errorf("a corrected literal password must re-run the missed archive: runs=%d:\n%s", got, log2)
	}
}
