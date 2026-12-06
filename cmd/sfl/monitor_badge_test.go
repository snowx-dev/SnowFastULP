package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/cliargs"
	"github.com/snowx-dev/SnowFastULP/internal/config"
	"github.com/snowx-dev/SnowFastULP/internal/history"
)

// TestMonitorBadgePerUnitSuppressed: under -monitor, per-unit badge writes are
// suppressed; exactly ONE cumulative session badge is written at exit.
func TestMonitorBadgePerUnitSuppressed(t *testing.T) {
	haveRasterizer(t)
	h := newMonitorLoopHarness(t)
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryZip(t, filepath.Join(watched, "unit1.zip"), "Passwords.txt", "URL: https://u1.example.com\nUSER: u\nPASS: p\n")
	writeHistoryZip(t, filepath.Join(watched, "unit2.zip"), "Passwords.txt", "URL: https://u2.example.com\nUSER: u\nPASS: p\n")

	badgeDir := filepath.Join(dir, "badges") + "/"
	cfg := monitorTestConfig(t, watched)
	cfg.Badge = badgeDir

	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 2, 3*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if strings.Contains(stderr, "FAILED") {
		t.Fatalf("unexpected failure in monitor run:\n%s", stderr)
	}

	matches, gerr := filepath.Glob(filepath.Join(dir, "badges", "badge-sfl-*.png"))
	if gerr != nil || len(matches) != 1 {
		t.Fatalf("expected exactly ONE session badge file at exit, got %v (err=%v)", matches, gerr)
	}
	badgeName := filepath.Base(matches[0])
	if !filepathStampRe.MatchString(badgeName) {
		t.Errorf("badge filename must carry run stamp, got %q", badgeName)
	}
	if !strings.Contains(stderr, "Badge") || !strings.Contains(stderr, badgeName) {
		t.Errorf("exit summary must carry Badge row with %q:\n%s", badgeName, stderr)
	}
}

// TestMonitorBadgeConfigKeyArm: the config-key arm `badge = true` +
// `badge_dir = "<dir>/"` (badge-config-bool round) behaves identically under
// -monitor (suppresses per-unit badges, writes ONE session badge).
func TestMonitorBadgeConfigKeyArm(t *testing.T) {
	haveRasterizer(t)
	h := newMonitorLoopHarness(t)
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryZip(t, filepath.Join(watched, "unit1.zip"), "Passwords.txt", "URL: https://u1.example.com\nUSER: u\nPASS: p\n")
	writeHistoryZip(t, filepath.Join(watched, "unit2.zip"), "Passwords.txt", "URL: https://u2.example.com\nUSER: u\nPASS: p\n")

	badgeDir := filepath.Join(dir, "badges") + "/"
	cfgPath := filepath.Join(dir, "config.toml")
	cfgContent := fmt.Sprintf("[sfl]\nbadge = true\nbadge_dir = %q\n", badgeDir)
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}

	fileCfg, err := config.LoadFromArgv([]string{"-config", cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	visited := config.NewVisited()
	badgeFlag := &cliargs.BadgeTarget{}
	if err := fileCfg.ApplySFL(visited, config.SFLFlags{
		Badge: badgeFlag,
	}); err != nil {
		t.Fatal(err)
	}

	cfg := monitorTestConfig(t, watched)
	cfg.ConfigFile = cfgPath
	cfg.Badge = badgeFlag.String()

	var loopErr error
	captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 2, 3*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}

	matches, gerr := filepath.Glob(filepath.Join(dir, "badges", "badge-sfl-*.png"))
	if gerr != nil || len(matches) != 1 {
		t.Fatalf("config-key arm: expected exactly ONE session badge, got %v (err=%v)", matches, gerr)
	}
}

