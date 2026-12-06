package main

// -monitor review-fix pins (2026-11-22 round): an in-tree -badge target is a
// startup usage error, a failed -del keeps the unit unseen and the row
// FAILED, and ForcePlainTUI degrades the monitor TTY frame to plain
// snapshots exactly like the per-run TUI.

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/snowx-dev/SnowFastULP/internal/termctl"
)

// TestMonitorBadgeInWatchedTreeRefused: -badge inside (or on) the watched
// root is a usage error at startup — exit 2 before the loop, the badge file
// is never written, and the loop never starts. RED shape: the old code
// started the loop and let the first run write the badge into the tree.
func TestMonitorBadgeInWatchedTreeRefused(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	writeHistoryZip(t, filepath.Join(watched, "Passwords.zip"),
		"Passwords.txt", "URL: https://badge.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.Badge = filepath.Join(watched, "b.svg")
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(300 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr == nil {
		t.Fatalf("in-tree -badge must be refused at startup:\n%s", stderr)
	}
	var uerr *usageError
	if !errors.As(loopErr, &uerr) {
		t.Fatalf("want usage error, got %v", loopErr)
	}
	if !strings.Contains(loopErr.Error(), "overlaps protected directory") {
		t.Fatalf("expected pinned wording, got %v", loopErr)
	}
	if _, err := os.Stat(filepath.Join(watched, "b.svg")); !os.IsNotExist(err) {
		t.Fatalf("badge must not be written into the tree: stat err = %v", err)
	}
}

// TestMonitorBadgeUsageExitCodeE2E: the real binary exits 2 immediately on
// an in-tree -badge target (usage error class). Note: this would HANG
// against the unfixed code (the monitor loop never exits) — run it only in
// GREEN validation.
func TestMonitorBadgeUsageExitCodeE2E(t *testing.T) {
	r := newExitRun(t)
	watched := filepath.Join(r.dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryZip(t, filepath.Join(watched, "Passwords.zip"),
		"Passwords.txt", "URL: https://e2e.example\nUSER: u\nPASS: p\n")
	stderr, _, code := r.runSandboxed(t, "-monitor", "-badge", filepath.Join(watched, "b.svg"), watched)
	if code != 2 {
		t.Fatalf("exit = %d, want 2:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "overlaps protected directory") {
		t.Fatalf("stderr missing pinned wording:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(watched, "b.svg")); !os.IsNotExist(err) {
		t.Fatalf("badge must not be written into the tree: stat err = %v", err)
	}
}

// TestMonitorDelFailureStaysUnseenFailsRow: a failed -del must NOT mark the
// unit seen and must render the row FAILED, so the next poll re-evaluates it
// (its history record then lands in the session skip Σ) and its files stay
// visible. RED shape: the old order marked seen BEFORE the delete and only
// logged the failure — the row read DONE and the unit vanished silently.
func TestMonitorDelFailureStaysUnseenFailsRow(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "Passwords.zip")
	writeHistoryZip(t, src, "Passwords.txt",
		"URL: https://delfail.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	// Force the deletion to fail deterministically: an unlink needs write
	// permission on the parent, so a read-only watched dir fails the
	// -del while the run itself (read-only over the input) still succeeds
	// and records.
	if err := os.Chmod(watched, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(watched, 0o755) })
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(300 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130:\n%s", code, stderr)
	}
	if n := strings.Count(stderr, "sfl: -monitor: delete"); n != 1 {
		t.Fatalf("delete-failure lines = %d, want 1:\n%s", n, stderr)
	}
	if !strings.Contains(stderr, "FAILED") {
		t.Fatalf("failed -del row must render FAILED:\n%s", stderr)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source must stay on disk for the retry: %v", err)
	}
}

// TestMonitorForcePlainTUINoAltScreen: with ForcePlainTUI the monitor TTY
// frame degrades exactly like the per-run TUI — no alt-screen enter, plain
// snapshots instead. The control arm (no ForcePlainTUI) proves the TTY stub
// would have entered the alt screen, so the absence below is the fix, not a
// broken stub.
func TestMonitorForcePlainTUINoAltScreen(t *testing.T) {
	for _, forcePlain := range []bool{true, false} {
		forcePlain := forcePlain
		t.Run(map[bool]string{true: "plain", false: "tty"}[forcePlain], func(t *testing.T) {
			h := newMonitorLoopHarness(t)
			watched := t.TempDir()
			writeHistoryZip(t, filepath.Join(watched, "Passwords.zip"),
				"Passwords.txt", "URL: https://plain.example\nUSER: u\nPASS: p\n")
			cfg := monitorTestConfig(t, watched)
			cfg.ForcePlainTUI = forcePlain
			// Styled rendering stays SGR-free in-process (the established
			// od_tui_test idiom) — the assertion is the alt-screen enter,
			// a raw termctl write, not lipgloss bytes.
			lipgloss.SetColorProfile(termenv.Ascii)
			oldTTY, oldStderr, oldFile := stderrIsTTY, os.Stderr, stderrFile
			t.Cleanup(func() {
				stderrIsTTY, os.Stderr, stderrFile = oldTTY, oldStderr, oldFile
			})
			// stderrFile is a *os.File, so the fake TTY is a pipe; the
			// stderrIsTTY stub makes the frame think it is a terminal.
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			drained := make(chan string, 1)
			go func() {
				b, _ := io.ReadAll(r)
				drained <- string(b)
			}()
			os.Stderr, stderrFile = w, w
			stderrIsTTY = func() bool { return true }
			go h.stopBetweenBatches(300 * time.Millisecond)
			loopErr := runMonitor(cfg, 20*time.Millisecond)
			w.Close()
			out := <-drained
			r.Close()
			if loopErr != nil {
				t.Fatalf("runMonitor: %v", loopErr)
			}
			if code := <-h.exitCod; code != 130 {
				t.Fatalf("exit code = %d, want 130", code)
			}
			if forcePlain {
				if strings.Contains(out, termctl.AltScreenEnter) || strings.Contains(out, termctl.ANSIHideCursor) {
					t.Fatalf("ForcePlainTUI must not enter the alt screen:\n%q", out)
				}
				if !strings.Contains(out, "DONE") {
					t.Fatalf("plain snapshots must still render:\n%q", out)
				}
				return
			}
			if !strings.Contains(out, termctl.AltScreenEnter) {
				t.Fatalf("control: the TTY frame must enter the alt screen:\n%q", out)
			}
		})
	}
}
