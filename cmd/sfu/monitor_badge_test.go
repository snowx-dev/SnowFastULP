package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/badge"
	"github.com/snowx-dev/SnowFastULP/internal/history"
)

// Test 1: Per-unit suppression under -monitor (flag arm and config-key arm).
// A session with 2 ingested units writes exactly ONE cumulative badge at exit,
// and zero per-unit badge files.
func TestMonitorBadgePerUnitSuppressedAndSessionBadgeWrittenFlag(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	badges := filepath.Join(dir, "badges")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badges, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryInput(t, watch, "a.txt", "https://a.example.com:alice:pw1\nhttps://a.example.com:alice:pw1\n")
	writeHistoryInput(t, watch, "b.txt", "https://b.example.com:bob:pw2\n")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-badge", badges+"/")
	p.waitStderr(t, "DONE", 20*time.Second)
	code := p.interrupt(t)
	if code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}

	matches, err := filepath.Glob(filepath.Join(badges, "badge-sfu-*.png"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		if strings.Contains(p.stderr.String(), "rasterizer") {
			t.Skipf("no rasterizer on PATH: %s", p.stderr.String())
		}
		t.Fatalf("expected exactly 1 badge file at exit, got %d: %v", len(matches), matches)
	}
	name := filepath.Base(matches[0])
	if !filepathStampRe.MatchString(name) {
		t.Fatalf("badge file %q does not match stamp pattern", name)
	}
	if !strings.Contains(p.stderr.String(), name) {
		t.Fatalf("summary missing badge path %q:\n%s", name, p.stderr.String())
	}
	if !strings.Contains(p.stderr.String(), "Badge") {
		t.Fatalf("summary missing 'Badge' row:\n%s", p.stderr.String())
	}
}

func TestMonitorBadgePerUnitSuppressedAndSessionBadgeWrittenConfig(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	badges := filepath.Join(dir, "badges")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badges, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryInput(t, watch, "a.txt", "https://a.example.com:alice:pw1\n")
	writeHistoryInput(t, watch, "b.txt", "https://b.example.com:bob:pw2\n")

	cfgPath := filepath.Join(dir, "config.toml")
	cfgContent := "[sfu]\nbadge = true\nbadge_dir = \"" + badges + "/\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0o600); err != nil {
		t.Fatal(err)
	}

	bin := buildSFUE2E(t)
	cmd := exec.Command(bin, "-config", cfgPath, "-no-update-check",
		"-history-path", filepath.Join(dir, "hist.db"), "-monitor", "1s", watch)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "cfg"))
	p := &monitorProc{cmd: cmd, stdout: &syncBuf{}, stderr: &syncBuf{}}
	cmd.Stdout, cmd.Stderr = p.stdout, p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start monitor: %v", err)
	}
	waited := false
	p.waited = &waited
	t.Cleanup(func() {
		if !waited {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})

	p.waitStderr(t, "DONE", 20*time.Second)
	code := p.interrupt(t)
	if code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}

	matches, err := filepath.Glob(filepath.Join(badges, "badge-sfu-*.png"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		if strings.Contains(p.stderr.String(), "rasterizer") {
			t.Skipf("no rasterizer on PATH: %s", p.stderr.String())
		}
		t.Fatalf("expected exactly 1 badge file from config badge, got %d: %v", len(matches), matches)
	}
}

// Test 2: Session badge totals match the session summary.
func TestMonitorBadgeTotalsMatchExitSummary(t *testing.T) {
	tot := &monTotals{}
	tot.addBatch()
	tot.addRun("/tmp/in/a.txt", 15, 5, 3)
	tot.addRun("/tmp/in/b.txt", 5, 5, 1)
	tot.addSkipped(2)
	tot.addClean(4200, true, []string{"/tmp/out.txt"})

	d := buildMonitorBadgeData("20261126_testslug", tot)
	if d.Tool != "sfu" {
		t.Fatalf("Tool = %q, want sfu", d.Tool)
	}
	if !d.OK {
		t.Fatalf("OK = %v, want true", d.OK)
	}
	if d.Slug != "20261126_testslug" {
		t.Fatalf("Slug = %q, want 20261126_testslug", d.Slug)
	}
	if d.Library == nil || d.Library.Value != "4,200" || d.Library.Mut != "lines" {
		t.Fatalf("Library = %+v, want 4,200 lines", d.Library)
	}
	if d.QR == nil || len(d.QR.Files) != 2 || d.QR.Files[0] != "/tmp/in/a.txt" || d.QR.Files[1] != "/tmp/in/b.txt" {
		t.Fatalf("QR Files = %+v, want [/tmp/in/a.txt /tmp/in/b.txt]", d.QR)
	}

	rawSVG := badge.Render(d)
	svg := svgText(string(rawSVG))

	// Spot-check Runs, Unique, Removed, and Library text
	for _, want := range []string{
		"SnowFastULP",
		"sfu",
		"COMPLETE",
		"Runs",
		// The Runs row wraps at the W=700 canvas when the skipped segment
		// overflows it — a wrap break at the boundary " · " separator keeps
		// the joined phrase from ever appearing contiguously in the markup
		// (the engine drops the separator on some breaks, keeps it with a
		// double space on others — internal/badge scope). Assert the
		// tokens separately.
		"1 run",
		"2 files ingested",
		"2 files skipped",
		"Unique",
		"20",
		"entries",
		"Removed",
		"4",
		"rejected",
		"10",
		"duplicates",
		"Library",
		"4,200 lines",
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("badge SVG missing %q:\n%s", want, svg)
		}
	}
}