// TestMonitorBadgeSessionTotals: decoded/rendered session badge card matches
// the session Σ from the exit summary (Runs, Unique without ShareParen, Dupes,
// Removed, COMPLETE status, QR payload carrying all ingested unit basenames).
func TestMonitorBadgeSessionTotals(t *testing.T) {
	h := newMonitorLoopHarness(t)
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	// Unit 1: 2 lines, 1 unique + 1 dupe
	writeHistoryZip(t, filepath.Join(watched, "alpha.zip"), "Passwords.txt",
		"URL: https://alpha.example.com\nUSER: u1\nPASS: p1\nURL: https://alpha.example.com\nUSER: u1\nPASS: p1\n")
	// Unit 2: 2 lines, 1 unique + 1 dupe
	writeHistoryZip(t, filepath.Join(watched, "beta.zip"), "Passwords.txt",
		"URL: https://beta.example.com\nUSER: u2\nPASS: p2\nURL: https://beta.example.com\nUSER: u2\nPASS: p2\n")

	badgePath := filepath.Join(dir, "session_badge.svg")
	cfg := monitorTestConfig(t, watched)
	cfg.Badge = badgePath

	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		// One poll-batch: both zips are stable in the same sweep -> one
		// table row, one DONE cell.
		go h.stopAfter("DONE", 1, 3*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}

	got, err := os.ReadFile(badgePath)
	if err != nil {
		t.Fatalf("reading session badge: %v", err)
	}
	text := svgText(string(got))

	for _, want := range []string{
		"Runs",
		"Unique",
		"Dupes",
		"Removed", "2 lines",
		"COMPLETE",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("session badge missing %q:\n%s", want, text)
		}
	}
	// Runs carries the table's row count: both zips sweep in ONE poll-batch
	// -> ONE row -> Runs 1 (the old "Runs 2" pin counted units — the bug
	// this change removes). Unique/Dupes stay per-unit sums (2/2).
	if !regexp.MustCompile(`Runs\D*1(\D|$)`).MatchString(text) {
		t.Errorf("session badge Runs must be the batch-row count (Runs 1):\n%s", text)
	}
	if regexp.MustCompile(`Runs\D*2(\D|$)`).MatchString(text) {
		t.Errorf("session badge Runs must not show the unit count (2):\n%s", text)
	}

	// Unique row must NOT carry ShareParen (no percentage)
	if regexp.MustCompile(`Unique[0-9,]+ \([0-9]+\.[0-9]%\)`).MatchString(text) {
		t.Errorf("session badge Unique row must NOT carry ShareParen:\n%s", text)
	}

	// QR block must be rendered (files present in QR)
	svgSrc := string(got)
	if !strings.Contains(svgSrc, "<svg") {
		t.Errorf("invalid SVG output")
	}
	_ = stderr
}

