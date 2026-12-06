//go:build unix

package main

// Item-64 (b) idle-reset pins: once a batch reaches its terminal outcome the
// ingested box resets to the idle state — ONLY the static `Waiting for next
// ingest…` line, no leftover file rows (2026-12-03 owner ask). The
// completion flip performs the reset with setFiles(nil) under the same
// displayMu hold as the row status, so no frame ever renders a terminal row
// over a still-listed box. The clean-batch reset is pinned pty-level by the
// INVERTED persistence arm in monitor_ingestedbox_pty_test.go
// (TestMonitorIngestedBoxPTY — RED-first there: the pre-(b) tree's DONE
// frames carried the names). This file pins the remaining outcome arms.
//
// RED shape: written against the pre-(b) tree these pins fail on the
// leftover names (ResetAfterFailedBatch / ResetAfterSkip: base's flip also
// emptied those arms, so they are green-guards by design and say so; the
// RED-carrying arm is the clean batch, inverted in the pty file).

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startResetMonitorPTYLatched starts a monitor pty over a 7-fixture watch
// dir (the TestMonitorIngestedBoxPTY crop shape) and returns the handles.
func startResetMonitorPTYLatched(t *testing.T, dir, watch string, extra ...string) (*exec.Cmd, func() string, <-chan struct{}) {
	t.Helper()
	args := append([]string{"-monitor", "300ms"}, extra...)
	args = append(args, watch)
	return startSFUMonitorPTY(t, dir, args, 80, 36)
}

// resetScreensIdle asserts every screen past the terminal flip shows the
// waiting line and no file rows, using the LAST replayed screen past the
// render ticks (never a wait-for-first-match — the DONE frame itself would
// satisfy a wait-for-match vacuously pre-(b)).
func resetScreensIdle(t *testing.T, label string, screens func() []string, names []string) {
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

// TestMonitorIngestedBoxPTYResetAfterPark: the park arm (2026-12-03 owner
// decision) ends the batch with ONE FAILED row and the members seen-marked;
// the flip must reset the box to the waiting line. green-guard: base's flip
// already emptied a failed batch (nil kept list) — it guards the reset
// covering the park arm, not a shape that exists at base.
func TestMonitorIngestedBoxPTYResetAfterPark(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// Labeled blocks with underscore hosts: the emit gate rejects them all
	// → the deterministic all-reject park class (exit 4, ONE final row).
	for i := 0; i < 3; i++ {
		name := fmt.Sprintf("combo%02d.txt", i)
		body := fmt.Sprintf("URL:https://bad_host_%02d.example\nUSER:a\nPASS:b\n", i)
		if err := os.WriteFile(filepath.Join(watch, name), []byte(strings.Repeat(body, 3)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd, snapshot, drained := startResetMonitorPTYLatched(t, dir, watch)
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
	// The batch ran and FAILED (park); the pre-list was published at start.
	wait("the RUNNING pre-list screen", func(f string) bool {
		return strings.Contains(f, "RUNNING") && strings.Contains(f, "Ingesting") && strings.Contains(f, "combo00.txt")
	})
	resetScreensIdle(t, "after the park flip", screens, []string{"combo00.txt", "combo01.txt", "combo02.txt", "Ingesting", "+ "})
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("PTY did not drain after Ctrl+C")
	}
	// Item 64 (d), live-binary byte check: the teardown stream must carry
	// the in-alt clear (ED2 + CUP-home + SGR reset) immediately before
	// ?1049l — the real binary's close path, not just the unit pin.
	raw := snapshot()
	clearIdx := strings.Index(raw, "\x1b[2J\x1b[H\x1b[0m\x1b[?1049l")
	leaveIdx := strings.Index(raw, "\x1b[?1049l")
	if leaveIdx < 0 || clearIdx < 0 || clearIdx+11 != leaveIdx {
		t.Fatalf("the live teardown stream must carry the in-alt clear immediately before ?1049l (leave@%d, clear@%d)", leaveIdx, clearIdx)
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}
}

// TestMonitorIngestedBoxPTYRestartCleanIdle: the #30 probe mechanics — a
// restart over a history DB holding one completed run renders the box
// idle-clean (the waiting line only, no stale rows replayed into the ACTIVE
// box; file rows belong to the run in progress). green-guard at base by
// design: the box is session-scoped and starts empty both trees; the guarded
// wrong shape (history replay seeding names at startup) does not exist — its
// RED is reachable only by overlay reconstruction, per monitor-pitfalls.
func TestMonitorIngestedBoxPTYRestartCleanIdle(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	hist := filepath.Join(dir, "hist")
	home := filepath.Join(dir, "home")
	for _, d := range []string{watch, hist, home} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	body := "https://site-a.example:alpha:secret-a\nhttps://site-b.example:bravo:secret-b\n"
	if err := os.WriteFile(filepath.Join(watch, "Passwords.txt"), []byte(strings.Repeat(body, 2)), 0o600); err != nil {
		t.Fatal(err)
	}
	// Session A: one clean ingest through the real binary, recording into
	// the scratch history dir (full HOME/XDG isolation). Empty config in
	// the workdir first (the pty harness writes the same file for session B).
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	oneshot := exec.Command(buildSFUE2E(t), "-config", filepath.Join(dir, "config.toml"),
		"-no-tui", "-no-update-check", "-history", "-history-path", hist,
		"-od", filepath.Join(dir, "lib"), watch)
	oneshot.Env = append(os.Environ(),
		"HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"XDG_DATA_HOME="+filepath.Join(home, ".local/share"),
		"XDG_CACHE_HOME="+filepath.Join(home, ".cache"),
		"XDG_STATE_HOME="+filepath.Join(home, ".local/state"))
	oneshot.Dir = dir
	if out, err := oneshot.CombinedOutput(); err != nil {
		t.Fatalf("session A one-shot failed: %v\n%s", err, out)
	}
	// Session B: the monitor over the SAME watch dir + history — the
	// precheck skips the recorded source, no batch runs, and the box must
	// render ONLY the waiting line across the idle ticks (never the
	// recorded fixture's name).
	cmd, snapshot, drained := startSFUMonitorPTY(t, dir, []string{
		"-monitor", "300ms", "-history-path", hist,
		"-od", filepath.Join(dir, "lib2"), watch}, 80, 36)
	screens := func() []string { return chunkScreens(snapshot(), 80, 36) }
	resetScreensIdle(t, "restart session", screens, []string{"Passwords.txt"})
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
