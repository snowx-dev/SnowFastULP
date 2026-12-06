package main

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/snowx-dev/SnowFastULP/internal/badge"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// badge-sfu-<YYYYMMDD>_<6 id>.png — the stamped dir-hint filename.
var filepathStampRe = regexp.MustCompile(`^badge-sfu-\d{8}_[a-z0-9]{6}\.png$`)

// the same name unanchored, for finding the badge a run's recap names in its
// own output (recap names are per-run, glob order is not run order).
var badgeNameRe = regexp.MustCompile(`badge-sfu-\d{8}_[a-z0-9]{6}\.png`)

// badgePctOf is the pin oracle for non-degenerate badge shares: re-derives
// round(n/of*100, 1) from the fixture's own numbers instead of hand-copying
// (or calling the badge's sharePctApprox, which would self-confirm).
func badgePctOf(n, of int64) string {
	return fmt.Sprintf("%.1f%%", float64(n)/float64(of)*100)
}

// -badge: every run that prints a final summary writes a badge (PNG by
// default; .svg targets keep the SVG master); a bad target path prints one
// stderr warning and leaves the exit code unchanged.
func TestBadgeE2E(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	// Third line duplicates the first: Lines=3, Unique=2 → the Unique row
	// carries the muted (66.7%) share pin below.
	input := writeHistoryInput(t, dir, "input.txt",
		"https://a.example.com:alice:pw123\nhttps://b.example.com:bob:pw456\nhttps://a.example.com:alice:pw123\n")

	// File path target (explicit .svg → SVG master, no rasterizer needed).
	p := filepath.Join(dir, "b.svg")
	runSFUE2E(t, bin, dir, input, "-badge", p)
	svg := svgText(mustRead(t, p))
	for _, want := range []string{"SnowFastULP", "sfu", "Input", "Lines", "Unique"} {
		if !strings.Contains(svg, want) {
			t.Errorf("badge missing %q:\n%s", want, svg)
		}
	}
	uniqPctRe := regexp.MustCompile(`Unique[0-9,.]+ \([0-9]+\.[0-9]%\)`)
	if !uniqPctRe.MatchString(svg) {
		t.Errorf("Unique row missing the muted share (NN.N%%):\n%s", svg)
	}
	slugRe := regexp.MustCompile(`20[0-9]{6}_[a-z0-9]{6}`)
	if !slugRe.MatchString(svg) {
		t.Errorf("badge missing slug (YYYYMMDD_6 random):\n%s", svg)
	}

	// Trailing-/ dir target resolves to <dir>/badge-sfu-<stamp>.png (PNG
	// default; skipped without a rasterizer on PATH). The written file
	// carries the run's stamp — the same identity the recap names, so the
	// guard-validated path and the written file are the same file.
	bd := filepath.Join(dir, "sub") + "/"
	bdout, _ := runSFUE2EResult(t, bin, dir, input, "-badge", bd)
	matches, gerr := filepath.Glob(filepath.Join(dir, "sub", "badge-sfu-*.png"))
	if gerr != nil || len(matches) != 1 {
		if strings.Contains(bdout, "rasterizer") {
			t.Skipf("no rasterizer on PATH: %s", bdout)
		}
		t.Fatalf("dir-hint target: glob=%v err=%v\n%s", matches, gerr, bdout)
	}
	name := filepath.Base(matches[0])
	if !filepathStampRe.MatchString(name) {
		t.Errorf("dir-hint badge filename must carry the stamp, got %q", name)
	}
	if !strings.Contains(bdout, name) {
		t.Errorf("recap must name the written badge %q:\n%s", name, bdout)
	}

	// Bad target path (parent is a file): refused at usage time (exit 2),
	// input untouched.
	blocked := filepath.Join(dir, "notadir", "x.svg")
	if err := os.WriteFile(filepath.Join(dir, "notadir"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runSFUE2EResult(t, bin, dir, input, "-badge", blocked)
	if err == nil || !strings.Contains(out, "not a directory") {
		t.Fatalf("bad badge parent must be refused at usage:\n%s", out)
	}
	if _, serr := os.Stat(blocked); serr == nil {
		t.Errorf("bad target wrote a badge: %s", blocked)
	}
	if g, rerr := os.ReadFile(input); rerr != nil || len(g) == 0 {
		t.Fatalf("input must survive the refused run: %v", rerr)
	}

	// A runtime-only write failure (parent read-only) stays non-fatal: one
	// stderr warning, exit 0.
	ro := filepath.Join(dir, "ro", "badge.svg")
	if err := os.MkdirAll(filepath.Dir(ro), 0o500); err != nil {
		t.Fatal(err)
	}
	out, err = runSFUE2EResult(t, bin, dir, input, "-badge", ro)
	if err != nil {
		t.Fatalf("runtime badge failure must not change the exit code: %v\n%s", err, out)
	}
	if !strings.Contains(out, "badge: ") {
		t.Errorf("missing stderr warning 'badge: ':\n%s", out)
	}
}

// svgText strips tags so wording pins assert the RENDERED text, not the
// raw SVG source (tspan markup splits label/value runs).
func svgText(s string) string {
	return regexp.MustCompile(`</?[^>]+>`).ReplaceAllString(s, "")
}

// Config-supplied badge: `badge = true` + `badge_dir = "<dir>"` in the config
// file must wire through the same merge path as the flag (CLI wins; config
// used when the flag is unset) — badge-config-bool round: badge is a bool
// and the PNG auto-generates INSIDE badge_dir as badge-sfu-<stamp>.png.
// Runs the binary directly with ONE -config — the loader resolves the first
// -config only, so the shared helper's implicit empty config cannot be used
// here. Deeper arms (file fallback, off arms, CWD default) live in
// badge_config_bool_e2e_test.go.
func TestBadgeFromConfig(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt",
		"https://a.example.com:alice:pw123\n")
	badgeDir := filepath.Join(dir, "cfg-badges")
	if err := os.MkdirAll(badgeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "badge-config.toml")
	cfg := "[sfu]\nbadge = true\nbadge_dir = \"" + filepath.ToSlash(badgeDir) + "/\"\n"
	if err := os.WriteFile(configPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-config", configPath, "-no-tui", "-no-update-check", input)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(dir, "data-home"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config-home"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sfu failed: %v\n%s", err, out)
	}
	pngs, gerr := filepath.Glob(filepath.Join(badgeDir, "badge-sfu-*.png"))
	if gerr != nil || len(pngs) != 1 {
		t.Fatalf("config badge_dir must hold exactly ONE auto-named PNG, got %v (err=%v)", pngs, gerr)
	}
	if n, _ := filepath.Glob(filepath.Join(dir, "badge-sfu-*.png")); len(n) != 0 {
		t.Errorf("no badge PNG may land in the CWD when badge_dir is set, got %v", n)
	}
	// The wording contract ("SnowFastULP", "COMPLETE") stays pinned on the SVG
	// master in badge_test.go/monitor_badge_test.go; the PNG here only proves
	// the config arm really rendered and wrote the raster.
	data, rerr := os.ReadFile(pngs[0])
	if rerr != nil {
		t.Fatal(rerr)
	}
	if len(data) < 8 || string(data[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Errorf("config badge %s is not a PNG (head %q)", pngs[0], data[:min(8, len(data))])
	}
}

// A -badge target that overlaps an input is refused before the run: the
// badge write would truncate the input file at end of run.
func TestBadgeCollidesWithInputRefused(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt", "https://a.example.com:alice:pw1\n")
	target := filepath.Join(dir, "input.txt")
	out, err := runSFUE2EResult(t, bin, dir, input, "-badge", target)
	if err == nil {
		t.Fatalf("badge collision with input must be refused:\n%s", out)
	}
	if !strings.Contains(out, "overlaps protected path") {
		t.Fatalf("expected collision wording, got:\n%s", out)
	}
	got, rerr := os.ReadFile(input)
	if rerr != nil || len(got) == 0 {
		t.Fatalf("input must survive untouched: %v", rerr)
	}
}

// Bare -badge (no value): the badge lands in the CWD as badge-sfu-<stamp>.png
// and the summary carries the badge output path as an output row.
func TestBadgeBareDefaultsToCWD(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt",
		"https://a.example.com:alice:pw123\nhttps://b.example.com:bob:pw456\n")
	// The bare form needs no value token: the input goes FIRST, -badge last
	// (a non-flag token after -badge would be its space-form value).
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-config", filepath.Join(dir, "config.toml"),
		"-no-tui", "-no-update-check", input, "-badge")
	cmd.Dir = dir
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sfu failed: %v\n%s", err, outBytes)
	}
	out := string(outBytes)
	bareMatches, gerr := filepath.Glob(filepath.Join(dir, "badge-sfu-*.png"))
	if gerr != nil || len(bareMatches) != 1 {
		if strings.Contains(out, "rasterizer") {
			t.Skipf("no rasterizer on PATH: %s", out)
		}
		t.Fatalf("bare -badge must write badge-sfu-<stamp>.png in the CWD: glob=%v err=%v", bareMatches, gerr)
	}
	bareName := filepath.Base(bareMatches[0])
	if !filepathStampRe.MatchString(bareName) {
		t.Errorf("bare -badge filename must carry the stamp, got %q", bareName)
	}
	if !strings.Contains(out, bareName) {
		t.Errorf("summary must carry the badge output path %q:\n%s", bareName, out)
	}
	// The Badge row must show the badge's FULL path (owner ask, 2026-12-02):
	// the bare target resolves under the CWD, where the old CWD-relative
	// display collapsed the row to the bare file name. A long temp CWD can
	// wrap the row on '/', so fall back to the newline-flattened output —
	// pathdisp.WrapSlash's line join reproduces the path exactly, and the
	// row's 4-space inset is what a wrap breaks the match on.
	if !strings.Contains(out, bareMatches[0]) &&
		!strings.Contains(newlinePadRe.ReplaceAllString(out, ""), bareMatches[0]) {
		t.Errorf("summary must show the badge's full path %q:\n%s", bareMatches[0], out)
	}
}

