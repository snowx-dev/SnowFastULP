package main

// Review round 2026-11-22 (full-branch review, sfu-edge lane) pins:
//
//	F1 — the one-shot and monitor-session badge guards must protect the
//	     loaded config file, so `-config X -badge X` is refused (exit 2)
//	     instead of overwriting the config with the SVG at end of run.
//	F2 — a fresh (nonexistent, slash-less) -od/-odr path is a directory by
//	     semantic: the guard needs the dir-intent spelling (trailing
//	     separator) so a badge inside the library is refused.
//	F3 — the monitor frame builder must survive widths below 8 columns
//	     (unit arm; the pty arm lives in the unix-tagged file).
//	F5 — the live progress pct must never exceed the truly-completed share:
//	     the completed file's stale engine snapshot is dropped before the
//	     next sample.
//
// The F4 del-retry and F3 pty pins need the unix e2e harness: they live in
// review_fix3_unix_test.go.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// runSFUArgs runs the scratch binary with a fully explicit argv (no shared
// helper, which would inject its own -config) in an isolated XDG home.
func runSFUArgs(t *testing.T, dir string, argv ...string) (string, int) {
	t.Helper()
	bin := buildSFUE2E(t)
	cmd := exec.Command(bin, argv...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(dir, "data-home"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config-home"))
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run sfu %v: %v\n%s", argv, err, out)
		}
		code = ee.ExitCode()
	}
	return string(out), code
}

// F1: the badge write truncates its target at end of run — a -badge target
// naming the LOADED config file must be refused at usage time (exit 2, the
// overlaps wording), never complete and replace the config with the SVG.
func TestBadgeCollidesWithLoadedConfigRefused(t *testing.T) {
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt", "https://a.example.com:alice:pw1\n")
	cfgPath := filepath.Join(dir, "cfg.toml")
	cfgBody := "[sfu]\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := runSFUArgs(t, dir, "-config", cfgPath, "-no-tui", "-no-update-check",
		"-badge", cfgPath, input)
	if code == 0 {
		t.Fatalf("-config X -badge X completed; the config file was the badge target:\n%s", out)
	}
	if code != exitcode.Usage {
		t.Fatalf("exit = %d, want %d (usage):\n%s", code, exitcode.Usage, out)
	}
	if !strings.Contains(out, "overlaps protected path") {
		t.Fatalf("missing overlaps wording:\n%s", out)
	}
	got, rerr := os.ReadFile(cfgPath)
	if rerr != nil || string(got) != cfgBody {
		t.Fatalf("config file was replaced by the badge: err=%v body=%q", rerr, got)
	}
}

// F1 (monitor arm): the session startup guard protects the loaded config too.
func TestMonitorBadgeCollidesWithLoadedConfigRefused(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.toml")
	cfgBody := "[sfu]\n"
	if err := os.WriteFile(cfgPath, []byte(cfgBody), 0o600); err != nil {
		t.Fatal(err)
	}
	// The shared monitor helper injects its own `-config <dir>/config.toml`
	// FIRST (the loader resolves the first -config), so the loaded file is
	// exactly that path — badge it.
	_, out, code := runMonitorOnce(t, dir, "-badge", cfgPath, "-monitor", "1s", watch)
	if code != exitcode.Usage {
		t.Fatalf("exit = %d, want %d (usage):\n%s", code, exitcode.Usage, out)
	}
	if !strings.Contains(out, "overlaps protected path") {
		t.Fatalf("missing overlaps wording:\n%s", out)
	}
	// The shared monitor helper writes the (empty) config AFTER this test
	// seeds it, so assert the badge never replaced the file: the content is
	// not an SVG. (The one-shot pin above asserts exact-bytes preservation.)
	if got, rerr := os.ReadFile(cfgPath); rerr != nil || strings.Contains(string(got), "<svg") {
		t.Fatalf("config file was replaced by the badge: err=%v body=%q", rerr, got)
	}
}

// F2: a fresh (nonexistent, slash-less) -od path is a directory by semantic;
// the guard needs the dir-intent spelling, so a badge inside the library is
// refused instead of being written into it.
func TestBadgeCollidesWithFreshLibraryDirRefused(t *testing.T) {
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt", "https://a.example.com:alice:pw1\n")
	od := filepath.Join(dir, "lib") // fresh: does not exist yet, no trailing /
	for _, badge := range []string{filepath.Join(od, "b.svg"), od + string(filepath.Separator)} {
		out, code := runSFUArgs(t, dir, "-no-tui", "-no-update-check",
			"-od", od, "-badge", badge, input)
		if code != exitcode.Usage {
			t.Fatalf("badge %q inside fresh -od %q completed (exit %d):\n%s", badge, od, code, out)
		}
		if !strings.Contains(out, "overlaps protected directory") {
			t.Fatalf("missing protected-directory wording:\n%s", out)
		}
	}
}

// F5: the finished batch's engine snapshot (Fraction ~1) must never ride a
// sample between batches — batch start drops it (0.0%), and the coalesced
// run's return drops it again BEFORE the post-run steps, so the ticker never
// paints the finished 100% through the staged-delete/seen phase. (Under
// per-file runs the same hazard lived at the file handover; one run per
// batch since coalescing, 2026-11-30.)
func TestMonitorLivePctStaleSnapshotNoDoubleCount(t *testing.T) {
	eng := &tuiEngine{}
	m := &ulpengine.Metrics{}
	m.Phase.Store(ulpengine.PhaseDone) // a finished run's snapshot: Fraction 1
	eng.mPtr.Store(m)
	eng.rPtr.Store(&ulpengine.Resolved{})
	tbl := monitortable.New()
	render := func() string {
		return strings.Join(tbl.Render(monitorTableRows, 0), "\n")
	}
	live := &liveRow{}
	row := tbl.Start(2, 100)
	live.start(row, eng)
	live.progress(tbl)
	// Batch start, before the run resolved: the previous batch's last
	// snapshot must not leak — 0%.
	if out := render(); !strings.Contains(out, "0.0%") || strings.Contains(out, "100.0%") {
		t.Fatalf("batch-start sample shows stale progress, want 0.0%%:\n%s", out)
	}
	// The run returned (dropEng before the post-run steps): the finished
	// snapshot is dropped → 0.0%, never the stale 100.0%.
	live.dropEng()
	live.progress(tbl)
	out := render()
	if !strings.Contains(out, "0.0%") || strings.Contains(out, "100.0%") {
		t.Fatalf("after the run the pct must be 0.0%%, not the stale-snapshot 100.0%%:\n%s", out)
	}
	live.finish()
}

// F3 (frame builder unit): at 8 columns the content width is 0 and below it
// goes negative — the frame must render without panicking and the title rule
// must collapse (zero-width) instead of a negative strings.Repeat.
func TestMonitorFrameTinyWidthNoPanic(t *testing.T) {
	tbl := monitortable.New()
	for _, w := range []int{0, 1, 6, 7, 8, 9, 86} {
		lines := monitorFrameLines(w, tbl, time.Now(), time.Now().Add(time.Second), &monTotals{}, false, true, nil)
		// The title rule is the third line with no subtitle; the box's
		// own borders also use ─, so pin the title-rule slot directly.
		collapsed := lines[2] == ""
		if w <= 8 && !collapsed {
			t.Fatalf("w=%d: title rule not collapsed (zero/negative content width must render empty):\n%s", w, strings.Join(lines, "\n"))
		}
		if w > 8 && collapsed {
			t.Fatalf("w=%d: bare-indent line found without a collapsed rule:\n%s", w, strings.Join(lines, "\n"))
		}
	}
}
