package main

// -monitor iteration-2 pins: session totals badge (#4), history-skip
// counter with no row (#9), the per-unit -del exact-source safeguard (#6),
// the pct-truth/step snapshot switch (#3), the exit summary (#11), the
// session debug log (#14), and the config key activation (#7). Loop tests
// run in-process through the monitorLoopHarness seams; subprocess tests pin
// real argv/config behavior. RED-validate: each behavior pin was run
// against the pre-iteration code (reverted fix → test failed → restored).

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/snowx-dev/SnowFastULP/internal/history"

	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// recordIntoHistory runs path once through run() with cfg's history
// settings so the source is recorded history-complete (the monitor's skip
// pre-check then classifies it as a history hit).
func recordIntoHistory(t *testing.T, cfg runConfig, path string) {
	t.Helper()
	cfg.Input = path
	cfg.RunStamp = ""
	cfg.Monitor = nil
	cfg.DeleteSources = false
	if err := run(cfg); err != nil {
		t.Fatalf("record run %s: %v", path, err)
	}
}

// A history commit between the batch precheck and unit two's own check
// must not turn the skip into a second clean/ingested unit.
func TestMonitorLateHistoryHitIsNotNewWork(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watch := t.TempDir()
	first, late := filepath.Join(watch, "1.zip"), filepath.Join(watch, "2.zip")
	writeHistoryZip(t, first, "Passwords.txt", "URL: https://first.example\nUSER: u\nPASS: p\n")
	writeHistoryZip(t, late, "Passwords.txt", "URL: https://late.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watch)
	cfg.DeleteSources = true
	cfg.Debug = true
	oldHook := afterHistoryDeleteStage
	t.Cleanup(func() { afterHistoryDeleteStage = oldHook })
	// Inject the late hit once — on the clean unit's -del. A second
	// DeleteStaged (the late source's own first-sight purge) must not
	// re-enter this hook or FingerprintFile races the staged rename.
	var injected bool
	afterHistoryDeleteStage = func([]history.StagedPath) error {
		if injected {
			return nil
		}
		injected = true
		ctx := context.Background()
		cand, err := history.FingerprintFile(ctx, late, nil)
		if err != nil {
			return err
		}
		store, err := history.Open(cfg.HistoryPath)
		if err != nil {
			return err
		}
		defer store.Close()
		// Mirror the real commitHistory: a SUCCESSFUL run's record carries
		// the processed-OK bit (rec 1) — the late hit stays deletable.
		return store.RecordEntries(ctx, map[history.Identity]history.Entry{
			cand.ID: {ProcessedOK: true},
		})
	}
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 5*time.Second)
		if err := runMonitor(cfg, 20*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	})
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit %d, want 130", code)
	}
	if !regexp.MustCompile(`(?m)^ +1 +\d\d:\d\d:\d\d +1 +[^\n]*DONE`).MatchString(stderr) ||
		!regexp.MustCompile(`(?m)Runs +1\b`).MatchString(stderr) || !regexp.MustCompile(`(?m)Skipped +1\b`).MatchString(stderr) {
		t.Fatalf("late history hit counted as ingested or not counted as skipped:\n%s", stderr)
	}
	if _, err := os.Stat(late); !os.IsNotExist(err) {
		t.Fatalf("late history hit under -del must be deleted (err=%v):\n%s", err, stderr)
	}
}

// --- #9: history-skipped files never render a row ---

// TestMonitorHistorySkippedUnitNeverRendersRow: a unit whose every work
// item is already recorded is skipped BEFORE any run — no DONE/U0 row, and
// the session Σ counts it. RED: pre-iteration, the unit ran (all-skip) and
// rendered a DONE U0/D0/R0 row.
func TestMonitorHistorySkippedUnitNeverRendersRow(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "Passwords.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://done.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	recordIntoHistory(t, cfg, src)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(400 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if strings.Contains(monitorANSIRe.ReplaceAllString(stderr, ""), "DONE") {
		t.Fatalf("a history-skip unit must never render a row:\n%s", stderr)
	}
	if !strings.Contains(stderr, "Skipped") {
		t.Fatalf("session Σ must count the skip:\n%s", stderr)
	}
	// The skip must not loop forever: seen marks it after the first poll.
	if n := strings.Count(stderr, "monitor interrupted"); n != 1 {
		t.Fatalf("session must end once (interrupt message), got %d", n)
	}
}