// newlinePadRe flattens wrapped footer rows: a newline plus the row's
// leading inset (both cmds pad path rows with 4 spaces).
var newlinePadRe = regexp.MustCompile(`\n +`)

// THE badge-stamp fix: two runs with the SAME dir-hint target write two
// distinct stamped files — a rerun never overwrites a previous run's badge —
// and each recap names the file its own run wrote (guard/write parity).
func TestBadgeDirHintTwoRunsNoClobber(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt",
		"https://a.example.com:alice:pw123\nhttps://b.example.com:bob:pw456\n")
	bd := filepath.Join(dir, "badges") + "/"
	out1, _ := runSFUE2EResult(t, bin, dir, input, "-badge", bd)
	first, gerr := filepath.Glob(filepath.Join(dir, "badges", "badge-sfu-*.png"))
	if gerr != nil || len(first) != 1 {
		if strings.Contains(out1, "rasterizer") {
			t.Skipf("no rasterizer on PATH: %s", out1)
		}
		t.Fatalf("first run: glob=%v err=%v\n%s", first, gerr, out1)
	}
	out2, _ := runSFUE2EResult(t, bin, dir, input, "-badge", bd)
	both, gerr := filepath.Glob(filepath.Join(dir, "badges", "badge-sfu-*.png"))
	if gerr != nil || len(both) != 2 {
		t.Fatalf("two runs must write two stamped files, got %v (err %v)\n%s", both, gerr, out2)
	}
	// Each recap names its own run's badge file — derive the per-run names
	// from the recaps and compare against the directory as a set. Never
	// glob order: two crypto/rand run IDs sharing a date prefix make glob
	// order a coin flip versus run order.
	name1, name2 := badgeNameRe.FindString(out1), badgeNameRe.FindString(out2)
	if name1 == "" || name2 == "" {
		t.Fatalf("each recap must name its own badge: %q / %q", out1, out2)
	}
	if name1 == name2 {
		t.Fatalf("two runs must write two distinct badges, both recaps name %q", name1)
	}
	written := map[string]bool{filepath.Base(both[0]): true, filepath.Base(both[1]): true}
	if !written[name1] || !written[name2] {
		t.Fatalf("recapped badges %q/%q must both be the on-disk files %v", name1, name2, both)
	}
}

