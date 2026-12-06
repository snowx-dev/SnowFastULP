package main

// Edge fix-round pins (2026-11-22 full-branch review): the badge guard
// covers a FRESH -od library dir (dir intent, not an existing dir), a
// multipart unit whose whole set is a history hit is SKIPPED (logical-item
// comparison, not the physical volume count), and a symlink alias never
// schedules a second unit. RED-validated against the pre-fix tree.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
)

// TestBadgeTargetRefusesLoadedConfig (F1): a -badge target on the config
// file the loader actually loaded is a usage error — the badge write would
// replace the config with SVG. Only a LOADED config is protected: cfg with
// no ConfigFile stays guard-clean.
func TestBadgeTargetRefusesLoadedConfig(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "in.zip")
	writeHistoryZip(t, input, "Passwords.txt", "URL: https://cfg.example\nUSER: u\nPASS: p\n")
	configFile := filepath.Join(dir, "config.toml")
	cfg := runConfig{
		Input:      input,
		ConfigFile: configFile,
		RunStamp:   "20261122_220500",
		Badge:      configFile,
	}
	err := validateBadgeTarget(cfg, cfg.RunStamp)
	if err == nil {
		t.Fatalf("badge on the loaded config must be refused")
	}
	if !strings.Contains(err.Error(), "overlaps protected path") {
		t.Fatalf("want path-arm wording, got: %v", err)
	}
	// A badge inside the config's directory but not ON the config passes.
	cfg.Badge = filepath.Join(dir, "other.svg")
	if err := validateBadgeTarget(cfg, cfg.RunStamp); err != nil {
		t.Fatalf("unrelated badge target must pass: %v", err)
	}
	// No config loaded (ConfigFile ""): nothing extra is protected.
	noCfg := cfg
	noCfg.ConfigFile = ""
	noCfg.Badge = configFile
	if err := validateBadgeTarget(noCfg, noCfg.RunStamp); err != nil {
		t.Fatalf("an unloaded config spelling must not be protected: %v", err)
	}
}

// TestBadgeTargetGuardCoversFreshLibraryDir (F2): a nonexistent, slash-less
// -od path is a DIRECTORY by semantic — the badge guard must refuse a badge
// inside it with the dir-arm wording, even though no directory exists yet
// for os.Stat to see.
func TestBadgeTargetGuardCoversFreshLibraryDir(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "in.zip")
	writeHistoryZip(t, input, "Passwords.txt", "URL: https://fresh.example\nUSER: u\nPASS: p\n")
	fresh := filepath.Join(dir, "freshlib")
	cfg := runConfig{
		Input:      input,
		RunStamp:   "20261122_220000",
		LibraryDir: fresh,
		Badge:      filepath.Join(fresh, "badge.svg"),
	}
	err := validateBadgeTarget(cfg, cfg.RunStamp)
	if err == nil {
		t.Fatalf("badge inside a fresh -od library must be refused")
	}
	if !strings.Contains(err.Error(), "overlaps protected directory") {
		t.Fatalf("want dir-arm wording, got: %v", err)
	}
	// The library dir itself is refused too.
	cfg.Badge = fresh
	if err := validateBadgeTarget(cfg, cfg.RunStamp); err == nil {
		t.Fatalf("badge on a fresh -od library path must be refused")
	}
	// An unrelated badge target still passes.
	cfg.Badge = filepath.Join(dir, "badges", "b.svg")
	if err := validateBadgeTarget(cfg, cfg.RunStamp); err != nil {
		t.Fatalf("unrelated badge target must pass: %v", err)
	}
}

// TestMonitorMultipartAllPartsHistoryHitSkips (F4): a split set whose every
// part is already recorded in history is SKIPPED before any run — no DONE
// row, and the session Σ counts the skip. The pre-fix code compared the
// logical skip count (1 item: the set) against the PHYSICAL volume count
// (3 parts), so `1 == 3` scheduled a redundant rerun.
func TestMonitorMultipartAllPartsHistoryHitSkips(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	setParts := writeSplitZip(t, watched, "set.zip", "Passwords.txt",
		"URL: https://hit.example\nUSER: u\nPASS: p\n", 3)
	cfg := monitorTestConfig(t, watched)
	recordIntoHistory(t, cfg, setParts[0])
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
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if strings.Contains(plain, "DONE") {
		t.Fatalf("a fully history-hit multipart set must be skipped, not rerun:\n%s", plain)
	}
	if !strings.Contains(plain, "Skipped") {
		t.Fatalf("session Σ must count the skip:\n%s", plain)
	}
	// The skip must not loop forever: seen marks the set after the first poll.
	if n := strings.Count(stderr, "monitor interrupted"); n != 1 {
		t.Fatalf("session must end once (interrupt message), got %d", n)
	}
}