// TestMonitorMixedBatchSkipsAndRuns: a batch of one history-hit unit and
// one fresh unit renders exactly ONE row (the fresh unit's), runs once,
// and reports the skip in the session Σ.
func TestMonitorMixedBatchSkipsAndRuns(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	old := filepath.Join(watched, "old.zip")
	writeHistoryZip(t, old, "Passwords.txt", "URL: https://old.example\nUSER: o\nPASS: q\n")
	cfg := monitorTestConfig(t, watched)
	recordIntoHistory(t, cfg, old)
	fresh := filepath.Join(watched, "fresh.zip")
	writeHistoryZip(t, fresh, "Passwords.txt", "URL: https://fresh.example\nUSER: f\nPASS: r\n")
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if got := strings.Count(plain, "DONE"); got != 1 {
		t.Fatalf("rows = %d DONE, want exactly 1 (the fresh unit only):\n%s", got, stderr)
	}
	if !strings.Contains(stderr, "Skipped") {
		t.Fatalf("session Σ must count the skip:\n%s", stderr)
	}
	plainSum := monitorANSIRe.ReplaceAllString(stderr, "")
	if !strings.Contains(plainSum, "COMPLETE") || !strings.Contains(plainSum, "Unique") {
		t.Fatalf("exit summary must carry the fresh run:\n%s", stderr)
	}
}

// --- #6: -monitor -del exact-source safeguard ---

