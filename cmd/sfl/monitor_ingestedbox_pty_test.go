//go:build unix

package main

// The ingested box renders only in the live TTY frame: a pty e2e of the
// real binary — seven zips staged before launch. Item 64 (b), 2026-12-03
// owner ask: at the batch's DONE flip the box RESETS to the idle state —
// the DONE frame already shows the static `Waiting for next ingest…`
// line with NO file rows (the flipClear rides the status arm's
// displayMu hold, so no frame ever renders a terminal row over a
// still-listed box; sfl twin of the sfu reset). Under the 2026-12-02
// owner ruling (item 22) the box also titles `Ingesting` while the batch
// runs and lists each unit's name at its LAUNCH (launch-time listing;
// per-unit cadence pinned by TestMonitorIngestedBoxPTYLaunchListing
// below).
//
// Frame-diff round re-pin: the live frame may emit diff fragments (unchanged
// rows untouched), so every assertion reads the REPLAYED SCREEN after each
// emitted frame (chunkScreens over the ptyScreenModel), never a full-frame
// byte regex — the screen is what the old pins' frame text approximated.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMonitorIngestedBoxPTY: the real binary on a pty — seven zips staged
// before launch; the live frame must show the launch-time listing under
// Ingesting while the batch runs, and the DONE flip must RESET the box to
// the waiting-line idle state with no file rows (item 64 b).
func TestMonitorIngestedBoxPTY(t *testing.T) {
	r := newExitRun(t)
	dir := r.dir
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	var lastFour []string
	for i := 0; i < 7; i++ {
		name := fmt.Sprintf("dump%02d.zip", i)
		content := fmt.Sprintf("URL: https://d%02d.example\nUSER: u%d\nPASS: fixture\n", i, i)
		writeHistoryZip(t, filepath.Join(watch, name), "Passwords.txt", content)
		if i >= 3 {
			lastFour = append(lastFour, name)
		}
	}
	config := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(r.bin, "-config", config, "-no-update-check",
		"-history-path", filepath.Join(dir, "his.db"),
		"-o", r.out+"/", "-monitor", "300ms", watch)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+dir)
	snapshot, drained := startSFLMonitorPTY(t, cmd, 80, 36)

	screens := func() []string { return chunkScreens(snapshot(), 80, 36) }
	wait := func(label string, check func(string) bool) string {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		var last string
		for time.Now().Before(deadline) {
			got := screens()
			if len(got) > 0 {
				last = got[len(got)-1]
				for _, f := range got {
					if check(f) {
						return f
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("did not observe %s, last screen:\n%s", label, last)
		return ""
	}
	// Item 64 (b) idle reset: the first DONE-row screen must ALREADY show
	// the waiting-line idle box — flipClear rides the status arm's
	// displayMu hold, so no frame ever renders the DONE row over a
	// still-listed box (the atomically-co-located shape).
	doneScreen := wait("a DONE row", func(f string) bool { return strings.Contains(f, "DONE") })
	if !strings.Contains(doneScreen, "Waiting for next ingest") {
		t.Fatalf("the DONE frame must already show the idle waiting line (item 64 b reset):\n%s", doneScreen)
	}
	for _, gone := range append(lastFour, "+ 3 more", "dump06.zip") {
		if strings.Contains(doneScreen, gone) {
			t.Fatalf("the DONE frame must carry NO file rows (item 64 b idle reset), but %q is shown:\n%s", gone, doneScreen)
		}
	}
	// Reset persistence (inverts the 2026-12-02 persistence pin, re-pinned
	// for diff fragments): sleep past several 500ms render ticks, then the
	// LAST screen must STILL show the waiting line with no names — the box
	// stays idle through the post-DONE ticks, never resurrecting the batch.
	time.Sleep(1500 * time.Millisecond)
	var lastF string
	if got := screens(); len(got) > 0 {
		lastF = got[len(got)-1]
	}
	if lastF == "" {
		t.Fatal("no screen sampled after the DONE frame — the reset pin could not run")
	}
	if !strings.Contains(lastF, "Waiting for next ingest") || strings.Contains(lastF, "Ingested") ||
		strings.Contains(lastF, "dump06.zip") || strings.Contains(lastF, "+ ") {
		t.Fatalf("the box did not stay reset to the idle state across the post-DONE idle render ticks; last screen:\n%s", lastF)
	}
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

// TestMonitorIngestedBoxPTYDryRun: dry-run F2 stability pin (PASSES at base
// — coverage only, the launch-site gate itself is landed): a -monitor + -odr
// dry-run batch titles the box Ingesting while a run is in flight but NEVER
// lists the unit's name (nothing is ingested, so nothing is listed — the
// launch-site dry-run gate) and the box stays empty through the DONE flip
// and the idle ticks after (the session-seen mark keeps a second batch from
// running; sfl twin of the sfu dry-run pin).
func TestMonitorIngestedBoxPTYDryRun(t *testing.T) {
	r := newExitRun(t)
	dir := r.dir
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// 200k lines: the run spans several 500ms render ticks, so a mid-run
	// Ingesting frame is guaranteed (the gate-round sizing lesson).
	var big strings.Builder
	for i := 0; i < 200000; i++ {
		fmt.Fprintf(&big, "URL: https://b%05d.example\nUSER: u%05d\nPASS: fixture\n", i, i)
	}
	writeHistoryZip(t, filepath.Join(watch, "big.zip"), "Passwords.txt", big.String())
	writeHistoryZip(t, filepath.Join(watch, "sm1.zip"), "Passwords.txt",
		"URL: https://s.example\nUSER: u\nPASS: fixture\n")
	config := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// -odr replaces -o (they are mutually exclusive): same pipeline + stats,
	// no library writes.
	cmd := exec.Command(r.bin, "-config", config, "-no-update-check",
		"-history-path", filepath.Join(dir, "his.db"),
		"-odr", filepath.Join(dir, "drylib"),
		"-monitor", "300ms", watch)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+dir)
	snapshot, drained := startSFLMonitorPTY(t, cmd, 80, 36)

	screens := func() []string { return chunkScreens(snapshot(), 80, 36) }
	wait := func(label string, check func(string) bool) string {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		var last string
		for time.Now().Before(deadline) {
			got := screens()
			if len(got) > 0 {
				last = got[len(got)-1]
				for _, f := range got {
					if check(f) {
						return f
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("did not observe %s, last screen:\n%s", label, last)
		return ""
	}
	// (a) The dry-run batch still runs and titles the box Ingesting — but
	// names nothing (the launch-site add is dry-run gated).
	runScreen := wait("a RUNNING screen", func(f string) bool {
		return strings.Contains(f, "RUNNING") && strings.Contains(f, "Ingesting")
	})
	for _, name := range []string{"big.zip", "sm1.zip"} {
		if strings.Contains(runScreen, name) {
			t.Fatalf("a dry-run batch must never list a unit (F2), but %q is on the RUNNING screen:\n%s", name, runScreen)
		}
	}
	// (c) The DONE flip leaves the box idle: the static waiting text
	// (item 40, 2026-12-03 owner pick — item 31's breathing animation is
	// removed and the text keeps one fixed lighter color; display-only,
	// claims no data, so F2's name gate is untouched), never Ingesting,
	// and the idle ticks after never resurrect the names.
	wait("a DONE row", func(f string) bool { return strings.Contains(f, "DONE") })
	time.Sleep(2200 * time.Millisecond) // past several 500ms ticks
	var last string
	if got := screens(); len(got) > 0 {
		last = got[len(got)-1]
	}
	if last == "" {
		t.Fatal("no screen sampled after the DONE frame")
	}
	if !strings.Contains(last, "Waiting for next ingest") || strings.Contains(last, "Ingesting") {
		t.Fatalf("the post-DONE dry-run box must idle on the waiting text:\n%s", last)
	}
	for _, name := range []string{"big.zip", "sm1.zip"} {
		if strings.Contains(last, name) {
			t.Fatalf("a dry-run box must never list a unit (F2), but %q is on the idle screen:\n%s", name, last)
		}
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("PTY did not drain after Ctrl+C")
	}
	// (b) No fixture name on ANY byte of the whole session stream.
	if raw := snapshot(); strings.Contains(raw, "big.zip") || strings.Contains(raw, "sm1.zip") {
		t.Fatalf("a dry-run session must never name a staged unit anywhere on the stream")
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}
}

// TestMonitorIngestedBoxPTYLaunchListing: the launch-time listing pin
// (item 22, 2026-12-02 owner ruling). Two units staged before launch —
// the first carries enough lines that its run spans MANY 500ms render
// ticks, so a mid-batch frame is guaranteed (gate-round sizing: a 20k-line
// unit parsed in under a render tick on the fleet box and the whole
// two-unit batch fit between two ticks — the pin flipped a coin; 300k
// lines runs for seconds, several ticks of margin). While the FIRST
// unit's run is in flight, a RUNNING screen lists its dump00.zip under an
// `Ingesting` title — and NOT the second unit's name (the box fills per
// unit at each run's launch, never by pre-listing the whole batch at its
// completion). The second unit's name lands on a later frame listing
// both under `Ingesting`. Item 64 (b): the DONE flip resets the box, so
// the co-listed frame only exists mid-batch — the second unit is sized
// to span ≥1 render tick after its launch so that frame is
// deterministic.
func TestMonitorIngestedBoxPTYLaunchListing(t *testing.T) {
	r := newExitRun(t)
	dir := r.dir
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// dump00.zip: 300k lines — the run takes several seconds (gate-round
	// sizing: 20k parsed under one render tick and the whole batch fit
	// between two ticks), so the render ticker (500ms) draws RUNNING
	// frames while only this unit has launched.
	// dump01.zip: a second unit sized to span ≥1 500ms render tick AFTER
	// its launch — item 64 (b) resets the box at the flip, so the
	// co-listed frame only exists mid-batch and must be deterministic
	// (a one-line unit's launch-to-flip window fits between two ticks).
	var big strings.Builder
	for i := 0; i < 300000; i++ {
		fmt.Fprintf(&big, "URL: https://b%05d.example\nUSER: u%05d\nPASS: fixture\n", i, i)
	}
	writeHistoryZip(t, filepath.Join(watch, "dump00.zip"), "Passwords.txt", big.String())
	var mid strings.Builder
	for i := 0; i < 100000; i++ {
		fmt.Fprintf(&mid, "URL: https://c%05d.example\nUSER: u%05d\nPASS: fixture\n", i, i)
	}
	writeHistoryZip(t, filepath.Join(watch, "dump01.zip"), "Passwords.txt", mid.String())
	config := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(r.bin, "-config", config, "-no-update-check",
		"-history-path", filepath.Join(dir, "his.db"),
		"-o", r.out+"/", "-monitor", "300ms", watch)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+dir)
	snapshot, drained := startSFLMonitorPTY(t, cmd, 80, 36)

	screens := func() []string { return chunkScreens(snapshot(), 80, 36) }
	wait := func(label string, check func(string) bool) string {
		t.Helper()
		deadline := time.Now().Add(25 * time.Second)
		var last string
		for time.Now().Before(deadline) {
			got := screens()
			if len(got) > 0 {
				last = got[len(got)-1]
				for _, f := range got {
					if check(f) {
						return f
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("did not observe %s, last screen:\n%s", label, last)
		return ""
	}
	// While the first unit's run is in flight: Ingesting + dump00.zip,
	// never dump01.zip (it has not launched yet — per-unit cadence).
	runScreen := wait("the first unit's RUNNING screen", func(f string) bool {
		return strings.Contains(f, "RUNNING") && strings.Contains(f, "Ingesting") &&
			strings.Contains(f, "dump00.zip")
	})
	if strings.Contains(runScreen, "dump01.zip") {
		t.Fatalf("the first unit's RUNNING screen pre-listed the second unit (launch-time listing violation):\n%s", runScreen)
	}
	// The second unit's name appears on a later frame listing both units,
	// before the batch's DONE.
	wait("the second unit's name", func(f string) bool {
		return strings.Contains(f, "dump01.zip") && strings.Contains(f, "dump00.zip")
	})
	wait("a DONE row", func(f string) bool { return strings.Contains(f, "DONE") })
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
