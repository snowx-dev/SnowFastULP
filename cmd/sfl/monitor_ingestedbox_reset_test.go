//go:build unix

package main

// Item-64 (b) idle-reset pins (sfl twin of cmd/sfu's reset file): the
// batch's DONE flip resets the ingested box to the idle state on every
// batch-terminal outcome — only the static `Waiting for next ingest…`
// line, no leftover file rows (2026-12-03 owner ask). The reset (flipClear)
// rides the status arm's displayMu hold, so no frame ever renders a
// terminal row over a still-listed box. The DONE-batch reset is pinned
// pty-level by the INVERTED persistence arm in monitor_ingestedbox_pty_test.go
// (TestMonitorIngestedBoxPTY — RED-first there: the pre-(b) tree's DONE
// frames carried the names, the exact inverse of the landed persistence
// arm). This file pins the remaining outcome arms.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// resetScreensIdleSfl polls the replayed screens until the LAST one shows
// the waiting line with no leftover names (last-frame discipline — never a
// wait-for-first-match, which a DONE frame satisfies vacuously).
func resetScreensIdleSfl(t *testing.T, label string, screens func() []string, names []string) {
	t.Helper()
	deadline := time.Now().Add(25 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		got := screens()
		if len(got) > 0 {
			last = got[len(got)-1]
			if strings.Contains(last, "Waiting for next ingest") {
				for _, n := range names {
					if strings.Contains(last, n) {
						t.Fatalf("%s: the box must show NO file rows after the reset, but %q renders:\n%s", label, n, last)
					}
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: never reached the waiting-line idle state; last screen:\n%s", label, last)
}

// TestMonitorIngestedBoxPTYResetAfterZeroYieldFailed: a corrupted archive
// unit fails its run with zero yield (read error class); the FAILED flip's
// default arm must reset the box to the waiting line. green-guard: base's
// flip already cleared a filesDone == 0 batch — it guards the reset
// covering the zero-yield arm under the restructured hold.
func TestMonitorIngestedBoxPTYResetAfterZeroYieldFailed(t *testing.T) {
	r := newExitRun(t)
	watch := filepath.Join(r.dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// A garbage .zip: discovery accepts the name, the run fails (no
	// usable zip structure, zero yield) → FAILED row, filesDone == 0.
	if err := os.WriteFile(filepath.Join(watch, "broken.zip"), []byte("this is not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(r.dir, "empty.toml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(r.bin, "-config", config, "-no-update-check",
		"-history-path", filepath.Join(r.dir, "his.db"),
		"-o", r.out+"/", "-monitor", "300ms", watch)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+r.dir)
	snapshot, drained := startSFLMonitorPTY(t, cmd, 80, 36)
	screens := func() []string { return chunkScreens(snapshot(), 80, 36) }
	wait := func(label string, check func(string) bool) {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		for time.Now().Before(deadline) {
			for _, f := range screens() {
				if check(f) {
					return
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("did not observe %s", label)
	}
	// sfl lists per-unit at launch: a zero-yield unit fails within
	// milliseconds of its run:start, so the RUNNING screen may not yet
	// carry the name (the co-listed frame is a tick race) — the RUNNING
	// row + Ingesting title is the deterministic mid-batch shape here.
	wait("a RUNNING screen with the Ingesting title", func(f string) bool {
		return strings.Contains(f, "RUNNING") && strings.Contains(f, "Ingesting")
	})
	resetScreensIdleSfl(t, "after the zero-yield FAILED flip", screens, []string{"broken.zip", "Ingesting"})
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("PTY did not drain after Ctrl+C")
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}
}

// TestMonitorIngestedBoxPTYRestartCleanIdleSfl: the #30 probe mechanics —
// a restart over a history DB holding one completed run renders the box
// idle-clean (the waiting line only, no stale rows replayed into the
// ACTIVE box). green-guard at base by design: the box is session-scoped
// and starts empty both trees; the guarded wrong shape (history replay
// seeding names at startup) does not exist — its RED is reachable only by
// overlay reconstruction, per monitor-pitfalls.
func TestMonitorIngestedBoxPTYRestartCleanIdleSfl(t *testing.T) {
	r := newExitRun(t)
	watch := filepath.Join(r.dir, "watch")
	hist := filepath.Join(r.dir, "hist")
	for _, d := range []string{watch, hist} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	content := "URL: https://site-a.example\nUSER: u1\nPASS: fixture\nURL: https://site-b.example\nUSER: u2\nPASS: fixture\n"
	writeHistoryZip(t, filepath.Join(watch, "Passwords.zip"), "Passwords.txt", strings.Repeat(content, 2))
	config := filepath.Join(r.dir, "empty.toml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Session A: one clean ingest through the real binary, recording into
	// the scratch history dir (full HOME/XDG isolation via newExitRun).
	oneshot := exec.Command(r.bin, "-config", config, "-no-update-check",
		"-history", "-history-path", filepath.Join(hist, "his.db"),
		"-o", r.out+"/a/", watch)
	oneshot.Dir = r.dir
	oneshot.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+r.dir)
	if out, err := oneshot.CombinedOutput(); err != nil {
		t.Fatalf("session A one-shot failed: %v\n%s", err, out)
	}
	// Session B: the monitor over the SAME watch dir + history — the
	// precheck skips the recorded source, no batch runs, and the box must
	// render ONLY the waiting line across the idle ticks (never the
	// recorded fixture's name).
	cmd := exec.Command(r.bin, "-config", config, "-no-update-check",
		"-history-path", filepath.Join(hist, "his.db"),
		"-o", r.out+"/b/", "-monitor", "300ms", watch)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+r.dir)
	snapshot, drained := startSFLMonitorPTY(t, cmd, 80, 36)
	screens := func() []string { return chunkScreens(snapshot(), 80, 36) }
	resetScreensIdleSfl(t, "restart session", screens, []string{"Passwords.zip"})
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("PTY did not drain after Ctrl+C")
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}
}
