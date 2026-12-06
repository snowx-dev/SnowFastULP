//go:build unix

package main

// The Ingested box renders only in the live TTY frame: a pty e2e of the
// real binary under the 2026-12-02 owner ruling (item 22 — "Ingesting").
// Seven .txt fixtures staged before launch: while the batch runs, a
// RUNNING screen titles the box `Ingesting` and ALREADY lists the staged
// members (launch-time listing — the pre-list is the batch's
// post-recheck members, published at live.start). Item 64 (b), 2026-12-03
// owner ask: at the completion flip the box RESETS to the idle state — the
// DONE frame already shows the static `Waiting for next ingest…` line and
// NO file rows (the flip mutation rides the same displayMu hold as the row
// status, so no frame ever renders a terminal row over a still-listed
// box); a signaled mid-batch stop REPLACES the list with the interrupted
// run's actually-ingested subset — empty when nothing was accepted,
// 2026-12-03 owner ruling item 28.
//
// Frame-diff round re-pin: the live frame may emit diff fragments (unchanged
// rows untouched), so every assertion reads the REPLAYED SCREEN after each
// emitted frame (chunkScreens over the miniTerm model), never a full-frame
// byte regex — the screen is what the old pins' frame text approximated.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func TestMonitorIngestedBoxPTY(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	var lastFour []string
	for i := 0; i < 7; i++ {
		name := fmt.Sprintf("dump%02d.txt", i)
		content := fmt.Sprintf("https://site%02d.example:alpha:secret-%02d\n", i, i)
		if err := os.WriteFile(filepath.Join(watch, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if i >= 3 {
			lastFour = append(lastFour, name)
		}
	}
	cmd, snapshot, drained := startSFUMonitorPTY(t, dir, []string{"-monitor", "300ms", watch}, 80, 36)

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
	// Launch-time pin (item 22, 2026-12-02 owner ruling): a RUNNING screen
	// MUST title the box `Ingesting` and list the staged members — the
	// pre-list publishes at live.start, before the run resolves. Item 64
	// (c): 7 members at the wide body pack two-column, ALL seven visible
	// (capacity 8), no more line (RED at base: base cropped to END four
	// + `+ 3 more`).
	runScreen := wait("a RUNNING screen", func(f string) bool { return strings.Contains(f, "RUNNING") })
	if !strings.Contains(runScreen, "Ingesting") {
		t.Fatalf("a RUNNING screen must title the box Ingesting:\n%s", runScreen)
	}
	for _, want := range []string{"dump04.txt", "dump05.txt", "dump06.txt", "dump01.txt"} {
		if !strings.Contains(runScreen, want) {
			t.Fatalf("a RUNNING screen must list the staged members (launch-time listing, two-column capacity 8), missing %q:\n%s", want, runScreen)
		}
	}
	if strings.Contains(runScreen, "+ 3 more") {
		t.Fatalf("7 members wide must show all (capacity 8), no more line:\n%s", runScreen)
	}
	// Item 64 (b) idle reset: the first DONE-row screen must ALREADY show
	// the waiting-line idle box — the flip mutation rides the same
	// displayMu hold as the row status, so no frame ever renders the DONE
	// row over a still-listed box (the atomically-co-located shape).
	doneScreen := wait("a DONE row", func(f string) bool { return strings.Contains(f, "DONE") })
	if !strings.Contains(doneScreen, "Waiting for next ingest") {
		t.Fatalf("the DONE frame must already show the idle waiting line (item 64 b reset):\n%s", doneScreen)
	}
	for _, gone := range append(lastFour, "+ 3 more", "dump00.txt", "dump01.txt", "dump02.txt") {
		if strings.Contains(doneScreen, gone) {
			t.Fatalf("the DONE frame must carry NO file rows (item 64 b idle reset), but %q is shown:\n%s", gone, doneScreen)
		}
	}
	// Reset persistence (inverts the 2026-12-02 persistence pin, re-pinned
	// for diff fragments): sleep past several 300ms render ticks, then the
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
		strings.Contains(lastF, "dump06.txt") || strings.Contains(lastF, "+ ") {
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

// TestMonitorIngestedBoxPTYStoppedKeepsIngested: the 2026-12-03 owner ruling
// (item 28) — a monitor batch interrupted mid-ingest (SIGINT while the run
// had already ingested files) keeps the ingested names under the Ingested
// title on the STOPPED frame; a run that kept nothing still ends empty.
// RED-first at 83269bd: stopBatch cleared unconditionally (setFiles(nil)),
// so the STOPPED screen carried the row over BLANK slots and this pin
// failed exactly on the missing names, never on the row or the title.
func TestMonitorIngestedBoxPTYStoppedKeepsIngested(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// One big member holds the coalesced batch's run open and sits LAST in
	// the batch (the parse queue follows input order, so the four one-line
	// siblings complete in the first moments of the run — probe-verified:
	// all 5 members carry accepted evidence by the settle point). The
	// engine runs the batch as ONE run over all members; the kept-list
	// derivation reads the engine's per-source accepted evidence, so the
	// assertion pins the END four (unambiguously ingested) and never the
	// more-count of the STOPPED screen. Sized to 800k lines: still big
	// enough that the parse is mid-flight at the signal (the fraction wait
	// plus the 1s settle land well before completion), small enough that
	// the interrupted run's drain reliably beats termctl.InterruptGrace's
	// 5s force-exit even under -race + battery load (the 4M-line sizing
	// could lose that race; the pre-list starvation green-run.log showed
	// is covered by the 60s waits below).
	var big strings.Builder
	for i := 0; i < 800000; i++ {
		fmt.Fprintf(&big, "https://b%06d.example:alpha:secret-%06d\n", i, i)
	}
	if err := os.WriteFile(filepath.Join(watch, "dump04.txt"), []byte(big.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var endFour []string
	for i := 0; i <= 3; i++ {
		name := fmt.Sprintf("dump%02d.txt", i)
		content := fmt.Sprintf("https://site%02d.example:alpha:secret-%02d\n", i, i)
		if err := os.WriteFile(filepath.Join(watch, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if i >= 1 {
			endFour = append(endFour, name)
		}
	}
	endFour = append(endFour, "dump04.txt")
	cmd, snapshot, drained := startSFUMonitorPTY(t, dir, []string{"-monitor", "300ms", watch}, 80, 36)

	screens := func() []string { return chunkScreens(snapshot(), 80, 36) }
	wait := func(label string, check func(string) bool) string {
		t.Helper()
		// 60s (not the 25s default) for BOTH the pre-list and fraction
		// waits: under a concurrent full-battery load the wait chain can
		// starve at any link — the pre-list wait already expired once at
		// 25s (round evidence green-run.log). The deadline only ever
		// bites on failure paths.
		deadline := time.Now().Add(60 * time.Second)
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
	// Launch-time pre-list (item 22): the RUNNING frame titles Ingesting and
	// lists the staged members (five names — they fit the box's five slots,
	// no crop line yet).
	pre := wait("the RUNNING pre-list screen", func(f string) bool {
		return strings.Contains(f, "RUNNING") && strings.Contains(f, "Ingesting") &&
			strings.Contains(f, "dump04.txt")
	})
	for _, want := range endFour {
		if !strings.Contains(pre, want) {
			t.Fatalf("the RUNNING pre-list screen must list the staged members, missing %q:\n%s", want, pre)
		}
	}
	// Wait until the run is mid-ingest: a RUNNING frame with a non-zero
	// parse fraction guarantees accepted-line evidence exists (the engine's
	// per-source outcome ticks per accepted line DURING parse).
	pctRe := regexp.MustCompile(`(\d+(?:\.\d+)?)%`)
	// 60s deadline (not the 25s default): under a concurrent full-battery
	// load the interrupted run's unwind can starve well past 25s before the
	// STOPPED frame renders; the deadline only ever bites on failure paths.
	stoppedWait := func(label string, check func(string) bool) string {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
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
	wait("a RUNNING screen with a non-zero parse fraction", func(f string) bool {
		m := pctRe.FindStringSubmatch(ansi.Strip(f))
		if m == nil {
			return false
		}
		pct, err := strconv.ParseFloat(m[1], 64)
		return err == nil && pct > 0
	})
	// Short settle (was 1s): at 800k lines the whole bare parse runs ~1.3s,
	// so the signal must land EARLY in the flight or the batch completes
	// first and no STOPPED row can ever render (the base A/B failed on the
	// timeout, not the names, at the old 1s settle). The fraction>0 wait
	// already guarantees accepted evidence: the four one-line siblings
	// precede dump04 in the parse queue, and dump04 itself is well past its
	// first percent when the frame renders — all 5 members carry evidence
	// by the signal.
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	// The STOPPED screen must carry the row AND the ingested names on the
	// SAME replayed screen: at base the box was cleared (blank slots), so
	// this conjunction fails exactly on the names. A post-DONE signal can
	// never render a STOPPED row (the idle ctx arm breaks poll without
	// stopBatch), so a mis-timed landing fails loud on this wait — it can
	// never pass spuriously.
	stopped := stoppedWait("the STOPPED screen with the kept names", func(f string) bool {
		if !strings.Contains(f, "STOPPED") || !strings.Contains(f, "Ingested") {
			return false
		}
		for _, want := range endFour {
			if !strings.Contains(f, want) {
				return false
			}
		}
		return true
	})
	for _, want := range endFour {
		if !strings.Contains(stopped, want) {
			t.Fatalf("the STOPPED screen must keep the ingested names, missing %q:\n%s", want, stopped)
		}
	}
	select {
	case <-drained:
	case <-time.After(20 * time.Second):
		t.Fatal("PTY did not drain after Ctrl+C")
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}
}

// TestMonitorIngestedBoxPTYDryRun: dry-run F2 stability pin (PASSES at base
// — coverage only, the gate itself is landed): a -monitor + -odr dry-run
// batch titles the box Ingesting while the run is in flight but NEVER lists
// the staged members (nothing is written, so nothing is listed — the
// pre-list gate, cmd/sfu/monitor.go's monDryRun arm) and the box stays
// empty through the DONE flip and the idle ticks after (the session-seen
// mark keeps a second batch from running).
func TestMonitorIngestedBoxPTYDryRun(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// 100k lines: the parse spans several 300ms render ticks, so a mid-run
	// Ingesting frame is guaranteed (the gate-round lesson: a 20k-line run
	// fit BETWEEN two ticks and the frame became a coin flip).
	var big strings.Builder
	for i := 0; i < 100000; i++ {
		fmt.Fprintf(&big, "https://b%05d.example:alpha:secret-%05d\n", i, i)
	}
	if err := os.WriteFile(filepath.Join(watch, "big.txt"), []byte(big.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sm1.txt", "sm2.txt"} {
		if err := os.WriteFile(filepath.Join(watch, name), []byte("https://site.example:alpha:secret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd, snapshot, drained := startSFUMonitorPTY(t, dir, []string{
		"-monitor", "300ms", "-odr", filepath.Join(dir, "drylib"), watch}, 80, 36)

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
	// names nothing (the pre-list publish is dry-run gated).
	runScreen := wait("a RUNNING screen", func(f string) bool {
		return strings.Contains(f, "RUNNING") && strings.Contains(f, "Ingesting")
	})
	for _, name := range []string{"big.txt", "sm1.txt", "sm2.txt"} {
		if strings.Contains(runScreen, name) {
			t.Fatalf("a dry-run batch must never list a member (F2), but %q is on the RUNNING screen:\n%s", name, runScreen)
		}
	}
	// (c) The DONE flip leaves the box idle: the static waiting text
	// (item 40, 2026-12-03 owner pick — item 31's breathing animation is
	// removed and the text keeps one fixed lighter color; display-only,
	// claims no data, so F2's name gate is untouched), never Ingesting,
	// and the idle ticks after never resurrect the names.
	wait("a DONE row", func(f string) bool { return strings.Contains(f, "DONE") })
	time.Sleep(1500 * time.Millisecond)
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
	for _, name := range []string{"big.txt", "sm1.txt", "sm2.txt"} {
		if strings.Contains(last, name) {
			t.Fatalf("a dry-run box must never list a member (F2), but %q is on the idle screen:\n%s", name, last)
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
	if raw := snapshot(); strings.Contains(raw, "big.txt") ||
		strings.Contains(raw, "sm1.txt") || strings.Contains(raw, "sm2.txt") {
		t.Fatalf("a dry-run session must never name a staged member anywhere on the stream")
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}
}