// TestMonitorDelDeletesCleanUnitKeepsFailedUnit: with -del on, the monitor
// deletes exactly the clean+recorded unit's files after its run; a FAILED
// unit keeps its files (retry) and its FAILED row.
func TestMonitorDelDeletesCleanUnitKeepsFailedUnit(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	good := filepath.Join(watched, "good.zip")
	writeHistoryZip(t, good, "Passwords.txt", "URL: https://good.example\nUSER: u\nPASS: p\n")
	// A structurally COMPLETE but reader-corrupt .zip fails its run (not
	// OK) → FAILED, not deleted. Bogus-but-in-bounds central-directory
	// offset: the ingest gate passes the file (EOCD + CD bounds hold) and
	// the zip reader rejects it, so the corrupt member joins the clean
	// one's coalesced batch (2026-11-30 ingest gate: a plain garbage file
	// would wait the stability window and batch alone).
	bad := filepath.Join(watched, "bad.zip")
	goodBytes, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	badBytes := append([]byte{}, goodBytes...)
	binary.LittleEndian.PutUint32(badBytes[len(badBytes)-22+16:], 4) // EOCD cd-offset
	if err := os.WriteFile(bad, badBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// DONE renders only after the output commits, so the flip lands in
		// the post-batch idle sleep — a blind timer aborts the stable run
		// mid-extraction (real race: 0 outputs, permanently).
		go h.stopAfter("DONE", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if _, err := os.Stat(good); !os.IsNotExist(err) {
		t.Fatalf("clean unit must be deleted exactly (err=%v):\n%s", err, stderr)
	}
	if _, err := os.Stat(bad); err != nil {
		t.Fatalf("FAILED unit's file must be kept for retry (err=%v):\n%s", err, stderr)
	}
	if _, err := os.Stat(watched); err != nil {
		t.Fatalf("the watched root must never be deleted: %v", err)
	}
	if !regexp.MustCompile(`(?m)^ +[0-9]+ +[0-9:]+ +1 +[0-9.]+ [A-Z]+ +DONE [0-9:]+ +U:`).MatchString(monitorANSIRe.ReplaceAllString(stderr, "")) {
		// 2026-11-30 run-status UX supersedes the old FAILED row here: the
		// corrupt member's open failure is a member-level (nested-class)
		// issue — debug + issue log only — so the batch renders a green
		// DONE row carrying the clean unit's salvage count, and bad.zip
		// still stays on disk for the retry.
		t.Fatalf("mixed batch must retain clean file count on the DONE row:\n%s", stderr)
	}
}

// TestMonitorRunNeverDeletesUnderMonitor: run()'s own -del block is
// one-shot only — a monitor per-file run (cfg.Monitor set) with
// DeleteSources must return with the source intact (the LOOP deletes it,
// gated on clean+recorded; a FAILED unit's files must survive run()).
func TestMonitorRunNeverDeletesUnderMonitor(t *testing.T) {
	watched := t.TempDir()
	src := filepath.Join(watched, "Passwords.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://one.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	cfg.Input = src
	cfg.DeleteSources = true
	cfg.Monitor = &monitorRunResult{}
	if err := run(cfg); err != nil {
		t.Fatalf("run: %v", err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("run() must not delete a monitor unit's source: %v", err)
	}
}

// --- #3: the RUNNING cell's fraction is the snapshot's (pct truth) ---

// TestMonitorBatchTickUsesSnapshotFractionAndStep: the batch tick takes the
// per-phase fraction and phase label from TUIStatSnapshot, not the raw
// Fraction() that bypasses the phaseHistory/phaseIngest overrides. The
// fixture drives BeginIngest — the -od ingest phase the old pct() rendered
// as frozen/0. RED: the pre-iteration pct() returned Fraction() (0 here)
// and no step label.
func TestMonitorBatchTickUsesSnapshotFractionAndStep(t *testing.T) {
	prog := sflog.NewProgress()
	prog.BeginIngest(func() sflog.IngestView {
		return sflog.IngestView{Fraction: 0.42, Status: "merging"}
	})
	b := &monitorBatch{}
	b.begin(0, 1)
	b.startFile(prog)
	row, pct, step := b.tick()
	if row != 0 {
		t.Fatalf("row = %d, want 0", row)
	}
	if pct < 0.41 || pct > 0.43 {
		t.Fatalf("pct = %v, want the snapshot's ingest fraction 0.42", pct)
	}
	if step != "ingesting" {
		t.Fatalf("step = %q, want the ingest phase label", step)
	}
	b.startFile(nil)
	if _, pct, step := b.tick(); pct != 0 || step != "" {
		t.Fatalf("no live unit: pct=%v step=%q, want 0/empty", pct, step)
	}
}

// --- #4/#9/#5: title badges, footer hint ---

// TestMonitorTotalsBadgeAndSummaryLine: the header badge keeps only
// the skip counter; the exit summary is sfl's normal exit shape — the ✓
// COMPLETE header with the session elapsed flush right, over the standard
// recap rows carrying the session's numbers.
func TestMonitorTotalsBadgeAndSummaryLine(t *testing.T) {
	var totals monitorTotals
	if got := monitorSubtitle(&totals, 80, 13); got != nil {
		t.Errorf("unpublished sigma = %q, want nil", got)
	}
	totals.publish(0, 0, 0) // real zero-lines DONE still publishes
	if got, want := strings.TrimSpace(stripMonitorANSI(strings.Join(monitorSubtitle(&totals, 80, 13), " "))), "unique 0 (0%) · dupes 0 (0%) · rejected 0 (0%)"; got != want {
		t.Errorf("zero-lines DONE sigma = %q, want %q", got, want)
	}
	if got := totals.skipBadge(); got != "" {
		t.Fatalf("skip badge without skips must be empty: %q", got)
	}
	totals.addRun("logs.zip", 12, 45, 6, envStats{copied: 3, deduped: 2, dirs: 1}, cookieStats{})
	totals.addSkipped()
	if got, want := totals.skipBadge(), " · skipped 1"; got != want {
		t.Fatalf("skip badge = %q, want %q", got, want)
	}
	var lines []string
	for _, ln := range totals.summaryLines(95*time.Second, 80, 1, "", "") {
		lines = append(lines, monitorANSIRe.ReplaceAllString(ln, ""))
	}
	sum := strings.Join(lines, "\n")
	if !regexp.MustCompile(`Removed +51 lines · 6 rejected`).MatchString(sum) {
		t.Errorf("Removed must total D+R and distinguish the rejected component:\n%s", sum)
	}
	if strings.Contains(sum, "Badge") {
		t.Errorf("summary without badgePath must not carry Badge row:\n%s", sum)
	}
	for _, want := range []string{"✓", "COMPLETE", "1m35s", "Runs", "Unique", "Envs", "3 copied  ·  2 dupes  ·  1 tdata folder", "Dupes", "Removed", "Skipped", "12", "45", "6"} {
		if !strings.Contains(sum, want) {
			t.Fatalf("summary missing %q:\n%s", want, sum)
		}
	}
	if !strings.HasPrefix(lines[1], "    ✓") {
		t.Fatalf("summary header must lead with the indented ✓: %q", lines[1])
	}
	if !strings.HasSuffix(lines[1], "1m35s") {
		t.Fatalf("summary header clock must sit flush right: %q", lines[1])
	}

	// Threading badgePath adds the ┃ Badge <path> row at the tail.
	var badgeLines []string
	for _, ln := range totals.summaryLines(95*time.Second, 80, 1, "/tmp/out/badge-sfl.png", "") {
		badgeLines = append(badgeLines, monitorANSIRe.ReplaceAllString(ln, ""))
	}
	badgeSum := strings.Join(badgeLines, "\n")
	if !strings.Contains(badgeSum, "Badge") || !strings.Contains(badgeSum, "/tmp/out/badge-sfl.png") {
		t.Fatalf("summary with badgePath missing Badge row:\n%s", badgeSum)
	}
}

// TestMonitorFrameCarriesBadgeAndCtrlCHint: the TTY frame composes the
// per-counter percented Σ subtitle lines directly under the header (the
// header badge slot keeps only the skip counter), ONE muted ─ rule under the
// title block, and the muted ctrl+c footer line, LEFT-aligned at the frame
// indent (mirroring the right-aligned open-source tagline).
func TestMonitorFrameCarriesBadgeAndCtrlCHint(t *testing.T) {
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(old) })
	tbl := monitortable.New()
	i := tbl.Start(1, 512)
	tbl.Finish(i, 1, 512, 3, 1, 2)
	var totals monitorTotals
	totals.publish(3, 1, 2)
	totals.addSkipped()
	var lines []string
	for _, ln := range monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &totals, "", nil, false) {
		if strings.Contains(ln, "unique 3") && !strings.Contains(ln, sflMutedStyle.Render("unique 3 (50%) · dupes 1 (17%) · rejected 2 (33%)")) {
			t.Errorf("subtitle text must be muted: %q", ln)
		}
		lines = append(lines, monitorANSIRe.ReplaceAllString(ln, ""))
	}
	got := strings.Join(lines, "\n")
	for _, want := range []string{
		"unique 3 (50%)",
		"dupes 1 (17%)",
		"rejected 2 (33%)",
		"ctrl+c to quit",
		// Multiline DONE cell: one physical line per counter, space
		// before the paren.
		"U:3 (50%)",
		"D:1 (17%)",
		"R:2 (33%)",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("frame missing %q:\n%s", want, got)
		}
	}
	// No total: prefix on the subtitle (2026-11-22 feedback).
	if strings.Contains(got, "total:") {
		t.Fatalf("subtitle must not carry the total: prefix:\n%s", got)
	}
	// Header badge slot: the skip counter stays, the Σ moved to the subtitle.
	if header := lines[1]; !strings.Contains(header, "skipped 1") {
		t.Fatalf("header badge slot must keep the skip counter: %q", header)
	} else if strings.Contains(header, "unique") {
		t.Fatalf("header must not carry the session Σ (the subtitle owns it): %q", header)
	}
	// The subtitle adds exactly one frame line at this width (one packed
	// line), sitting directly under the header before the rule and box.
	idle := monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", nil, false)
	if len(lines) != len(idle)+1 {
		t.Fatalf("the Σ subtitle must add exactly one frame line: %d vs %d", len(lines), len(idle))
	}
	if sub := lines[2]; !strings.Contains(sub, "unique 3 (50%)") {
		t.Fatalf("subtitle must sit directly under the header: %q", sub)
	}
	// The muted title rule sits under the subtitle block (one line of ─
	// at the frame indent) before the blank above the box.
	if rule := lines[3]; !strings.HasPrefix(rule, "    ─") {
		t.Fatalf("the title rule must sit under the subtitle: %q", rule)
	}
	// ctrl+c LEFT edge: the hint starts at the frame indent, mirroring the
	// right-aligned open-source tagline (2026-11-22 feedback round).
	ctrl := -1
	for i, ln := range lines {
		if strings.Contains(ln, "ctrl+c to quit") {
			ctrl = i
		}
	}
	if ctrl < 0 {
		t.Fatalf("frame missing the ctrl+c hint:\n%s", got)
	}
	if hint := lines[ctrl]; !strings.HasPrefix(hint, "    ctrl+c to quit") {
		t.Fatalf("the ctrl+c hint must be LEFT-aligned at the frame indent: %q", hint)
	}
}