// TestBadgeRemovedRowNoMinus pins the round-5 wording: the Removed row's
// counts carry NO minus sign (U+2212 or ASCII) — the Removed label + the
// "run dupes"/"in library" unit text already say it's a removal.
func TestBadgeRemovedRowNoMinus(t *testing.T) {
	m := &ulpengine.Metrics{}
	m.LinesRead.Store(9)
	m.LinesAccepted.Store(8)
	m.LinesUnique.Store(2)
	m.LinesSkippedByDest.Store(5)
	r := &ulpengine.Resolved{}
	r.Cfg.Inputs = []string{"/tmp/in/a.txt"}
	d := buildBadgeData("20261125_test", true, m, r)
	var removed *badge.Row
	for i := range d.Rows {
		if d.Rows[i].Label == "Removed" {
			removed = &d.Rows[i]
		}
	}
	if removed == nil {
		t.Fatal("dupes + library skips must produce a Removed row")
	}
	if len(removed.Bullets) != 2 {
		t.Fatalf("got %d bullets, want 2 (run dupes + in library)", len(removed.Bullets))
	}
	for _, b := range removed.Bullets {
		if strings.ContainsAny(b.Num, "−-") {
			t.Errorf("Removed count %q must not carry a minus sign", b.Num)
		}
	}
	if removed.Bullets[0].Num != "1" || removed.Bullets[1].Num != "5" {
		t.Errorf("Num = %q / %q, want the bare formatted counts 1 / 5", removed.Bullets[0].Num, removed.Bullets[1].Num)
	}
}

