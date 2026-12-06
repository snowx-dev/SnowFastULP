//go:build unix

package main

// Monitor iteration 2 behavior pins: title Σ badges + skipped counter (#4,
// #2), RUNNING step label (#1), TTY-styled frames with zero-ANSI pipes
// (#3), ctrl+c footer hint (#5), the per-unit -del safeguard (#6), session
// debug coverage (#14), the exit summary line (#11), and the sweep countdown
// decrementing through the failed-batch pace sleep (#10, pty).

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
	"golang.org/x/sys/unix"
)

func writeFailedFixture(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	// Only rejects: the run exits 4 (nothing parsed) — the monitor's FAILED
	// retry class.
	if err := os.WriteFile(path, []byte("garbage line one\ngarbage line two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// waitGone/waitStays moved to monitor_helper_test.go (untagged — the
// portable coalescing pins use them too).
// #2: history-skipped files never render a table row but ARE counted — and
// the skip leaves a debug trace (the invisible-skip fix).
func TestMonitorSkippedFilesNoRowButCounted(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "done.txt")

	// Record the fixture in history via a one-shot run over the same fresh
	// database (monitorCmd passes -history-path under dir).
	if _, _, code := runMonitorOnce(t, dir, "-history", watch); code != 0 {
		t.Fatalf("one-shot record run exited %d", code)
	}
	if got := len(sfuOutputs(t, dir)); got != 1 {
		t.Fatalf("one-shot outputs = %d, want 1", got)
	}

	p := startMonitorSession(t, dir, "-history", "-monitor", "1s", "-debug", watch)
	// The stability gate holds a pre-existing file ~3s before approval.
	time.Sleep(4500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	out := p.stderr.String()
	if strings.Contains(out, "time      files") || strings.Contains(out, "RUNNING") || strings.Contains(out, "DONE") {
		t.Fatalf("history-skipped file rendered a table row:\n%s", out)
	}
	if !strings.Contains(out, "1 file skipped") {
		t.Fatalf("exit summary missing '1 file skipped':\n%s", out)
	}
	if got := len(sfuOutputs(t, dir)); got != 1 {
		t.Fatalf("monitor ran the skipped file again: %d outputs, want 1: %v", got, sfuOutputs(t, dir))
	}

	// Debug coverage (#14): the skip is logged at loop level, with poll and
	// session-summary lines around it.
	log := findSessionDebugLog(t, dir)
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	d := string(data)
	for _, want := range []string{
		"poll: discovered=",
		"skip: ",
		"monitor: interrupted",
		"session summary runs=0 unique=0 dupes=0 rejected=0 removed=0 skipped=1",
	} {
		if !strings.Contains(d, want) {
			t.Fatalf("session debug log missing %q:\n%s", want, d)
		}
	}
}

// #6 (non-history arm), coalesced (2026-11-30) — M01 middle path (2026-11-30
// owner decision, supersedes the mon-coalesce batch-parity reading): a
// coalesced -monitor -del batch deletes only members with actual accepted
// output. The all-reject member is recorded rejected-seen (never completed)
// and RETAINED on disk — under the per-file cadence it stayed FAILED and
// kept its file; under batch parity it was recorded completed + deleted.
// A WHOLE-batch all-reject run still fails and keeps every file
// (TestMonitorAllFailedZeroYieldPublishesNothing).
func TestMonitorDelCoalescedMixedBatchRetainsRejectedMember(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	clean := writeMonitorFixture(t, watch, "clean.txt")
	rej := writeFailedFixture(t, watch, "bad.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-del", "-debug")
	waitGone(t, clean, 15*time.Second)
	// The rejected member survives its batch (retention): it must not
	// vanish, and the debug log must name the retention — never a
	// "del: removed" for it.
	waitDebugLog(t, dir, "skip: "+rej+" rejected before (history) — file kept", 30*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	dlog := findSessionDebugLog(t, dir)
	data, err := os.ReadFile(dlog)
	if err != nil {
		t.Fatal(err)
	}
	dbg := string(data)
	// One coalesced run; only the accepted member deletes (the reduced-
	// candidate filter), no failures.
	if got := strings.Count(dbg, "batch: run end exit=0"); got != 1 {
		t.Fatalf("batch runs = %d, want 1:\n%s", got, dbg)
	}
	if got := strings.Count(dbg, "del: removed"); got != 1 {
		t.Fatalf("del: removed lines = %d, want 1 (the accepted member only):\n%s", got, dbg)
	}
	if strings.Contains(dbg, "del: removed "+rej) {
		t.Fatalf("the all-reject member must never be deleted:\n%s", dbg)
	}
	if strings.Contains(dbg, "del: FAILED") {
		t.Fatalf("a clean coalesced batch must not fail its deletes:\n%s", dbg)
	}
	out := p.stderr.String()
	if strings.Contains(out, "FAILED") {
		t.Fatalf("mixed batch must be a clean DONE row under coalescing:\n%s", out)
	}
	// Exit summary (#11): one member ingested (the accepted one), the
	// rejected member accounted as skipped, the batch's U/D/R folded once
	// (U2/D1 from clean + R2 from the reject member = R3).
	for _, want := range []string{"COMPLETE", "1 file ingested", "1 file skipped", "Unique   2", "duplicates", "rejected"} {
		if !strings.Contains(out, want) {
			t.Fatalf("exit summary missing %q:\n%s", want, out)
		}
	}
}

// M-3 (2026-11-29, mirror of the sfl addendum in monitor-mode.md), coalesced
// reading (2026-11-30): with one run per batch, a clean + garbage-member
// batch is a DONE row (the run exits 0; the whole-batch FAILED shapes never
// carry data — the engine's transactional output aborts) — and its
// top-of-table subtitle must publish with the batch's folded U/D/R. An
// all-FAILED zero-yield batch must NOT publish a subtitle (published.done
// stays 0).
func TestMonitorMixedBatchPublishesSubtitle(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "clean.txt")
	writeFailedFixture(t, watch, "bad.txt")

	raw, code := captureMonitorPTY(t, dir, []string{"-monitor", "1s", watch}, 80, "DONE", time.Second)
	if code != 130 {
		t.Fatalf("monitor exit = %d, want 130", code)
	}
	_, alt, opened := strings.Cut(raw, "\x1b[?1049h")
	live, final, closed := strings.Cut(alt, "\x1b[?1049l")
	if !opened || !closed {
		t.Fatalf("missing alternate-screen enter/leave: %q", raw)
	}
	strip := regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
	plain := func(s string) string { return strip.ReplaceAllString(s, "") }
	if strings.Contains(plain(live), "FAILED") {
		t.Fatalf("mixed batch must not render FAILED under coalescing:\n%s", plain(live))
	}
	// monitorFixtureLines yields U2/D1/R1; the garbage member adds R2:
	// published u2/d1/r3 → unique 2 (33%). The subtitle lives only in the
	// live alt-screen frame; the post-leave segment is the exit summary,
	// which carries the same numbers as "Unique   2".
	const want = "unique 2 (33%)"
	if !strings.Contains(plain(live), want) {
		t.Errorf("coalesced DONE live frame missing subtitle %q:\n%s", want, plain(live))
	}
	if !strings.Contains(plain(final), "Unique   2") {
		t.Errorf("exit summary missing Unique 2:\n%s", plain(final))
	}
}

// The all-FAILED zero-yield arm: zero files → nothing published, no subtitle.
// Redundant with the published.done == 0 gate below monitorSubtitle, but it
// pins the fail-branch publish against ever dropping the files > 0 guard.
func TestMonitorAllFailedZeroYieldPublishesNothing(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFailedFixture(t, watch, "only-bad.txt")

	raw, code := captureMonitorPTY(t, dir, []string{"-monitor", "1s", watch}, 80, "FAILED", 2*time.Second)
	if code != 130 {
		t.Fatalf("monitor exit = %d, want 130", code)
	}
	_, alt, opened := strings.Cut(raw, "\x1b[?1049h")
	live, _, closed := strings.Cut(alt, "\x1b[?1049l")
	if !opened || !closed {
		t.Fatalf("missing alternate-screen enter/leave: %q", raw)
	}
	plain := regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`).ReplaceAllString(live, "")
	if !strings.Contains(plain, "FAILED") {
		t.Fatalf("no FAILED row in the live frame:\n%s", plain)
	}
	if strings.Contains(plain, "unique ") {
		t.Errorf("zero-yield FAILED batch must publish no subtitle:\n%s", plain)
	}
}

func TestMonitorFailureReasonAndDeferredDiagnostic(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFailedFixture(t, watch, "rejected.txt")

	raw, code := captureMonitorPTY(t, dir, []string{"-monitor", "1s", watch}, 80, "FAILED", 0)
	if code != 130 {
		t.Fatalf("monitor exit = %d, want 130", code)
	}
	_, alt, opened := strings.Cut(raw, "\x1b[?1049h")
	live, final, closed := strings.Cut(alt, "\x1b[?1049l")
	if !opened || !closed {
		t.Fatalf("missing alternate-screen enter/leave: %q", raw)
	}
	strip := regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
	// Park class (2026-12-03): the all-reject fixture exits 4 with every
	// read line rejected — the row carries the parameterized park reason,
	// in both the live and final table. The capture runs at 80 cols where
	// the data cell budget is 18 cells, so the reason renders clipped
	// ("not ULP format (0…" — full "(0/N lines parsed)" from ~136 cols up,
	// the existing ansi.Truncate contract); the pin anchors on the
	// width-independent prefix.
	row := regexp.MustCompile(`FAILED [0-9:]+ +not ULP format \(0`)
	if !row.MatchString(strip.ReplaceAllString(live, "")) || !row.MatchString(strip.ReplaceAllString(final, "")) {
		t.Error("FAILED data cell should carry the park reason (not ULP format) in both the live and final table")
	}
	const detail = "sfu: no line parsed: every read line was rejected"
	if strings.Contains(live, detail) || !strings.Contains(final, detail) {
		t.Error("full failure diagnostic must print only after leaving the alternate screen")
	}
}

// #6 (history arm + first-sight skip delete): a recorded clean unit is
// deleted via the staged-deletion helpers; a history-skipped unit is also
// deleted under -monitor -del (first-sight purge) and counted in the
// skipped badge.
func TestMonitorDelSkippedDeleted(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	done := writeMonitorFixture(t, watch, "done.txt")
	if _, _, code := runMonitorOnce(t, dir, "-history", watch); code != 0 {
		t.Fatalf("one-shot record run exited %d", code)
	}
	// B has DIFFERENT content: byte-equal fixtures share a history
	// fingerprint, and -monitor implies history — the second file would be
	// a legitimate skip, never a run to delete.
	fresh := writeMonitorFixtureB(t, watch, "new.txt")

	p := startMonitorSession(t, dir, "-history", "-monitor", "1s", "-del", watch)
	waitGone(t, fresh, 15*time.Second)
	waitGone(t, done, 15*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	if _, err := os.Stat(done); !os.IsNotExist(err) {
		t.Fatalf("history-skipped unit still present under -monitor -del: %v", err)
	}
	out := p.stderr.String()
	if !strings.Contains(out, "1 file skipped") || !strings.Contains(out, "Runs     1 run · 1 file ingested") {
		t.Fatalf("exit summary missing skipped+runs:\n%s", out)
	}
}

// #4 + #5 + #3 + 2026-11-22 rework: the per-counter percented subtitle,
// the header's skip badge, the LEFT-aligned ctrl+c hint (mirroring the
// right-aligned open-source tagline), the title rule under the header
// block, TTY styling vs the zero-ANSI plain path.
func TestMonitorFrameTotalsAndTTYStyling(t *testing.T) {
	old := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)

	tot := &monTotals{}
	tot.addBatch()
	tot.publish(2, 1, 1)
	tot.addSkipped(3)
	tbl := monitortable.New()
	tbl.Start(1, 10)
	lines := monitorFrameLines(termWidth(), tbl, time.Now().Add(-time.Minute), time.Now().Add(30*time.Second), tot, false, true, nil)
	styled := strings.Join(lines, "\n")
	if !regexp.MustCompile(`\x1b\[`).MatchString(styled) {
		t.Fatalf("TTY frame carries no styling:\n%s", styled)
	}
	// The session Σ is the per-counter subtitle directly under the MONITOR
	// header, one segment per counter with its share of the session Σ
	// (u+d+r: 50% / 25% / 25%), no "total:" prefix.
	var subIdx, hdrIdx = -1, -1
	for i, ln := range lines {
		if strings.Contains(ln, "MONITOR") {
			hdrIdx = i
		}
		if strings.Contains(ln, "unique 2 (50%)") {
			subIdx = i
		}
	}
	if hdrIdx < 0 || subIdx < 0 {
		t.Fatalf("frame missing MONITOR header or the percented subtitle:\n%s", styled)
	}
	if subIdx != hdrIdx+1 {
		t.Fatalf("subtitle is not the line directly under the header:\n%s", styled)
	}
	if !strings.Contains(lines[subIdx], mutedStyle.Render("unique 2 (50%) · dupes 1 (25%) · rejected 1 (25%)")) {
		t.Errorf("subtitle text must be muted: %q", lines[subIdx])
	}
	if want := "unique 2 (50%) · dupes 1 (25%) · rejected 1 (25%)"; !strings.Contains(lines[subIdx], want) {
		t.Fatalf("subtitle missing the per-counter segments:\nwant %q\n%s", want, styled)
	}
	if strings.Contains(styled, "total:") {
		t.Fatalf("subtitle still carries the total: prefix:\n%s", styled)
	}
	if strings.Contains(lines[hdrIdx], "unique 2") {
		t.Fatalf("header still carries the session Σ badge:\n%s", lines[hdrIdx])
	}
	if !strings.Contains(styled, "skipped 3") {
		t.Fatalf("header missing the skipped badge:\n%s", styled)
	}
	if !strings.Contains(styled, "ctrl+c to quit") {
		t.Fatalf("TTY frame missing the ctrl+c hint:\n%s", styled)
	}
	// The muted title rule sits between the subtitle and the blank above
	// the box: one full-width ─ family line at the frame's indent.
	ansi := regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
	ruleIdx := -1
	for i := subIdx + 1; i < len(lines); i++ {
		plain := strings.TrimRight(ansi.ReplaceAllString(lines[i], ""), " ")
		trimmed := strings.TrimPrefix(plain, indentSpace)
		if trimmed != "" && strings.Trim(trimmed, "─") == "" {
			ruleIdx = i
			break
		}
	}
	if ruleIdx < 0 {
		t.Fatalf("frame missing the title rule under the header block:\n%s", styled)
	}
	if ruleIdx != subIdx+1 {
		t.Fatalf("title rule is not directly under the subtitle:\n%s", styled)
	}
	if rw, bw := tuiVisibleWidth(lines[ruleIdx]), leftPad+contentWidth(termWidth()); rw != bw {
		t.Fatalf("title rule width %d ≠ box content width at the indent %d:\n%s", rw, bw, styled)
	}
	// ctrl+c hint LEFT-aligned at the frame's shared indent — the mirror of
	// the footer's right-aligned open-source tagline, not a right-flushed
	// line (2026-11-22 feedback). The frame ends with the footer block
	// (blank, line1, line2) and the hint last.
	hintIdx, footIdx := len(lines)-1, len(lines)-3
	if !strings.Contains(lines[hintIdx], "ctrl+c to quit") {
		t.Fatalf("hint is not the frame's last line:\n%s", styled)
	}
	if !strings.HasPrefix(lines[hintIdx], indentSpace) {
		t.Fatalf("hint is not left-aligned at the frame indent:\n%s", styled)
	}
	if hw := tuiVisibleWidth(lines[hintIdx]); hw != tuiVisibleWidth(indentSpace+"ctrl+c to quit") {
		t.Fatalf("hint carries right-flush padding (visible width %d):\n%q", hw, lines[hintIdx])
	}
	if fw := tuiVisibleWidth(lines[footIdx]); fw != termWidth()-leftPad {
		t.Fatalf("footer tagline should stay right-flushed at width-leftPad (%d ≠ %d)", fw, termWidth()-leftPad)
	}

	// Zero activity: no subtitle, no badges, hint stays.
	quiet := strings.Join(monitorFrameLines(termWidth(), tbl, time.Now(), time.Now().Add(30*time.Second), &monTotals{}, false, true, nil), "\n")
	if strings.Contains(quiet, "unique 0") || strings.Contains(quiet, "skipped") {
		t.Fatalf("empty session rendered a badge:\n%s", quiet)
	}
	if !strings.Contains(quiet, "ctrl+c to quit") {
		t.Fatalf("TTY frame missing the ctrl+c hint:\n%s", quiet)
	}

	// The hint is byte-stable at the shared indent (the LEFT mirror of the
	// footer's right edge): indent + muted text, nothing else.
	if hint := renderMonitorQuitHint(); hint != indentSpace+mutedStyle.Render("ctrl+c to quit") {
		t.Fatalf("quit hint shape drifted: %q", hint)
	}

	// Pipes: plain Render never carries ANSI, even under TrueColor.
	for _, line := range tbl.Render(monitorTableRows, 0) {
		if strings.Contains(line, "\x1b") {
			t.Fatalf("pipe snapshot leaked ANSI: %q", line)
		}
	}
}

// #3: while a batch runs, the countdown splits like sfl's: MONITOR keeps
// its phase color, the (Ns) value renders muted with the actual clamped
// rem. The elapsed timer also fades to muted (2026-11-23 owner feedback,
// as amended per plan-review B). Idle keeps both the tag and the timer
// phase-colored.
func TestMonitorRunningCountdownMuted(t *testing.T) {
	old := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)

	tbl := monitortable.New()
	tbl.Start(1, 10)
	// started = now: the elapsed timer formats to a stable 00:00:00 in
	// both the render and these assertions (no second-boundary flake).
	started := time.Now()
	next := time.Now().Add(-time.Second) // due: the tag reads (0s)
	runLines := monitorFrameLines(termWidth(), tbl, started, next, &monTotals{}, true, true, nil)
	var runHdr string
	for _, ln := range runLines {
		if strings.Contains(ln, "MONITOR") {
			runHdr = ln
			break
		}
	}
	if runHdr == "" {
		t.Fatalf("running frame missing the MONITOR header:\n%s", strings.Join(runLines, "\n"))
	}
	if ph := phaseStyle.Render("MONITOR"); !strings.Contains(runHdr, ph) {
		t.Fatalf("running tag lost the phase-colored MONITOR word:\nwant %q\n%s", ph, runHdr)
	}
	if val := mutedStyle.Render("(0s)"); !strings.Contains(runHdr, val) {
		t.Fatalf("running countdown value is not muted:\nwant %q\n%s", val, runHdr)
	}
	if whole := phaseStyle.Render("MONITOR (0s)"); strings.Contains(runHdr, whole) {
		t.Fatalf("running countdown rendered as a whole-colored tag:\n%s", runHdr)
	}
	if timer := mutedStyle.Render(formatDuration(time.Since(started))); !strings.Contains(runHdr, timer) {
		t.Fatalf("running elapsed timer is not muted:\nwant %q\n%s", timer, runHdr)
	}
	if timer := timeStyle.Render(formatDuration(time.Since(started))); strings.Contains(runHdr, timer) {
		t.Fatalf("running elapsed timer kept the time style:\n%s", runHdr)
	}
	idleLines := monitorFrameLines(termWidth(), tbl, started, next, &monTotals{}, false, true, nil)
	var idleHdr string
	for _, ln := range idleLines {
		if strings.Contains(ln, "MONITOR") {
			idleHdr = ln
			break
		}
	}
	if idle := phaseStyle.Render("MONITOR (0s)"); !strings.Contains(idleHdr, idle) {
		t.Fatalf("idle countdown tag lost the phase style:\nwant %q\n%s", idle, idleHdr)
	}
	if timer := timeStyle.Render(formatDuration(time.Since(started))); !strings.Contains(idleHdr, timer) {
		t.Fatalf("idle elapsed timer lost the time style:\nwant %q\n%s", timer, idleHdr)
	}
}

func TestMonitorSubtitleWrapsWholeSegmentsWhenTheyFit(t *testing.T) {
	tot := &monTotals{}
	tot.publish(1_234_567, 8_765_432, 9_876_543)
	const titleStart = 7
	for _, w := range []int{tuiDisplayWidth, 80, 40, 20} {
		lines := monitorSubtitle(tot, w, titleStart)
		joined := stripANSI(strings.Join(lines, "\n"))
		for _, want := range []string{"unique 1234567 (6%)", "dupes 8765432 (44%)", "rejected 9876543 (50%)"} {
			if w != 20 && !strings.Contains(joined, want) {
				t.Errorf("width %d: wrapped subtitle lost %q:\n%s", w, want, joined)
			}
		}
		for _, line := range lines {
			if got := tuiVisibleWidth(line); got > w-leftPad {
				t.Errorf("width %d: subtitle crossed the right inset: %q", w, line)
			}
			if w == 20 && !strings.HasSuffix(stripANSI(line), "…") {
				t.Errorf("oversized subtitle must have a truncation marker: %q", line)
			}
		}
	}
}

// #1: the ticker carries the engine's phase label into SetStep, and the
// label EVOLVES across the parse→dedup phase boundary — the user-reported
// "stuck at deduping" pin. The feed reads the live engine pointers per
// tick (liveRow.progress → StatsSnapshot/.Phase), so a phase flip on the
// shared metrics must move the cell's label on the next progress call.
// GREEN-only regression guard: the feed was verified correct by pty
// captures across the boundary (see the lane report); this pin holds it.
func TestMonitorLiveRowCarriesStep(t *testing.T) {
	eng := &tuiEngine{}
	m := &ulpengine.Metrics{}
	tbl := monitortable.New()
	live := &liveRow{}
	row := tbl.Start(1, 10)
	live.start(row, eng)
	// The engine hands over its metrics only once the unit runs (start()
	// drops stale between-unit snapshots, 2026-11-22 review F5), so the
	// feed arms after start — mirroring the production order.
	eng.mPtr.Store(m)
	eng.rPtr.Store(&ulpengine.Resolved{})
	live.progress(tbl)
	out := strings.Join(tbl.Render(monitorTableRows, 0), "\n")
	if !strings.Contains(out, "(parsing)") {
		t.Fatalf("RUNNING row missing the phase step label:\n%s", out)
	}
	m.Phase.Store(ulpengine.PhaseDedup)
	live.progress(tbl)
	out = strings.Join(tbl.Render(monitorTableRows, 0), "\n")
	if !strings.Contains(out, "(deduping)") {
		t.Fatalf("step label did not evolve past the parse→dedup boundary:\n%s", out)
	}
	// Between files the pointers clear: the label empties instead of
	// sticking to the finished run's last phase.
	eng.mPtr.Store(nil)
	eng.rPtr.Store(nil)
	live.progress(tbl)
	out = strings.Join(tbl.Render(monitorTableRows, 0), "\n")
	if strings.Contains(out, "(deduping)") {
		t.Fatalf("stale step label survived a pointer clear:\n%s", out)
	}
	live.finish()
}

// #11 (+ 9/10/11): the exit summary renders sfu's NORMAL done shape — the ✓
// COMPLETE header with the elapsed clock flush right, plus the standard
// recap rows carrying the SESSION's numbers (poll-batch runs, ingested
// files, skipped files, Σ unique/dupes/removed in full letters), the
// bordered library box from the last clean -od run, and the Output footer.
func TestMonitorExitSummaryShape(t *testing.T) {
	empty := &monTotals{}
	if lines := monitorExitSummaryLines(empty, time.Minute, tuiDisplayWidth, "", "", false, ""); lines != nil {
		t.Fatalf("quiet session produced a summary: %v", lines)
	}
	tot := &monTotals{}
	tot.addBatch()
	tot.addRun("/tmp/in/a.txt", 2, 1, 1)
	tot.addClean(0, false, nil)
	tot.addSkipped(2)
	lines := monitorExitSummaryLines(tot, 75*time.Second, tuiDisplayWidth, "", "", false, "")
	s := strings.Join(lines, "\n")
	// Under the test profile lipgloss renders unstyled — the plain text is
	// the pin (pipes strip to exactly this).
	if strings.Contains(s, "\x1b[") {
		t.Fatalf("summary leaked ANSI under the plain profile:\n%s", s)
	}
	for _, want := range []string{
		"COMPLETE",
		"00:01:15",
		"Runs     1 run · 1 file ingested",
		"2 files skipped",
		"Unique   2",
		"entries",
		"duplicates",
		"rejected",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("summary missing %q:\n%s", want, s)
		}
	}
	// No -od on the last clean run: no library box; no committed outputs:
	// the Output footer carries the one-shot's explicit note.
	if strings.Contains(s, "lines in library") {
		t.Fatalf("library box rendered without -od:\n%s", s)
	}
	if !strings.Contains(s, "Output") || !strings.Contains(s, "(nothing new)") {
		t.Fatalf("summary missing the Output footer / (nothing new) note:\n%s", s)
	}
	if strings.Contains(s, "Badge") {
		t.Fatalf("summary with empty badgePath rendered a Badge row:\n%s", s)
	}

	// Badge path present: renders the ┃ Badge <path> row after Output.
	withBadge := monitorExitSummaryLines(tot, 75*time.Second, tuiDisplayWidth, "/tmp/out/badge-sfu.png", "", false, "")
	withBadgeS := strings.Join(withBadge, "\n")
	if !strings.Contains(withBadgeS, "Badge") || !strings.Contains(withBadgeS, "/tmp/out/badge-sfu.png") {
		t.Fatalf("summary missing Badge path row:\n%s", withBadgeS)
	}

	// #10 + #11: a clean -od run's snapshot renders the bordered library
	// box (renderODSummary's shape) and the committed output paths as the
	// one-shot footer's gradient rows; second-seen paths stay deduped.
	od := &monTotals{}
	od.addBatch()
	od.addRun("/tmp/in/a.txt", 2, 1, 0)
	od.addClean(4_209_001, true, []string{"/tmp/lib/sfu_a.txt.zst"})
	od.addClean(4_210_009, true, []string{"/tmp/lib/sfu_a.txt.zst", "/tmp/lib/sfu_b.txt.zst"})
	odLines := monitorExitSummaryLines(od, time.Minute, tuiDisplayWidth, "", "", false, "")
	odS := strings.Join(odLines, "\n")
	if !strings.Contains(odS, "4,210,009") || !strings.Contains(odS, "lines in library") {
		t.Fatalf("summary missing the LAST clean run's library box:\n%s", odS)
	}
	if got := strings.Count(odS, "/tmp/lib/sfu_a.txt.zst"); got != 1 {
		t.Fatalf("output union not deduped (%d):\n%s", got, odS)
	}
	if !strings.Contains(odS, "/tmp/lib/sfu_b.txt.zst") {
		t.Fatalf("summary missing the second clean run's output path:\n%s", odS)
	}
}

// #10: after a FAILED batch the header countdown DECREASES through the pace
// sleep. pty capture: the countdown is a header tag, invisible on pipes.
func TestMonitorCountdownDecrementsThroughPaceSleep(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFailedFixture(t, watch, "bad.txt")

	raw, code := captureMonitorPTY(t, dir, []string{"-monitor", "4s", watch}, 80, "FAILED", 8*time.Second)
	if code != 130 {
		t.Fatalf("exit = %d, want 130\npty:\n%s", code, raw)
	}
	stripped := regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`).ReplaceAllString(raw, "")
	if !strings.Contains(stripped, "FAILED") {
		t.Fatalf("no FAILED row in pty capture:\n%s", stripped)
	}
	if !strings.Contains(stripped, "ctrl+c to quit") {
		t.Fatalf("TTY frame missing the ctrl+c hint:\n%s", stripped)
	}
	// Split on the per-row erase boundary (each changed row — full frame or
	// diff fragment — begins with a \x1b[2K erase) and read the countdown
	// tags in draw order; the FAILED row's frames must carry DECREASING
	// nonzero values (old shape: frozen (0s) through the whole pace sleep).
	frames := strings.Split(raw, "\x1b[2K")
	countdown := regexp.MustCompile(`MONITOR \((\d+)s\)`)
	var seq []int
	seenFailed := false
	for _, f := range frames {
		if strings.Contains(f, "FAILED") {
			seenFailed = true
		}
		if m := countdown.FindStringSubmatch(f); m != nil && seenFailed {
			n := 0
			fmt.Sscanf(m[1], "%d", &n)
			seq = append(seq, n)
		}
	}
	decreased := false
	for i := 1; i < len(seq); i++ {
		if seq[i-1] >= 2 && seq[i] >= 1 && seq[i] < seq[i-1] {
			decreased = true
			break
		}
	}
	if !decreased {
		t.Fatalf("countdown did not decrement through the pace sleep; post-FAILED tags = %v\npty:\n%s", seq, stripped)
	}
}

// startSFUMonitorPTY starts a child on a rows x cols terminal and answers
// termenv's one-time OSC-11 and CSI-6n probes while capturing the stream.
func startSFUMonitorPTY(t *testing.T, workdir string, argv []string, cols, rows uint16) (*exec.Cmd, func() string, <-chan struct{}) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|os.O_CREATE, 0)
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	n, err := unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("TIOCGPTN: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("TIOCSPTLCK: %v", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open slave pty: %v", err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	ws := unix.Winsize{Row: rows, Col: cols}
	if err := unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &ws); err != nil {
		t.Fatalf("winsize: %v", err)
	}

	cfgPath := filepath.Join(workdir, "config.toml")
	if err := os.WriteFile(cfgPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The child's temp staging (quarantine containers, sink temp dirs) must
	// not hit the shared /tmp — same TMPDIR-into-the-temp-tree isolation the
	// sfl harnesses pin.
	if err := os.MkdirAll(filepath.Join(workdir, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := buildSFUE2E(t)
	full := append([]string{"-config", cfgPath, "-no-update-check",
		"-history-path", filepath.Join(workdir, "hist.db")}, argv...)
	cmd := exec.Command(bin, full...)
	cmd.Dir = workdir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.Env = append(os.Environ(),
		"TERM=xterm-256color", "LINES="+strconv.Itoa(int(rows)), "COLUMNS="+strconv.Itoa(int(cols)),
		// F3 (2026-12-01): the migration records a version-baseline
		// .state sidecar into the REAL ~/.local/share/snowfast/ on first
		// sight of every fresh temp config path — keep the child's user
		// state inside the test's temp tree entirely.
		"HOME="+filepath.Join(workdir, "home"),
		"XDG_DATA_HOME="+filepath.Join(workdir, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(workdir, "cfg"),
		"XDG_CACHE_HOME="+filepath.Join(workdir, "cache"),
		"TMPDIR="+filepath.Join(workdir, "tmp"))
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	_ = slave.Close() // the reader gets EOF when the child exits
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	var buf syncBuf
	replies := map[string]string{
		"\x1b]11;?\x1b\\": "\x1b]11;rgb:2b2b/2b2b/2b2b\x1b\\\x1b[1;1R",
		"\x1b[6n":         "\x1b[1;1R",
	}
	replied := map[string]bool{}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		var tail string // the probe can be split across PTY reads
		chunk := make([]byte, 4096)
		for {
			n, err := master.Read(chunk)
			if n > 0 {
				tail += string(chunk[:n])
				for probe, reply := range replies {
					if !replied[probe] && strings.Contains(tail, probe) {
						_, _ = master.Write([]byte(reply))
						replied[probe] = true
					}
				}
				if len(tail) > 16 {
					tail = tail[len(tail)-16:]
				}
				buf.Write(chunk[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	return cmd, buf.String, drained
}

// captureMonitorPTY waits for an observed marker, then stops and drains
// the child so the captured primary screen includes the exit recap.
func captureMonitorPTY(t *testing.T, workdir string, argv []string, cols uint16, until string, settle time.Duration) (string, int) {
	t.Helper()
	cmd, snapshot, drained := startSFUMonitorPTY(t, workdir, argv, cols, 24)
	deadline := time.Now().Add(40 * time.Second)
	var foundAt time.Time
	for {
		if strings.Contains(snapshot(), until) {
			if foundAt.IsZero() {
				foundAt = time.Now()
			}
			if time.Since(foundAt) >= settle {
				break
			}
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
			t.Fatalf("timed out waiting for %q on the pty:\n%s", until, snapshot())
		}
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal: %v", err)
	}
	exit := make(chan int, 1)
	go func() {
		err := cmd.Wait()
		if ee, ok := err.(*exec.ExitError); ok {
			exit <- ee.ExitCode()
		} else {
			exit <- 0
		}
	}()
	select {
	case c := <-exit:
		select {
		case <-drained:
			return snapshot(), c
		case <-time.After(5 * time.Second):
			t.Fatal("pty did not drain after SIGINT")
			return "", -1
		}
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("monitor did not exit after SIGINT:\n%s", snapshot())
		return "", -1
	}
}

// The sampled history read holds unit two open after unit one has committed.
// Observe both the loop's seam and a subsequent ticker paint; a wall-clock
// sleep alone would not distinguish this from an entirely finished batch.
func TestMonitorPublishedTotalsFollowDoneRows(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SNOWFAST_TEST_FP_READ_PAUSE_MS", "900")
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	stage := func(batch string, a, b int) [2]string {
		t.Helper()
		arriving := filepath.Join(dir, batch)
		if err := os.Mkdir(arriving, 0o755); err != nil {
			t.Fatal(err)
		}
		var paths [2]string
		for i, n := range []int{a, b} {
			name := fmt.Sprintf("%s-%d.txt", batch, i)
			var content strings.Builder
			for j := 0; j < n; j++ {
				fmt.Fprintf(&content, "https://%s-%d.example:user%d:fixture\n", batch, i, j)
			}
			if err := os.WriteFile(filepath.Join(arriving, name), []byte(content.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			paths[i] = filepath.Join(watch, batch, name)
		}
		if err := os.Rename(arriving, filepath.Join(watch, batch)); err != nil {
			t.Fatal(err)
		}
		return paths
	}
	first := stage("batch-one", 1, 2)
	cmd, snapshot, drained := startSFUMonitorPTY(t, dir, []string{"-monitor", "350ms", "-debug", watch}, 80, 24)

	// Screen sampling (frame-diff round re-pin): the live frame may now emit
	// diff fragments, so content is read from the REPLAYED SCREEN after each
	// emitted frame (chunkScreens over the miniTerm model), never from a
	// full-frame byte regex.
	row := regexp.MustCompile(`(?m)^\r? +│ +(\d+) +\d\d:\d\d:\d\d +[^\n]*?\b(RUNNING|DONE)\b`)
	sigma := regexp.MustCompile(`\bunique \d+ \(\d+%\)`)
	frames := func() []string { return chunkScreens(snapshot(), 80, 24) }
	wait := func(label string, check func() bool) {
		t.Helper()
		for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if check() {
				return
			}
		}
		latest := frames()
		if len(latest) > 0 {
			t.Fatalf("did not observe %s, last frame:\n%s", label, latest[len(latest)-1])
		}
		t.Fatalf("did not observe %s or any PTY frame", label)
	}
	log := func() string {
		matches, _ := filepath.Glob(filepath.Join(dir, "sfu-monitor-debug-*.log"))
		if len(matches) == 1 {
			b, _ := os.ReadFile(matches[0])
			return string(b)
		}
		return ""
	}
	latest := func(n, status string, after int) string {
		got := frames()
		if len(got) <= after {
			return ""
		}
		frame := got[len(got)-1]
		if m := row.FindStringSubmatch(frame); m != nil && m[1] == n && m[2] == status {
			return frame
		}
		return ""
	}
	observe := func(n string, paths [2]string, running, done string) {
		t.Helper()
		// Coalesced: each batch is ONE run. Batch n (1-based row number)
		// is in flight when n batches have started and n-1 runs ended.
		rowNo, _ := strconv.Atoi(n)
		inFlight := func() bool {
			l := log()
			return strings.Count(l, "batch: start files=2") == rowNo &&
				strings.Count(l, "batch: run end exit=") == rowNo-1
		}
		wait("batch open with prior batch completed", inFlight)
		after := len(frames())
		var frame string
		wait("ticker RUNNING frame with second unit open", func() bool {
			frame = latest(n, "RUNNING", after)
			return frame != ""
		})
		if !inFlight() || sigma.FindString(frame) != running {
			t.Fatalf("batch %s: expected prior totals %q with unit two open:\n%s", n, running, frame)
		}
		wait("DONE frame", func() bool { frame = latest(n, "DONE", 0); return frame != "" })
		if sigma.FindString(frame) != done {
			t.Fatalf("batch %s: DONE did not publish exactly %q:\n%s", n, done, frame)
		}
	}
	observe("1", first, "", "unique 3 (100%)")
	observe("2", stage("batch-two", 4, 5), "unique 3 (100%)", "unique 12 (100%)")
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

	// Check every completed draw, not only the ones the waits sampled.
	// A stale RUNNING composition drawn after DONE is also a failure.
	wants := map[string]string{"1RUNNING": "", "1DONE": "unique 3 (100%)", "2RUNNING": "unique 3 (100%)", "2DONE": "unique 12 (100%)"}
	last, terminal := "", false
	for _, frame := range frames() {
		if m := row.FindStringSubmatch(frame); m != nil {
			want, ok := wants[m[1]+m[2]]
			if !ok || sigma.FindString(frame) != want || m[1] < last || (m[1] == last && terminal && m[2] == "RUNNING") {
				t.Fatalf("mixed or stale frame for row %s %s:\n%s", m[1], m[2], frame)
			}
			last, terminal = m[1], m[2] == "DONE"
		}
	}
}

// The frame must fit one-row-shy of the terminal height WITH its chrome —
// the footer taglines and the quit hint are never clipped by the table.
// termHeight() falls back to 24 on a non-TTY, so the budget here is 23.
func TestMonitorFrameFitsTerminalHeightWithFullTable(t *testing.T) {
	tbl := monitortable.New()
	for i := 0; i < monitorTableRows; i++ {
		idx := tbl.Start(1, 64)
		tbl.Finish(idx, 1, 64, 10, 2, 1)
	}
	var tot monTotals
	tot.publish(10, 2, 1)
	lines := monitorFrameLines(termWidth(), tbl, time.Now(), time.Now().Add(time.Second), &tot, false, true, nil)
	budget := termHeight() - 1
	if len(lines) > budget {
		t.Fatalf("monitor frame renders %d rows, terminal budget %d — footer would clip:\n%s",
			len(lines), budget, strings.Join(lines, "\n"))
	}
	if hint := lines[len(lines)-1]; !strings.Contains(hint, "ctrl+c to quit") {
		t.Fatalf("last frame row is not the ctrl+c hint (clipped?):\n%s", strings.Join(lines, "\n"))
	}
}

// #12 (2026-11-22 feedback): the exit summary must not overlap the lines
// the CLI already held before the binary ran. A minimal terminal model
// renders the session: the ?1049 class under test here is the one that
// switches buffers WITHOUT saving/restoring the cursor (a real failure
// mode — the exit prose then prints at the alt screen's stale cursor row,
// on top of whatever the primary screen held there), while DECSC/DECRC
// (ESC 7/8) are honored globally.
type miniTerm struct {
	mu                 sync.Mutex
	w, h               int
	primary, alt, rows [][]rune
	inAlt              bool
	row, col           int
	savedRow, savedCol int
	saved              bool
}

func newMiniTerm(w, h int) *miniTerm {
	m := &miniTerm{w: w, h: h}
	m.primary = m.blank()
	m.alt = m.blank()
	m.rows = m.primary
	return m
}

func (m *miniTerm) blank() [][]rune {
	rows := make([][]rune, m.h)
	for i := range rows {
		rows[i] = []rune(strings.Repeat(" ", m.w))
	}
	return rows
}

// seed writes the CLI's prior lines ending at row end (0-based, inclusive)
// and leaves the cursor on the next row, exactly as a shell leaves it.
func (m *miniTerm) seed(end int, lines []string) {
	for i, ln := range lines {
		copy(m.primary[end-len(lines)+1+i], []rune(ln))
	}
	m.row, m.col = end+1, 0
}

func (m *miniTerm) put(r rune) {
	if m.col >= m.w {
		m.col = 0
		m.lf()
	}
	m.rows[m.row][m.col] = r
	m.col++
}

func (m *miniTerm) lf() {
	m.row++
	if m.row >= m.h {
		m.row = m.h - 1
		copy(m.rows, m.rows[1:])
		m.rows[m.h-1] = []rune(strings.Repeat(" ", m.w))
	}
}

func (m *miniTerm) eraseBelow() {
	for c := m.col; c < m.w; c++ {
		m.rows[m.row][c] = ' '
	}
	for i := m.row + 1; i < m.h; i++ {
		m.rows[i] = []rune(strings.Repeat(" ", m.w))
	}
}

// screen renders the active buffer; caller-visible snapshot under the model
// lock (the pty reader goroutine feeds the model concurrently).
func (m *miniTerm) screen() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	for _, r := range m.rows {
		b.WriteString(strings.TrimRight(string(r), " "))
		b.WriteByte('\n')
	}
	return b.String()
}

// feed renders one chunk of the terminal's output stream. Only the
// sequences the binary actually writes are modeled; SGR is styling-only.
func (m *miniTerm) feed(s string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if r != '\x1b' {
			switch r {
			case '\r':
				m.col = 0
			case '\n':
				m.lf()
			default:
				if r >= ' ' {
					m.put(r)
				}
			}
			continue
		}
		// escape sequence
		if i+1 >= len(rs) {
			return
		}
		switch rs[i+1] {
		case '[': // CSI: params + final byte
			j := i + 2
			for j < len(rs) && (rs[j] < 0x40 || rs[j] > 0x7e) {
				j++
			}
			if j >= len(rs) {
				return
			}
			params, final := string(rs[i+2:j]), rs[j]
			i = j
			switch final {
			case 'H':
				// CUP: row;col params, 1-based, defaulting to 1;1 when
				// empty (the binary's own frame draws emit \x1b[H). Bare
				// row (\x1b[24H) is allowed too.
				r, c := 1, 1
				if ps := strings.Split(params, ";"); params != "" {
					if len(ps) > 0 && ps[0] != "" {
						if n, err := strconv.Atoi(ps[0]); err == nil && n > 0 {
							r = n
						}
					}
					if len(ps) > 1 && ps[1] != "" {
						if n, err := strconv.Atoi(ps[1]); err == nil && n > 0 {
							c = n
						}
					}
				}
				if r > m.h {
					r = m.h
				}
				if c > m.w {
					c = m.w
				}
				m.row, m.col = r-1, c-1
			case 'J':
				// ED2 (\x1b[2J) erases the WHOLE screen (the item-64 (d)
				// teardown clear sends it before CUP-home); the default/0
				// form erases below the cursor. Parameterized handling so
				// the model replays the clear faithfully.
				if params == "2" {
					for r := range m.rows {
						for c := range m.rows[r] {
							m.rows[r][c] = ' '
						}
					}
				} else {
					m.eraseBelow()
				}
			case 'K':
				for c := range m.rows[m.row] {
					m.rows[m.row][c] = ' '
				}
			case 'h':
				if params == "?1049" {
					m.inAlt = true
					m.alt = m.blank()
					m.rows = m.alt
				}
			case 'l':
				if params == "?1049" {
					// the defective ?1049 class: buffers switch, the
					// cursor does NOT restore
					m.inAlt = false
					m.rows = m.primary
				}
			}
		case '7': // DECSC
			m.savedRow, m.savedCol, m.saved = m.row, m.col, true
			i++
		case '8': // DECRC
			if m.saved {
				m.row, m.col = m.savedRow, m.savedCol
			}
			i++
		case ']': // OSC: skip to BEL or ST
			j := i + 2
			for j < len(rs) {
				if rs[j] == '\x07' {
					j++
					break
				}
				if rs[j] == '\x1b' && j+1 < len(rs) && rs[j+1] == '\\' {
					j += 2
					break
				}
				j++
			}
			i = j - 1
		}
	}
}

// Item 83 (supersedes #12's sentinels-survive contract): the exit summary
// must be the ONLY thing on the visible pane after close — the teardown's
// post-leave ED2 clears the restored primary's visible pane, so the seeded
// shell lines are wiped and the session still exits 130. The model's
// ?1049 switches buffers without a cursor restore, so the DECRC/DECSC
// pairing still keeps the CUP bottom-anchor independent of ?1049.
// RED on a plain revert of the post-leave ED2 (sentinels remain visible).
func TestMonitorExitSummaryDoesNotOverlapPriorLines(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")

	// The pty's stderr carries the frame; master output feeds the model.
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|os.O_CREATE, 0)
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	defer master.Close()
	n, err := unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("TIOCGPTN: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("TIOCSPTLCK: %v", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open slave pty: %v", err)
	}
	defer slave.Close()
	ws := unix.Winsize{Row: 24, Col: 80}
	if err := unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &ws); err != nil {
		t.Fatalf("winsize: %v", err)
	}

	term := newMiniTerm(80, 24)
	sentinels := []string{"SENTINEL-ONE", "SENTINEL-TWO", "SENTINEL-THREE"}
	term.seed(20, sentinels)

	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(buildSFUE2E(t), "-config", cfgPath, "-no-update-check",
		"-history-path", filepath.Join(dir, "hist.db"),
		"-monitor", "1s", watch)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.Env = append(os.Environ(),
		"TERM=xterm-256color", "LINES=24", "COLUMNS=80",
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "cfg"))
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})

	replies := map[string]string{
		"\x1b]11;?\x1b\\": "\x1b]11;rgb:2b2b/2b2b/2b2b\x1b\\\x1b[1;1R",
		"\x1b[6n":         "\x1b[1;1R",
	}
	replied := map[string]bool{}
	var replyMu sync.Mutex
	go func() {
		chunk := make([]byte, 4096)
		for {
			n, err := master.Read(chunk)
			if n > 0 {
				s := string(chunk[:n])
				replyMu.Lock()
				for probe, reply := range replies {
					if !replied[probe] && strings.Contains(s, probe) {
						_, _ = master.Write([]byte(reply))
						replied[probe] = true
					}
				}
				replyMu.Unlock()
				term.feed(s)
			}
			if err != nil {
				return
			}
		}
	}()

	deadline := time.Now().Add(40 * time.Second)
	var foundAt time.Time
	for {
		if strings.Contains(term.screen(), "DONE") {
			if foundAt.IsZero() {
				foundAt = time.Now()
			}
			if time.Since(foundAt) >= 1500*time.Millisecond {
				break
			}
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
			t.Fatalf("timed out waiting for the DONE row:\n%s", term.screen())
		}
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal: %v", err)
	}
	code := -1
	exit := make(chan int, 1)
	go func() {
		err := cmd.Wait()
		if ee, ok := err.(*exec.ExitError); ok {
			exit <- ee.ExitCode()
		} else {
			exit <- 0
		}
	}()
	select {
	case code = <-exit:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("monitor did not exit after SIGINT:\n%s", term.screen())
	}
	// Let the reader goroutine drain the last bytes into the model.
	time.Sleep(500 * time.Millisecond)
	_ = master.Close() // the reader goroutine exits (or leaks harmlessly)
	if code != 130 {
		t.Fatalf("exit = %d, want 130\nfinal screen:\n%s", code, term.screen())
	}
	final := term.screen()
	if !strings.Contains(final, "COMPLETE") {
		t.Fatalf("exit summary missing from the final screen:\n%s", final)
	}
	// Item 83 (owner: NO post-exit residue, supersedes the #12
	// sentinels-survive contract): the teardown's post-leave ED2 clears the
	// restored primary's visible pane, so post-exit the pane shows ONLY the
	// summary — the seeded shell lines must be GONE from the visible pane
	// (scrollback keeps them; the model has none, which matches a pane). The
	// bottom-anchoring itself (CUP to the last row) still holds: COMPLETE is
	// present and exit stays 130.
	for _, s := range sentinels {
		if strings.Contains(final, s) {
			t.Fatalf("sentinel %q still visible after exit — the post-leave primary clear is missing:\n%s", s, final)
		}
	}
}