// TestMonitorMultipartAllPartsHistoryHitDeleted: under -monitor -del, a
// pre-recorded split set's every volume part is removed on the first-sight
// skip (exact-source DeleteStaged via HistoryCandidate.Paths).
func TestMonitorMultipartAllPartsHistoryHitDeleted(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	setParts := writeSplitZip(t, watched, "set.zip", "Passwords.txt",
		"URL: https://hit.example\nUSER: u\nPASS: p\n", 3)
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	recordIntoHistory(t, cfg, setParts[0])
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
	for _, p := range setParts {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("multipart part %s must be deleted under -del (err=%v):\n%s", p, err, stderr)
		}
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if strings.Contains(plain, "DONE") {
		t.Fatalf("skip-delete must not rerun the set:\n%s", plain)
	}
	if !strings.Contains(plain, "Skipped") {
		t.Fatalf("session Σ must count the skip:\n%s", plain)
	}
}

// TestMonitorMultipartChangedSetStillRuns (F4 counter-case): a set whose
// parts changed after the record (assembly fingerprint mismatch — the
// partial-shape of a multipart hit) must STILL run — the skip comparison
// must never read a non-hit set as skipped.
func TestMonitorMultipartChangedSetStillRuns(t *testing.T) {
	h := newMonitorLoopHarness(t)
	watched := t.TempDir()
	setParts := writeSplitZip(t, watched, "set.zip", "Passwords.txt",
		"URL: https://old.example\nUSER: u\nPASS: p\n", 3)
	cfg := monitorTestConfig(t, watched)
	recordIntoHistory(t, cfg, setParts[0])
	// Replace the set in place: same part paths, different content — the
	// assembly identity no longer matches the record, so the unit runs.
	writeSplitZip(t, watched, "set.zip", "Passwords.txt",
		"URL: https://new.example\nUSER: u2\nPASS: p2\n", 3)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 8*time.Second)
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
		t.Fatalf("a changed set must still run (1 DONE row), got %d:\n%s", got, plain)
	}
	if strings.Contains(plain, "Skipped") {
		t.Fatalf("a changed set must not count as a history skip:\n%s", plain)
	}
}

// TestMonitorUnitsDedupeSymlinkAlias (F5): a source plus its symlink alias
// canonicalize to the SAME key (monitorKey), so the sweep must schedule ONE
// unit for both spellings — the first (path-sorted) spelling wins, and the
// duplicate never doubles the work.
func TestMonitorUnitsDedupeSymlinkAlias(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.zip")
	writeHistoryZip(t, src, "Passwords.txt", "URL: https://alias.example\nUSER: u\nPASS: p\n")
	alias := filepath.Join(dir, "z_alias.zip")
	if err := os.Symlink(src, alias); err != nil {
		t.Skipf("symlink: %v", err)
	}
	cands, err := monitorCandidates(dir, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 2 {
		t.Fatalf("candidates = %d, want both spellings (file + alias)", len(cands))
	}
	if cands[0].key != cands[1].key {
		t.Fatalf("both spellings must share one canonical key: %q vs %q", cands[0].key, cands[1].key)
	}
	units := monitorUnits(cands)
	if len(units) != 1 {
		t.Fatalf("units = %d, want 1 (alias deduped): %+v", len(units), units)
	}
	if units[0].head.key != cands[0].key {
		t.Fatalf("survivor head = %+v, want the first (path-sorted) spelling's key %q", units[0].head, cands[0].key)
	}
	if len(units[0].parts) != 1 || units[0].parts[0].key != cands[0].key {
		t.Fatalf("survivor unit = %+v, want the deduped single-file unit", units[0])
	}
}

// TestMonitorFrameRuleClampBelow8Columns (F3): the title rule repeats to
// width-2*sflLeftPad — at a sub-8-column terminal that count goes negative
// and the render goroutine panics (strings.Repeat). The builder must return
// without panicking and OMIT the rule; at 8+ columns the rule renders.
func TestMonitorFrameRuleClampBelow8Columns(t *testing.T) {
	tbl := monitortable.New()
	old := termWidthFull
	defer func() { termWidthFull = old }()
	termWidthFull = func() int { return 6 }
	var lines []string
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("frame builder panicked at width 6: %v", r)
			}
		}()
		lines = monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", nil, false)
	}()
	for _, ln := range lines {
		if strings.HasPrefix(monitorANSIRe.ReplaceAllString(ln, ""), "    ─") {
			t.Fatalf("the title rule must be omitted below 8 columns: %q", ln)
		}
	}
	// Just past the boundary (9 columns → a 1-cell rule) the rule renders.
	termWidthFull = func() int { return 9 }
	lines = monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", nil, false)
	found := false
	for _, ln := range lines {
		if strings.HasPrefix(monitorANSIRe.ReplaceAllString(ln, ""), "    ─") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the title rule must render at 8 columns:\n%s", strings.Join(lines, "\n"))
	}
}