// TestBadgeRejectedBullet pins the 2026-11-27 rejected bullet (user request;
// the design audit's deliberate omission is superseded): value = LinesRejected,
// share denominator = LinesRead (the recap's own expression — the mirror rule,
// never a re-derivation). 2026-12-01: run dupes and in library share LinesRead
// too, completing recap-parity with the one-shot recap's shared denominator.
// The TestBadgeRemovedRowNoMinus fixture (LinesRejected = 0) doubles as the
// zero arm: no rejected bullet there. The degenerate all-rejects share (100%)
// displays plainly like every other exact wall (2026-11-28 always-show).
func TestBadgeRejectedBullet(t *testing.T) {
	m := &ulpengine.Metrics{}
	m.LinesRead.Store(100)
	m.LinesAccepted.Store(60)
	m.LinesUnique.Store(30)
	m.LinesSkippedByDest.Store(10)
	m.LinesRejected.Store(40)
	r := &ulpengine.Resolved{}
	r.Cfg.Inputs = []string{"/tmp/in/a.txt"}
	d := buildBadgeData("20261127_rej", true, m, r)
	var removed *badge.Row
	for i := range d.Rows {
		if d.Rows[i].Label == "Removed" {
			removed = &d.Rows[i]
		}
	}
	if removed == nil {
		t.Fatal("rejects must produce a Removed row")
	}
	if len(removed.Bullets) != 3 {
		t.Fatalf("got %d bullets, want 3 (rejected + run dupes + in library)", len(removed.Bullets))
	}
	b := removed.Bullets[0]
	if b.Text != "rejected" {
		t.Errorf("first bullet %q, want rejected (order: rejected → run dupes → in library)", b.Text)
	}
	if b.Num != "40" {
		t.Errorf("Num %q, want the bare formatted LinesRejected 40", b.Num)
	}
	if b.Pct != "40.0%" {
		t.Errorf("Pct %q, want the LinesRead share 40.0%%", b.Pct)
	}
	// 2026-12-01: all Removed bullets share LinesRead. Shares re-derived
	// from the fixture's own numbers: dup = 60-30-10 = 20, skip = 10.
	if got := removed.Bullets[1].Pct; got != badgePctOf(60-30-10, 100) {
		t.Errorf("run dupes Pct %q, want the LinesRead share %s", got, badgePctOf(60-30-10, 100))
	}
	if got := removed.Bullets[2].Pct; got != badgePctOf(10, 100) {
		t.Errorf("in-library Pct %q, want the LinesRead share %s", got, badgePctOf(10, 100))
	}

	// Degenerate all-rejects run (read == rejected, exact wall): 2026-11-28
	// always-show decision supersedes ShareParen's suppression — the exact
	// wall displays plainly, the near-walls would carry "~".
	m2 := &ulpengine.Metrics{}
	m2.LinesRead.Store(100)
	m2.LinesRejected.Store(100)
	d2 := buildBadgeData("20261127_rej", true, m2, r)
	for i := range d2.Rows {
		if d2.Rows[i].Label != "Removed" {
			continue
		}
		if len(d2.Rows[i].Bullets) != 1 {
			t.Fatalf("all-rejects: got %d bullets, want 1", len(d2.Rows[i].Bullets))
		}
		if d2.Rows[i].Bullets[0].Pct != "100.0%" {
			t.Errorf("all-rejects Pct %q, want the exact wall shown plainly as 100.0%% (2026-11-28 always-show)", d2.Rows[i].Bullets[0].Pct)
		}
		if d2.Rows[i].Bullets[0].Num != "100" {
			t.Errorf("all-rejects Num %q, want 100", d2.Rows[i].Bullets[0].Num)
		}
		return
	}
	t.Fatal("all-rejects run must produce a Removed row")
}