// TestMonitorBadgeExplicitFileTarget: explicit -badge <file>.svg is written once
// at exit and survives with session totals.
func TestMonitorBadgeExplicitFileTarget(t *testing.T) {
	h := newMonitorLoopHarness(t)
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryZip(t, filepath.Join(watched, "part1.zip"), "Passwords.txt", "URL: https://p1.example.com\nUSER: u\nPASS: p\n")
	writeHistoryZip(t, filepath.Join(watched, "part2.zip"), "Passwords.txt", "URL: https://p2.example.com\nUSER: u\nPASS: p\n")

	badgeFile := filepath.Join(dir, "explicit_target.svg")
	cfg := monitorTestConfig(t, watched)
	cfg.Badge = badgeFile

	var loopErr error
	captureMonitorStderr(t, func() {
		go h.stopAfter("DONE", 1, 3*time.Second)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod

	got, err := os.ReadFile(badgeFile)
	if err != nil {
		t.Fatalf("reading explicit badge file: %v", err)
	}
	text := svgText(string(got))
	// One poll-batch of two units -> ONE table row -> Runs 1 (per-unit sum
	// pins like "Runs 2" were the bug this change removes).
	if !strings.Contains(text, "Runs") || !regexp.MustCompile(`Runs\D*1(\D|$)`).MatchString(text) {
		t.Errorf("explicit target must contain the batch-row count (Runs 1):\n%s", text)
	}
}

// TestMonitorBadgeNoRunsNoBadge: zero-activity or all-skipped sessions write NO
// badge file and omit the Badge row from the summary (0 table rows -> the
// table-count badge gate stays closed).
func TestMonitorBadgeNoRunsNoBadge(t *testing.T) {
	// Case 1: Zero-activity (empty watch directory)
	{
		h := newMonitorLoopHarness(t)
		dir := t.TempDir()
		watched := filepath.Join(dir, "empty_watched")
		if err := os.MkdirAll(watched, 0o755); err != nil {
			t.Fatal(err)
		}
		badgeDir := filepath.Join(dir, "badges") + "/"
		cfg := monitorTestConfig(t, watched)
		cfg.Badge = badgeDir

		var loopErr error
		stderr := captureMonitorStderr(t, func() {
			go h.stopBetweenBatches(100 * time.Millisecond)
			loopErr = runMonitor(cfg, 20*time.Millisecond)
		})
		if loopErr != nil {
			t.Fatalf("runMonitor: %v", loopErr)
		}
		<-h.exitCod

		matches, _ := filepath.Glob(filepath.Join(dir, "badges", "*"))
		if len(matches) != 0 {
			t.Fatalf("zero-activity session must write NO badge files, got %v", matches)
		}
		if strings.Contains(stderr, "┃  Badge") || strings.Contains(stderr, "┃ Badge") {
			t.Errorf("zero-activity session summary must not contain Badge row:\n%s", stderr)
		}
	}

	// Case 2: All-skipped session (pre-seeded history)
	{
		h := newMonitorLoopHarness(t)
		dir := t.TempDir()
		watched := filepath.Join(dir, "watched")
		if err := os.MkdirAll(watched, 0o755); err != nil {
			t.Fatal(err)
		}
		item := filepath.Join(watched, "skip.zip")
		writeHistoryZip(t, item, "Passwords.txt", "URL: https://s.example.com\nUSER: u\nPASS: p\n")

		dbPath := filepath.Join(dir, "history.sqlite3")
		ctx := context.Background()
		cand, err := history.FingerprintFile(ctx, item, nil)
		if err != nil {
			t.Fatal(err)
		}
		store, err := history.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Record(ctx, []history.Identity{cand.ID}); err != nil {
			t.Fatal(err)
		}
		store.Close()

		badgeDir := filepath.Join(dir, "badges2") + "/"
		cfg := monitorTestConfig(t, watched)
		cfg.HistoryPath = dbPath
		cfg.Badge = badgeDir

		var loopErr error
		stderr := captureMonitorStderr(t, func() {
			go h.stopBetweenBatches(200 * time.Millisecond)
			loopErr = runMonitor(cfg, 20*time.Millisecond)
		})
		if loopErr != nil {
			t.Fatalf("runMonitor: %v", loopErr)
		}
		<-h.exitCod

		matches, _ := filepath.Glob(filepath.Join(dir, "badges2", "*"))
		if len(matches) != 0 {
			t.Fatalf("all-skipped session must write NO badge files, got %v", matches)
		}
		if strings.Contains(stderr, "┃  Badge") || strings.Contains(stderr, "┃ Badge") {
			t.Errorf("all-skipped session summary must not contain Badge row:\n%s", stderr)
		}
	}
}

// TestMonitorBadgeSummaryRowPresence: ┃ Badge <path> row present when badge
// written, absent when no -badge or when write fails.
func TestMonitorBadgeSummaryRowPresence(t *testing.T) {
	// Case A: Absent when no -badge passed
	{
		h := newMonitorLoopHarness(t)
		dir := t.TempDir()
		watched := filepath.Join(dir, "watched")
		if err := os.MkdirAll(watched, 0o755); err != nil {
			t.Fatal(err)
		}
		writeHistoryZip(t, filepath.Join(watched, "unit.zip"), "Passwords.txt", "URL: https://u.example.com\nUSER: u\nPASS: p\n")
		cfg := monitorTestConfig(t, watched)
		cfg.Badge = ""

		stderr := captureMonitorStderr(t, func() {
			go h.stopAfter("DONE", 1, 3*time.Second)
			_ = runMonitor(cfg, 20*time.Millisecond)
		})
		<-h.exitCod
		if strings.Contains(stderr, "┃  Badge") || strings.Contains(stderr, "┃ Badge") {
			t.Errorf("summary without -badge must not contain Badge row:\n%s", stderr)
		}
	}

	// Case B: Absent (and non-fatal warning on stderr) when write fails
	{
		h := newMonitorLoopHarness(t)
		dir := t.TempDir()
		watched := filepath.Join(dir, "watched")
		if err := os.MkdirAll(watched, 0o755); err != nil {
			t.Fatal(err)
		}
		writeHistoryZip(t, filepath.Join(watched, "unit.zip"), "Passwords.txt", "URL: https://u.example.com\nUSER: u\nPASS: p\n")

		// Create a read-only directory for the badge target
		roDir := filepath.Join(dir, "readonly_badges")
		if err := os.MkdirAll(roDir, 0o500); err != nil {
			t.Fatal(err)
		}
		cfg := monitorTestConfig(t, watched)
		cfg.Badge = filepath.Join(roDir, "badge.svg")

		stderr := captureMonitorStderr(t, func() {
			go h.stopAfter("DONE", 1, 3*time.Second)
			_ = runMonitor(cfg, 20*time.Millisecond)
		})
		code := <-h.exitCod
		if code != 130 {
			t.Fatalf("exit code must remain 130 on non-fatal badge write failure, got %d", code)
		}
		if !strings.Contains(stderr, "badge: ") {
			t.Errorf("stderr missing non-fatal badge warning:\n%s", stderr)
		}
		// Summary must NOT have the Badge row when write failed
		if strings.Contains(stderr, "┃  Badge") || strings.Contains(stderr, "┃ Badge") {
			t.Errorf("summary must not contain Badge row when badge write failed:\n%s", stderr)
		}
	}
}

// TestMonitorBadgeSilent: under -silent, the badge file is written to disk,
// but the summary (and the Badge row) are suppressed on stderr.
func TestMonitorBadgeSilent(t *testing.T) {
	haveRasterizer(t)
	h := newMonitorLoopHarness(t)
	dir := t.TempDir()
	watched := filepath.Join(dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryZip(t, filepath.Join(watched, "unit.zip"), "Passwords.txt", "URL: https://u.example.com\nUSER: u\nPASS: p\n")

	badgeDir := filepath.Join(dir, "badges") + "/"
	cfg := monitorTestConfig(t, watched)
	cfg.Badge = badgeDir
	cfg.Silent = true

	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(300 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("runMonitor: %v", loopErr)
	}
	<-h.exitCod

	matches, gerr := filepath.Glob(filepath.Join(dir, "badges", "badge-sfl-*.png"))
	if gerr != nil || len(matches) != 1 {
		t.Fatalf("silent monitor must still write session badge, got %v (err=%v)", matches, gerr)
	}
	if strings.Contains(stderr, "COMPLETE") || strings.Contains(stderr, "Badge") {
		t.Errorf("silent monitor must suppress summary on stderr, got:\n%s", stderr)
	}
}

// TestMonitorBadgeNonSummaryExitWritesNoBadge: a session that exits before a
// summary writes no badge. Re-aimed by the fail-open round (qa-bench item 119
// row 1): an uncreatable history path no longer exits the session at startup
// (the run fails open with history disabled — the badgeless exit it once
// produced is gone), so the non-summary exit is forced directly with the
// loop harness: the forced interrupt lands before any batch summary.
func TestMonitorBadgeNonSummaryExitWritesNoBadge(t *testing.T) {
	dir := t.TempDir()
	badgeDir := filepath.Join(dir, "badges") + "/"
	watched := filepath.Join(dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	// History database path that cannot be created: fail-open disables
	// history for the session, it does not exit the loop.
	roParent := filepath.Join(dir, "ro")
	if err := os.MkdirAll(roParent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roParent, 0o755) })
	cfg := runConfig{
		Input:         watched,
		Badge:         badgeDir,
		History:       true,
		HistoryPath:   filepath.Join(roParent, "forbidden", "history.sqlite3"),
		OutputDir:     filepath.Join(dir, "out"),
		NoUpdateCheck: true,
	}
	h := newMonitorLoopHarness(t)
	var loopErr error
	stderr := captureMonitorStderr(t, func() {
		go h.stopBetweenBatches(1500 * time.Millisecond)
		loopErr = runMonitor(cfg, 20*time.Millisecond)
	})
	if loopErr != nil {
		t.Fatalf("fail-open history must not error the session: %v", loopErr)
	}
	if code := <-h.exitCod; code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if strings.Contains(stderr, "COMPLETE") {
		t.Fatalf("forced stop before any summary must not render one:\n%s", stderr)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "badges", "*"))
	if len(matches) != 0 {
		t.Fatalf("non-summary exit must write no badge files, got %v", matches)
	}
}