// TestMonitorCtrlCHintLeftAligned: the hint starts at the frame's shared
// indent (LEFT edge), its visible width independent of the terminal width —
// mirroring the right-aligned open-source tagline (2026-11-22 feedback
// round, superseding the right-flush lock and its byte-equal right-edge
// pins).
func TestMonitorCtrlCHintLeftAligned(t *testing.T) {
	hint := monitorANSIRe.ReplaceAllString(monitorCtrlCHint(), "")
	if !strings.HasPrefix(hint, "    ctrl+c to quit") {
		t.Fatalf("ctrl+c hint must start at the frame indent: %q", hint)
	}
	if got := tuiVisibleWidth(hint); got != sflLeftPad+len("ctrl+c to quit") {
		t.Fatalf("ctrl+c hint width %d, want %d (indent + label, width-independent): %q",
			got, sflLeftPad+len("ctrl+c to quit"), hint)
	}
}

// --- #11: exit summary on pipes, suppressed under -silent ---

// TestMonitorExitSummaryOnPipeAndSilent: the one-line session summary
// prints on a pipe after the interrupt message; -silent suppresses it (a
// final state is prose, not a frame).
func TestMonitorExitSummaryOnPipeAndSilent(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "Passwords.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://sum.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	var stderr string
	stderr = captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	for _, want := range []string{"COMPLETE", "Runs", "Unique", "Dupes", "Removed", "0s"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("pipe exit summary missing %q:\n%s", want, stderr)
		}
	}
	if !strings.Contains(stderr, "monitor interrupted") {
		t.Fatalf("interrupt message must precede the summary:\n%s", stderr)
	}
	if strings.Contains(stderr, "\x1b[") {
		t.Fatalf("a pipe session must carry zero ANSI:\n%q", stderr)
	}

	// -silent: no summary, no interrupt message — but the run still happened.
	h2 := newMonitorLoopHarness(t)
	cfg2 := monitorTestConfig(t, watched)
	cfg2.Silent = true
	var loopErr2 error
	var stderr2 string
	stderr2 = captureMonitorStderr(t, func() {
		go h2.stopBetweenBatches(500 * time.Millisecond)
		loopErr2 = runMonitor(cfg2, 20*time.Millisecond)
	})
	if loopErr2 != nil {
		t.Fatalf("runMonitor silent: %v", loopErr2)
	}
	if code := <-h2.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if strings.Contains(stderr2, "COMPLETE") || strings.Contains(stderr2, "Runs") || strings.Contains(stderr2, "monitor interrupted") {
		t.Fatalf("-silent must suppress the summary and interrupt prose:\n%s", stderr2)
	}
}