// TestBadgeDegenerateSharesAlwaysShow pins the 2026-11-28 always-show decision
// on the user's two REAL degenerate runs (both reachable states: read =
// accepted + rejected at the increment sites):
//
//   - the 18bgyv shape: Unique 1/1,190,237 (0.00008% → ~0%) — suppressed
//     before and the user's report; in library moved to the LinesRead
//     denominator 2026-12-01: 1,190,236/1,235,505 → 96.3%, non-degenerate;
//   - the 50k9aa tiny-dupes shape: run dupes 15/1,146,760 (0.0013% → ~0%);
//   - the exact-wall library arm: skippedByDest == LinesRead (every line
//     read was already in the library — only possible with zero rejects)
//     → in library shows the exact 100.0%.
func TestBadgeDegenerateSharesAlwaysShow(t *testing.T) {
	// 18bgyv: Lines 1,235,505 | accepted 1,190,237 | unique 1 | dup 0 |
	// skippedByDest 1,190,236 | rejected 45,268.
	m := &ulpengine.Metrics{}
	m.LinesRead.Store(1_235_505)
	m.LinesAccepted.Store(1_190_237)
	m.LinesUnique.Store(1)
	m.LinesSkippedByDest.Store(1_190_236)
	m.LinesRejected.Store(45_268)
	r := &ulpengine.Resolved{}
	r.Cfg.Inputs = []string{"/tmp/in/a.txt"}
	d := buildBadgeData("20261128_18bgyv", true, m, r)
	svg := svgText(string(badge.Render(d)))
	for _, want := range []string{
		badgePctOf(1_190_236, 1_235_505), // in-library of LinesRead (was ~100% of accepted)
		"1 (~0%)",                        // the Unique row's always-show share (keeps accepted)
		"45,268 (3.7%) rejected",
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("18bgyv shape missing %q:\n%s", want, svg)
		}
	}
	var lib *badge.Row
	for i := range d.Rows {
		if d.Rows[i].Label == "Removed" {
			lib = &d.Rows[i]
		}
	}
	if lib == nil || len(lib.Bullets) != 2 || lib.Bullets[1].Pct != badgePctOf(1_190_236, 1_235_505) {
		t.Fatalf("18bgyv in-library bullet must carry the LinesRead share %q, got %+v",
			badgePctOf(1_190_236, 1_235_505), lib)
	}
	if strings.Contains(svg, "(15.0%)") {
		t.Error("sanity: unexpected share leaked into the 18bgyv shape")
	}

	// 50k9aa: Lines 1,146,760 | accepted 1,112,030 | unique 1,572 | dup 15 |
	// skippedByDest 1,110,443 | rejected 34,730.
	m2 := &ulpengine.Metrics{}
	m2.LinesRead.Store(1_146_760)
	m2.LinesAccepted.Store(1_112_030)
	m2.LinesUnique.Store(1_572)
	m2.LinesSkippedByDest.Store(1_110_443)
	m2.LinesRejected.Store(34_730)
	d2 := buildBadgeData("20261128_50k9aa", true, m2, r)
	var removed *badge.Row
	for i := range d2.Rows {
		if d2.Rows[i].Label == "Removed" {
			removed = &d2.Rows[i]
		}
	}
	if removed == nil {
		t.Fatal("50k9aa shape must produce a Removed row")
	}
	for _, b := range removed.Bullets {
		if b.Text == "run dupes" && b.Pct != "~0%" {
			t.Errorf("50k9aa run-dupes Pct %q, want the near-zero wall ~0%% (was suppressed)", b.Pct)
		}
		// 2026-12-01: in library shares LinesRead (was accepted 99.9%).
		if b.Text == "in library" && b.Pct != badgePctOf(1_110_443, 1_146_760) {
			t.Errorf("50k9aa in-library Pct %q, want the LinesRead share %s",
				b.Pct, badgePctOf(1_110_443, 1_146_760))
		}
	}

	// Exact-wall library arm: every line READ was already in the library
	// (unique 0, dup 0, rejected 0, skippedByDest == LinesRead) → in library
	// shows the exact 100.0%, and the Unique row shows the exact 0.0%.
	// (2026-12-01: the wall is now against LinesRead, so the old
	// accepted==skippedByDest arm with 100 rejects no longer hits it.)
	m3 := &ulpengine.Metrics{}
	m3.LinesRead.Store(1_000)
	m3.LinesAccepted.Store(1_000)
	m3.LinesUnique.Store(0)
	m3.LinesSkippedByDest.Store(1_000)
	d3 := buildBadgeData("20261128_exact", true, m3, r)
	svg3 := svgText(string(badge.Render(d3)))
	if !strings.Contains(svg3, "1,000 (100.0%) in library") {
		t.Errorf("exact-wall library share must display plainly as (100.0%%):\n%s", svg3)
	}
	if !strings.Contains(svg3, "0 (0.0%)") {
		t.Errorf("exact-zero Unique share must display plainly as (0.0%%):\n%s", svg3)
	}

	// Session badge stays recap-parity: buildMonitorBadgeData keeps ShareParen
	// suppression (near-wall shares omitted there).
	tot := &monTotals{}
	tot.addRun("/tmp/in/a.txt", 1, 0, 0)
	tot.publish(1, 0, 0)
	sess := buildMonitorBadgeData("20261128_sess", tot)
	if sess.Tool != "sfu" {
		t.Fatal("session badge must build")
	}
	for _, row := range sess.Rows {
		if row.Label != "Unique" {
			continue
		}
		for _, seg := range row.Segs {
			if strings.Contains(seg.Text, "%") {
				t.Errorf("session badge Unique row must stay recap-parity (ShareParen suppression), got %q", seg.Text)
			}
		}
	}
}