// Test 3: Explicit file target writes once and survives with session totals.
func TestMonitorBadgeExplicitFileTargetSurvives(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryInput(t, watch, "a.txt", "https://a.example.com:alice:pw1\n")
	writeHistoryInput(t, watch, "b.txt", "https://b.example.com:bob:pw2\n")

	badgePath := filepath.Join(dir, "session-badge.svg")
	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-badge", badgePath)
	p.waitStderr(t, "DONE", 20*time.Second)
	code := p.interrupt(t)
	if code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}

	if _, err := os.Stat(badgePath); err != nil {
		t.Fatalf("expected badge file at %s: %v", badgePath, err)
	}
	svg := svgText(mustRead(t, badgePath))
	for _, want := range []string{
		"SnowFastULP",
		"sfu",
		"COMPLETE",
		"Runs",
		"2 files ingested",
		"Unique",
		"2",
		"entries",
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("session badge SVG missing %q:\n%s", want, svg)
		}
	}
}

// Test 4: No-badge cases: all-skipped session and zero-activity session.
// sfu renders a summary when skipped > 0, but writes NO badge/row (runs > 0 gate).
func TestMonitorBadgeAllSkippedWritesNoBadge(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	badges := filepath.Join(dir, "badges")
	histDB := filepath.Join(dir, "hist.db")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badges, 0o755); err != nil {
		t.Fatal(err)
	}
	fileA := writeHistoryInput(t, watch, "a.txt", "https://a.example.com:alice:pw1\n")
	fileB := writeHistoryInput(t, watch, "b.txt", "https://b.example.com:bob:pw2\n")

	// Pre-seed history DB so both files are history hits
	store, err := history.Open(histDB)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, f := range []string{fileA, fileB} {
		cand, ferr := history.FingerprintFile(ctx, f, nil)
		if ferr != nil {
			t.Fatal(ferr)
		}
		if rerr := store.Record(ctx, []history.Identity{cand.ID}); rerr != nil {
			t.Fatal(rerr)
		}
	}
	_ = store.Close()

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-badge", badges+"/")
	// Wait for stability gate and history check to process skips
	time.Sleep(4500 * time.Millisecond)
	code := p.interrupt(t)
	if code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}

	matches, err := filepath.Glob(filepath.Join(badges, "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("all-skipped session must write 0 badge files, got %d: %v", len(matches), matches)
	}
	if strings.Contains(p.stderr.String(), "Badge") {
		t.Fatalf("all-skipped summary must NOT contain a Badge row:\n%s", p.stderr.String())
	}
	// Verify summary DID render because skipped > 0
	if !strings.Contains(p.stderr.String(), "COMPLETE") || !strings.Contains(p.stderr.String(), "2 files skipped") {
		t.Fatalf("expected summary with 2 files skipped:\n%s", p.stderr.String())
	}
}

func TestMonitorBadgeZeroActivityWritesNoBadge(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	badges := filepath.Join(dir, "badges")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badges, 0o755); err != nil {
		t.Fatal(err)
	}

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-badge", badges+"/")
	time.Sleep(300 * time.Millisecond)
	code := p.interrupt(t)
	if code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}

	matches, err := filepath.Glob(filepath.Join(badges, "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("zero-activity session must write 0 badge files, got %d: %v", len(matches), matches)
	}
}

// Test 5: Badge row in exit summary absent when no -badge passed.
func TestMonitorExitSummaryNoBadgeRowWhenUnset(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryInput(t, watch, "a.txt", "https://a.example.com:alice:pw1\n")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p.waitStderr(t, "DONE", 20*time.Second)
	code := p.interrupt(t)
	if code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}
	if strings.Contains(p.stderr.String(), "Badge") {
		t.Fatalf("summary without -badge must NOT render a Badge row:\n%s", p.stderr.String())
	}
}

// Test 6: -silent: badge file still written, summary (and row) suppressed.
func TestMonitorBadgeSilentWritesFileAndSuppressesSummary(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	badges := filepath.Join(dir, "badges")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badges, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryInput(t, watch, "a.txt", "https://a.example.com:alice:pw1\n")

	badgePath := filepath.Join(dir, "silent-badge.svg")
	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-silent", "-badge", badgePath)
	// Give monitor time to pass stability gate and ingest
	time.Sleep(4500 * time.Millisecond)
	code := p.interrupt(t)
	if code != 130 {
		t.Fatalf("exit code = %d, want 130", code)
	}

	if _, err := os.Stat(badgePath); err != nil {
		t.Fatalf("expected badge file at %s under -silent: %v", badgePath, err)
	}
	// Summary must be suppressed under -silent
	if strings.Contains(p.stderr.String(), "COMPLETE") || strings.Contains(p.stderr.String(), "Badge") || strings.Contains(p.stderr.String(), "cleaning up and exiting") {
		t.Fatalf("-silent must suppress summary and exit prose:\n%s", p.stderr.String())
	}
}

// Test 8: Non-summary exit path writes no badge.
func TestMonitorBadgeNonSummaryExitWritesNoBadge(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	badges := filepath.Join(dir, "badges")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badges, 0o755); err != nil {
		t.Fatal(err)
	}

	// Usage error (invalid duration) with -badge
	_, stderr, code := runMonitorOnce(t, dir, "-monitor", "invalid-dur", "-badge", badges+"/", watch)
	if code == 0 {
		t.Fatalf("expected non-zero exit code for invalid duration, got %d", code)
	}
	matches, err := filepath.Glob(filepath.Join(badges, "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("non-summary exit must write 0 badge files, got %d (stderr: %s)", len(matches), stderr)
	}
}