// --- #14: the session debug log ---

// TestMonitorDebugSessionLog: with -debug the loop writes its own session
// debug file (one per invocation, in the -o dir) carrying the lifecycle
// lines; -silent does not gate it (debug output is a file, not stdout).
func TestMonitorDebugSessionLog(t *testing.T) {
	for _, silent := range []bool{false, true} {
		t.Run(fmt.Sprintf("silent=%v", silent), func(t *testing.T) {
			h := newMonitorLoopHarness(t)
			watched := t.TempDir()
			src := filepath.Join(watched, "Passwords.zip")
			writeHistoryZip(t, src, "Passwords.txt", "URL: https://dbg.example\nUSER: u\nPASS: p\n")
			cfg := monitorTestConfig(t, watched)
			cfg.Debug = true
			cfg.Silent = silent
			var loopErr error
			_ = captureMonitorStderr(t, func() {
				go h.stopAfter("DONE", 1, 5*time.Second)
				loopErr = runMonitor(cfg, 20*time.Millisecond)
			})
			if loopErr != nil {
				t.Fatalf("runMonitor: %v", loopErr)
			}
			if code := <-h.exitCod; code != 130 {
				t.Fatalf("exit code = %d, want 130", code)
			}
			matches, err := filepath.Glob(filepath.Join(cfg.OutputDir, "sfl_monitor_debug_*.log"))
			if err != nil || len(matches) != 1 {
				t.Fatalf("one session monitor debug log expected, got %v (err=%v)", matches, err)
			}
			body, err := os.ReadFile(matches[0])
			if err != nil {
				t.Fatal(err)
			}
			got := string(body)
			for _, want := range []string{
				"monitor: watching",
				"poll: ",
				"run: start",
				"run: end",
				"interrupt: session summary",
			} {
				if !strings.Contains(got, want) {
					t.Fatalf("debug log missing %q:\n%s", want, got)
				}
			}
		})
	}
}

// The frame must fit one-row-shy of the terminal height WITH its chrome —
// the footer taglines and the ctrl+c hint are never clipped by the table.
// (The subtitle line made the fixed-shape frame 10+N rows: on a 24-row
// terminal the tail — the hint — was cut once the table filled.)
// termHeight() falls back to 24 on a non-TTY, so the budget here is 23.
func TestMonitorFrameFitsTerminalHeightWithFullTable(t *testing.T) {
	tbl := monitortable.New()
	for i := 0; i < monitorMaxRows; i++ {
		idx := tbl.Start(1, 64)
		tbl.Finish(idx, 1, 64, 10, 2, 1)
	}
	var totals monitorTotals
	totals.publish(10, 2, 1)
	lines := monitorFrameLines(tbl, time.Now(), time.Now().Add(time.Second), &totals, "", nil, false)
	budget := termHeight() - 1
	if len(lines) > budget {
		t.Fatalf("monitor frame renders %d rows, terminal budget %d — footer would clip:\n%s",
			len(lines), budget, strings.Join(lines, "\n"))
	}
	if hint := lines[len(lines)-1]; !strings.Contains(hint, "ctrl+c to quit") {
		t.Fatalf("last frame row is not the ctrl+c hint (clipped?):\n%s", strings.Join(lines, "\n"))
	}
}