// TestBadgeRejectedDenseGrowsCanvas pins the round-19 adaptive height on a
// REALISTIC dense sfu shape (a 17-digit rejected counter wrapping to 2 lines +
// run dupes + a 15-digit library box): the canvas grows past the base QR
// collision floor — bottom 606 > threshold 579 → H 950 (outH 1330) — and the
// QR renders on the grown canvas. Light shapes stay at 920/1288 (the
// TestBadgeRejectedBullet fixture covers that arm).
func TestBadgeRejectedDenseGrowsCanvas(t *testing.T) {
	m := &ulpengine.Metrics{}
	// Reachable state: read = accepted + rejected (the increment sites' own
	// identity — shard.go/pipeline.go). The 17-digit rejected counter wraps
	// to 2 lines and drives the canvas growth.
	m.LinesAccepted.Store(1_000_000_000_000_000)
	m.LinesRejected.Store(12_345_678_901_234_567)
	m.LinesRead.Store(1_000_000_000_000_000 + 12_345_678_901_234_567)
	m.LinesUnique.Store(500_000_000_000_000)
	m.LinesSkippedByDest.Store(499_999_999_999_999)
	r := &ulpengine.Resolved{}
	r.Cfg.Inputs = []string{"/tmp/in/a.txt"}
	d := buildBadgeData("20261127_rej", true, m, r)
	var removed *badge.Row
	for i := range d.Rows {
		if d.Rows[i].Label == "Removed" {
			removed = &d.Rows[i]
		}
	}
	if removed == nil {
		t.Fatal("rejects must produce a Removed row")
	}
	if len(removed.Bullets) != 3 {
		t.Fatalf("got %d bullets, want 3", len(removed.Bullets))
	}
	if removed.Bullets[0].Text != "rejected" || removed.Bullets[1].Text != "run dupes" || removed.Bullets[2].Text != "in library" {
		t.Errorf("bullet order %q/%q/%q, want rejected → run dupes → in library",
			removed.Bullets[0].Text, removed.Bullets[1].Text, removed.Bullets[2].Text)
	}
	if removed.Bullets[0].Pct != "92.5%" {
		t.Errorf("rejected Pct %q, want the LinesRead share 92.5%%", removed.Bullets[0].Pct)
	}
	// 2026-12-01: in library shares LinesRead (was accepted 50.0%); share
	// re-derived from the fixture: 499,999,999,999,999 / (1e15 + 12,345,678,901,234,567).
	if removed.Bullets[2].Pct != badgePctOf(499_999_999_999_999, 1_000_000_000_000_000+12_345_678_901_234_567) {
		t.Errorf("in-library Pct %q, want the LinesRead share %s", removed.Bullets[2].Pct,
			badgePctOf(499_999_999_999_999, 1_000_000_000_000_000+12_345_678_901_234_567))
	}
	svg := string(badge.Render(d))
	if !strings.Contains(svg, `viewBox="0 0 700 950"`) {
		t.Errorf("dense shape must grow the canvas to 950 (bottom 606 → H 950):\n%s", svg)
	}
	if !strings.Contains(svg, `height="1330"`) {
		t.Errorf("dense shape must render at output height 1330 (950 × 1.4)")
	}
	if !strings.Contains(svg, `fill="#f3f5f2"`) {
		t.Error("the grown shape must still render the QR")
	}
}