// Mirror of the sfu title-color pin (TestMonitorRunningCountdownMuted,
// 2026-11-23 owner feedback: the monitor title keeps its color during a
// run, only the elapsed timer fades to gray): sfl's header renders the
// MONITOR tag in the ok style and the elapsed timer muted on EVERY frame,
// running or idle — pin both so the family stays in the demanded state.
func TestMonitorHeaderTitleColoredTimerMuted(t *testing.T) {
	old := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)

	tbl := monitortable.New()
	tbl.Start(1, 10)
	// started = now: the elapsed timer formats to a stable 0s in both the
	// render and these assertions (no second-boundary flake).
	started := time.Now()
	lines := monitorFrameLines(tbl, started, time.Now().Add(30*time.Second), &monitorTotals{}, "", nil, false)
	var hdr string
	for _, ln := range lines {
		if strings.Contains(ln, "MONITOR") {
			hdr = ln
			break
		}
	}
	if hdr == "" {
		t.Fatalf("frame missing the MONITOR header:\n%s", strings.Join(lines, "\n"))
	}
	if tag := sflOkStyle.Render("[sfl] MONITOR (30s)"); !strings.Contains(hdr, tag) {
		t.Fatalf("MONITOR tag lost the ok style:\nwant %q\n%s", tag, hdr)
	}
	if tag := sflMutedStyle.Render("[sfl] MONITOR (30s)"); strings.Contains(hdr, tag) {
		t.Fatalf("MONITOR tag rendered muted:\n%s", hdr)
	}
	if timer := sflMutedStyle.Render("0s"); !strings.Contains(hdr, timer) {
		t.Fatalf("elapsed timer is not muted:\nwant %q\n%s", timer, hdr)
	}
	if timer := sflOkStyle.Render("0s"); strings.Contains(hdr, timer) {
		t.Fatalf("elapsed timer rendered in the ok style:\n%s", hdr)
	}
	zero := monitorFrameLines(tbl, time.Now(), time.Now().Add(-time.Second), &monitorTotals{}, "", nil, false)[1]
	grey := lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "240", Dark: "245"}).Render("(0s)")
	if want := sflOkStyle.Render("[sfl] MONITOR") + " " + grey; !strings.Contains(zero, want) {
		t.Errorf("expired countdown must have its own neutral non-bold span: %q, want %q", zero, want)
	}
	if !strings.Contains(monitorANSIRe.ReplaceAllString(zero, ""), "MONITOR (0s)") ||
		!strings.Contains(zero, sflMutedStyle.Render("0s")) {
		t.Errorf("expired countdown changed visible title or elapsed: %q", zero)
	}
	oldWidth := termWidthFull
	t.Cleanup(func() { termWidthFull = oldWidth })
	// Force a cut inside the gray suffix, then below the title-rule floor.
	for _, width := range []int{23, 7} {
		termWidthFull = func() int { return width }
		line := monitorFrameLines(tbl, started, time.Now().Add(-time.Second), &monitorTotals{}, "", nil, false)[1]
		spans := regexp.MustCompile(`\x1b\[[0-9;]*m`).FindAllString(line, -1)
		if tuiVisibleWidth(line) > width || len(spans) == 0 || spans[len(spans)-1] != "\x1b[0m" {
			t.Errorf("width %d leaves an over-wide or unterminated color span: %q", width, line)
		}
	}
}

// TestMonitorQuietExitGate: the exit summary is quiet ONLY for a session
// whose final table rendered NO rows and nothing was skipped. Runs carries
// the table's row count (tbl.Count), so every session the table renders —
// all-failed, all-STOPPED, failed-then-skip — shows its real row count
// (supersedes the old unit-counted quiet rule, whose "Runs 0 would misread"
// rationale is void now that Runs = table rows).
func TestMonitorQuietExitGate(t *testing.T) {
	// 1. Idle session (0 rows, 0 skipped) -> nil
	var empty monitorTotals
	if lines := empty.summaryLines(time.Minute, 80, 0, "", ""); lines != nil {
		t.Fatalf("idle session produced summary lines: %v", lines)
	}

	// 2. All-skipped session (0 rows, skipped > 0) -> non-nil summary box
	var skipped monitorTotals
	skipped.addSkipped()
	skippedLines := skipped.summaryLines(time.Minute, 80, 0, "", "")
	if skippedLines == nil {
		t.Fatalf("all-skipped session must produce summary lines")
	}
	skippedStr := strings.Join(skippedLines, "\n")
	for _, want := range []string{"COMPLETE", "Runs", "Skipped"} {
		if !strings.Contains(skippedStr, want) {
			t.Errorf("all-skipped summary missing %q:\n%s", want, skippedStr)
		}
	}

	// 3. All-failed session (1 FAILED row, 0 units) -> renders "Runs 1"
	// with zero data sums (supersedes the old all-failed quiet pin: the
	// FAILED row is visible in the table, so the summary must count it).
	var failed monitorTotals
	failedRows := monitortable.New()
	failedRows.Start(1, 64)
	failedRows.Fail(0, 1, 64, 0, 0, 0, "password?")
	failedLines := failed.summaryLines(time.Minute, 80, failedRows.Count(), "", "")
	if failedLines == nil {
		t.Fatalf("all-failed session must produce summary lines")
	}
	failedStr := stripANSI(strings.Join(failedLines, "\n"))
	for _, want := range []string{"COMPLETE", "Runs", "Unique", "Dupes", "Removed"} {
		if !strings.Contains(failedStr, want) {
			t.Errorf("all-failed summary missing %q:\n%s", want, failedStr)
		}
	}
	if !regexp.MustCompile(`(?m)Runs +1\b`).MatchString(failedStr) {
		t.Errorf("all-failed summary must show the table's row count (Runs 1):\n%s", failedStr)
	}

	// 4. Ingested session (1 row, unit sums) -> non-nil summary box
	var normal monitorTotals
	normal.addRun("logs.zip", 10, 2, 1, envStats{}, cookieStats{})
	normalLines := normal.summaryLines(time.Minute, 80, 1, "", "")
	if normalLines == nil {
		t.Fatalf("normal session must produce summary lines")
	}
	normalStr := strings.Join(normalLines, "\n")
	for _, want := range []string{"COMPLETE", "Runs", "Unique", "Dupes", "Removed"} {
		if !strings.Contains(normalStr, want) {
			t.Errorf("normal summary missing %q:\n%s", want, normalStr)
		}
	}

	// 5. Failed-then-skip (1 FAILED row, then a history-skip poll):
	// renders "Runs 1 · Skipped 1" — the honest shape the old F1 gate
	// suppressed under unit-count semantics ("Runs 0 · Skipped 1").
	var failedSkipped monitorTotals
	failedSkipped.addSkipped()
	fsLines := failedSkipped.summaryLines(time.Minute, 80, 1, "", "")
	if fsLines == nil {
		t.Fatalf("failed-then-skip session must produce summary lines")
	}
	fsStr := stripANSI(strings.Join(fsLines, "\n"))
	if !strings.Contains(fsStr, "Runs") || !strings.Contains(fsStr, "Skipped") {
		t.Errorf("failed-then-skip summary missing Runs/Skipped rows:\n%s", fsStr)
	}

	// 6. Failure never suppresses a session that DID ingest (rows > 0 wins).
	var failedThenIngest monitorTotals
	failedThenIngest.addRun("logs.zip", 10, 2, 1, envStats{}, cookieStats{})
	if lines := failedThenIngest.summaryLines(time.Minute, 80, 2, "", ""); lines == nil {
		t.Fatalf("failed-then-ingested session must produce summary lines")
	}
}

// TestMonitorFailedThenSkipSummaryE2E (supersedes the F1 quiet pin): the
// poll AFTER a failed sweep — the failed unit is recorded, so the next
// sweep's pre-check SKIPS it and `skipped` grows past 0. The summary shows
// the table's real row count: "Runs 1 · Skipped 1" (the honest shape the
// old unit-counted gate suppressed as "Runs 0 · Skipped 1").
func TestMonitorFailedThenSkipSummaryE2E(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	bad := filepath.Join(watched, "bad.zip")
	writeHistoryZip(t, bad, "Passwords.txt", "URL: https://bad.example\nUSER: u\nPASS: p\n")
	raw, err := os.ReadFile(bad)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0xFF
	if err := os.WriteFile(bad, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// Stop between batches well past the second poll: sweep 1 fails
		// and records the unit, sweep 2 skips it (skipped > 0).
		go h.stopBetweenBatches(400 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if !strings.Contains(stderr, "sfl: monitor interrupted — cleaning up and exiting") {
		t.Fatalf("stderr missing interrupt message:\n%s", stderr)
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if !strings.Contains(plain, "COMPLETE") {
		t.Fatalf("failed-then-skip session must render the summary box:\n%s", stderr)
	}
	if !regexp.MustCompile(`(?m)Runs +1\b`).MatchString(plain) {
		t.Fatalf("summary must show the table's row count (Runs 1):\n%s", stderr)
	}
	if !regexp.MustCompile(`(?m)Skipped +1\b`).MatchString(plain) {
		t.Fatalf("summary must show the history skip (Skipped 1):\n%s", stderr)
	}
}

// TestMonitorAllFailedSummaryE2E (supersedes the old all-failed quiet pin):
// an all-failed session interrupted by Ctrl+C renders the summary box with
// the table's real row count — "Runs 1" over zero data sums, matching the
// FAILED row the final snapshot shows.
func TestMonitorAllFailedSummaryE2E(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	bad := filepath.Join(watched, "bad.zip")
	writeHistoryZip(t, bad, "Passwords.txt", "URL: https://bad.example\nUSER: u\nPASS: p\n")
	raw, err := os.ReadFile(bad)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0xFF
	if err := os.WriteFile(bad, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("FAILED", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if !strings.Contains(stderr, "sfl: monitor interrupted — cleaning up and exiting") {
		t.Fatalf("stderr missing interrupt message:\n%s", stderr)
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if !strings.Contains(plain, "COMPLETE") {
		t.Fatalf("all-failed session must render the summary box:\n%s", stderr)
	}
	if !regexp.MustCompile(`(?m)Runs +1\b`).MatchString(plain) {
		t.Fatalf("summary must show the table's row count (Runs 1):\n%s", stderr)
	}
}

// TestMonitorAllFailedBadgeE2E: the interrupt badge gate is the TABLE count —
// an all-FAILED session (1 FAILED row, 0 units) with -badge writes the badge
// with Runs 1 and no QR block (empty ingested-unit list), mirroring the
// summary box. Guards the call-site gate (runMonitor's `runs > 0`) against
// re-gating on unit sums.
func TestMonitorAllFailedBadgeE2E(t *testing.T) {
	h := newMonitorLoopHarness(t)
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(watched, "bad.zip")
	writeHistoryZip(t, bad, "Passwords.txt", "URL: https://bad.example\nUSER: u\nPASS: p\n")
	raw, err := os.ReadFile(bad)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0xFF
	if err := os.WriteFile(bad, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	badgePath := filepath.Join(dir, "all_failed.svg")
	cfg := monitorTestConfig(t, watched)
	cfg.Badge = badgePath
	var loopErr error
	captureMonitorStderr(t, func() {
		go h.stopAfter("FAILED", 1, 5*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod
	got, err := os.ReadFile(badgePath)
	if err != nil {
		t.Fatalf("all-failed session badge must be written at the table count: %v", err)
	}
	text := svgText(string(got))
	if !regexp.MustCompile(`Runs\D*1(\D|$)`).MatchString(text) {
		t.Fatalf("all-failed badge must show the table's row count (Runs 1):\n%s", text)
	}
	if strings.Contains(string(got), "qrPadGrad") {
		t.Fatalf("all-failed badge (empty ingested-unit list) must omit the QR block:\n%s", text)
	}
}

// TestMonitorQuietExitIdleE2E: an idle session interrupted by Ctrl+C prints
// the interrupt line but NO ✓ COMPLETE box.
func TestMonitorQuietExitIdleE2E(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(400 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if !strings.Contains(stderr, "sfl: monitor interrupted — cleaning up and exiting") {
		t.Fatalf("stderr missing interrupt message:\n%s", stderr)
	}
	if strings.Contains(stderr, "COMPLETE") || strings.Contains(stderr, "Runs") {
		t.Fatalf("idle session must not render summary box:\n%s", stderr)
	}
}

// TestMonitorExitSummaryAllSkippedE2E: an all-skipped session interrupted by
// Ctrl+C prints the summary box with the Skipped row.
func TestMonitorExitSummaryAllSkippedE2E(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	src := filepath.Join(watched, "skip.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://skip.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	recordIntoHistory(t, cfg, src)

	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(400 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if !strings.Contains(stderr, "sfl: monitor interrupted — cleaning up and exiting") {
		t.Fatalf("stderr missing interrupt message:\n%s", stderr)
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if !strings.Contains(plain, "COMPLETE") || !strings.Contains(plain, "Skipped") {
		t.Fatalf("all-skipped session must render summary box with Skipped row:\n%s", stderr)
	}
}

// TestMonitorRowOnlySummaryAndBadge (supersedes the old all-failed quiet
// rule at unit level): a session whose table rendered rows but ingested
// nothing — all-FAILED / all-STOPPED — renders the summary box and badge
// with the table's real row count and zero data sums. Row-only badge: the
// QR Files list is empty -> no QR block (internal/badge empty-Files omit),
// shiny suppressed (Eligible(0,0) false).
func TestMonitorRowOnlySummaryAndBadge(t *testing.T) {
	tbl := monitortable.New()
	tbl.Start(1, 64)
	tbl.Fail(0, 1, 64, 0, 0, 0, "password?")
	tbl.Start(1, 64)
	tbl.Stop(1, 0, 0)

	var totals monitorTotals
	lines := totals.summaryLines(time.Minute, 80, tbl.Count(), "", "")
	if lines == nil {
		t.Fatalf("row-only session (1 FAILED + 1 STOPPED, 0 units) must render the summary box")
	}
	sum := stripANSI(strings.Join(lines, "\n"))
	if !regexp.MustCompile(`(?m)Runs +2\b`).MatchString(sum) {
		t.Fatalf("row-only summary must show the table's row count (Runs 2):\n%s", sum)
	}
	if !strings.Contains(sum, "Unique") || !strings.Contains(sum, "Removed") {
		t.Fatalf("row-only summary missing the data rows:\n%s", sum)
	}

	// Row-only badge: written at the table count, no QR block.
	dir := t.TempDir()
	badgePath := filepath.Join(dir, "row_only.svg")
	pngPath, shinyPath := writeMonitorBadge(badgePath, &totals, tbl.Count(), "20261129_test01")
	if pngPath == "" {
		t.Fatalf("row-only session badge must be written at the table count")
	}
	if shinyPath != "" {
		t.Fatalf("row-only badge must not carry a shiny GIF: %q", shinyPath)
	}
	raw, err := os.ReadFile(pngPath)
	if err != nil {
		t.Fatal(err)
	}
	text := svgText(string(raw))
	if !regexp.MustCompile(`Runs\D*2(\D|$)`).MatchString(text) {
		t.Fatalf("row-only badge must show Runs 2:\n%s", text)
	}
	if strings.Contains(string(raw), "qrPadGrad") || strings.Contains(string(raw), "qr-block") {
		t.Fatalf("row-only badge (empty ingested-unit list) must omit the QR block:\n%s", text)
	}
}
