package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// captureRunStderr redirects os.Stderr (the summary and the badge warning
// print to it) for the duration of fn, returning whatever was written.
func captureRunStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	defer func() {
		os.Stderr = old
		w.Close()
	}()
	fn()
	w.Close()
	return <-done
}

// A summary-writing run with -badge writes the badge: recap rows
// (Input archives, Lines, Unique, Secrets), the run slug, and the COMPLETE
// status. Explicit .svg target → the SVG master (PNG needs a rasterizer;
// the PNG path is covered by internal/badge and cmd/sfs).
func TestRunWritesBadgeWithRecapRows(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "logs.zip")
	// Second block duplicates the first: cred=2, unique=1 → the Unique row
	// carries the muted (50.0%) share pinned below.
	writeEncryptedRunZip(t, archivePath, "ice", "victim/Passwords.txt", "URL: https://zip.example.com\nUSER: u\nPASS: p\nURL: https://zip.example.com\nUSER: u\nPASS: p\n")
	pwPath := filepath.Join(dir, "passwords.txt")
	if err := os.WriteFile(pwPath, []byte("ice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	badgePath := filepath.Join(dir, "badge.svg")
	if err := run(runConfig{
		Input: archivePath, OutputDir: outDir, Password: pwPath, Workers: 1, NoTUI: true,
		RunStamp: "20261122_fq7ctj", Badge: badgePath,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(badgePath)
	if err != nil {
		t.Fatal(err)
	}
	b := svgText(string(got))
	for _, want := range []string{
		"Input", "1 archive",
		"Lines",
		"Unique",
		"Secrets", "files",
		"COMPLETE",
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("badge missing %q:\n%s", want, b)
		}
	}
	if !regexp.MustCompile(`Unique[0-9,]+ \([0-9]+\.[0-9]%\)`).MatchString(b) {
		t.Fatalf("Unique row missing the muted share (NN.N%%):\n%s", b)
	}
	if !regexp.MustCompile(`20261122_[0-9a-z]{6}`).MatchString(b) {
		t.Fatalf("badge missing run slug:\n%s", b)
	}
	if strings.Contains(b, "PARTIAL") {
		t.Fatalf("clean run must not be PARTIAL:\n%s", b)
	}
}

// A badge write failure (target under an existing file) is non-fatal: one
// stderr warning, run outcome unchanged.
func TestRunBadgeFailureIsNonFatal(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "logs", "victim")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "All Passwords.txt"), []byte("URL: https://a.example.com/login\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	// Runtime-only write failure: parent exists but is read-only (the
	// collision guard refuses parent-is-a-file at usage time).
	badgePath := filepath.Join(dir, "ro", "badge.svg")
	if err := os.MkdirAll(filepath.Dir(badgePath), 0o500); err != nil {
		t.Fatal(err)
	}
	var runErr error
	stderr := captureRunStderr(t, func() {
		runErr = run(runConfig{
			Input: input, OutputDir: outDir, Workers: 1, NoTUI: true,
			RunStamp: "20261122_fq7ctk", Badge: badgePath,
		})
	})
	if runErr != nil {
		t.Fatalf("run outcome changed: %v", runErr)
	}
	if !strings.Contains(stderr, "badge: ") {
		t.Fatalf("stderr missing badge warning:\n%s", stderr)
	}
}

// svgText strips tags so wording pins assert the RENDERED text, not the
// raw SVG source (tspan markup splits label/value runs).
func svgText(s string) string {
	return regexp.MustCompile(`</?[^>]+>`).ReplaceAllString(s, "")
}

// haveRasterizer skips PNG-round-trip tests when no rasterizer is on PATH
// (the SVG master stays testable everywhere; PNG needs rsvg-convert,
// magick or convert).
func haveRasterizer(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"rsvg-convert", "magick", "convert"} {
		if _, err := exec.LookPath(bin); err == nil {
			return
		}
	}
	t.Skip("no svg rasterizer on PATH (needs rsvg-convert, magick or convert)")
}

// A badge target overlapping the input is a usage error; the input survives.
func TestBadgeCollidesWithInputRefused(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.zip")
	if err := os.WriteFile(in, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := run(runConfig{Input: in, OutputDir: filepath.Join(dir, "out"),
		RunStamp: "20261122_fq7ctj", Badge: in})
	if err == nil {
		t.Fatal("badge collision with input must be refused")
	}
	var uerr *usageError
	if !errors.As(err, &uerr) {
		t.Fatalf("want usage error, got %v", err)
	}
	if !strings.Contains(err.Error(), "overlaps protected path") {
		t.Fatalf("expected new collision wording, got %v", err)
	}
	got, rerr := os.ReadFile(in)
	if rerr != nil || len(got) == 0 {
		t.Fatalf("input must survive untouched: %v", rerr)
	}
}

// Bare -badge (no value): the badge lands in the CWD as badge-sfl.png and
// the recap carries the badge output path as an output footer row.
func TestBadgeBareDefaultsToCWD(t *testing.T) {
	haveRasterizer(t)
	bin := filepath.Join(t.TempDir(), "sfl")
	if out, berr := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); berr != nil {
		t.Fatalf("build sfl: %v: %s", berr, out)
	}
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "logs.zip")
	writeEncryptedRunZip(t, archivePath, "ice", "victim/Passwords.txt",
		"URL: https://zip.example.com\nUSER: u\nPASS: p\n")
	pwPath := filepath.Join(dir, "passwords.txt")
	if err := os.WriteFile(pwPath, []byte("ice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The bare form needs no value token: the input goes FIRST, -badge last
	// (a non-flag token after -badge would be its space-form value).
	cmd := exec.Command(bin, "-config", filepath.Join(dir, "empty.toml"),
		"-no-tui", "-no-update-check", "-p", pwPath,
		archivePath, "-o", filepath.Join(dir, "out")+string(os.PathSeparator), "-badge")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"HOME="+filepath.Join(dir, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_CACHE_HOME="+filepath.Join(dir, "cache"),
		"TMPDIR="+filepath.Join(dir, "tmp"),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sfl failed: %v\n%s", err, out)
	}
	if _, serr := os.Stat(filepath.Join(dir, "badge-sfl.png")); serr == nil {
		t.Fatal("badge-sfl.png is the legacy name; the bare badge must be stamped")
	}
	bareMatches, gerr := filepath.Glob(filepath.Join(dir, "badge-sfl-*.png"))
	if gerr != nil || len(bareMatches) != 1 {
		t.Fatalf("bare -badge must write badge-sfl-<stamp>.png in the CWD: glob=%v err=%v", bareMatches, gerr)
	}
	bareName := filepath.Base(bareMatches[0])
	if !filepathStampRe.MatchString(bareName) {
		t.Errorf("bare -badge filename must carry the stamp, got %q", bareName)
	}
	if !strings.Contains(string(out), bareName) {
		t.Errorf("summary must carry the badge output path %q:\n%s", bareName, out)
	}
	// The Badge row must show the badge's FULL path (owner ask, 2026-12-02):
	// the bare target resolves under the CWD, where the old CWD-relative
	// display collapsed the row to the bare file name. A long temp CWD can
	// wrap the row on '/', so fall back to the newline-flattened output —
	// pathdisp.WrapSlash's line join reproduces the path exactly, and the
	// row's 4-space inset is what a wrap breaks the match on.
	if !strings.Contains(string(out), bareMatches[0]) &&
		!strings.Contains(newlinePadRe.ReplaceAllString(string(out), ""), bareMatches[0]) {
		t.Errorf("summary must show the badge's full path %q:\n%s", bareMatches[0], out)
	}
}

// newlinePadRe flattens wrapped footer rows: a newline plus the row's
// leading inset (both cmds pad path rows with 4 spaces).
var newlinePadRe = regexp.MustCompile(`\n +`)

// TestBadgeSflDegenerateSharesAlwaysShow pins the 2026-11-28 always-show
// decision on the sfl badge (writeBadge's helpers use tuistat.ShareApprox):
// the exact wall displays plainly and the near-walls carry "~" where
// ShareParen — and the recap — suppress.
func TestBadgeSflDegenerateSharesAlwaysShow(t *testing.T) {
	// Exact wall: dup == cred → "(100.0%)" (was suppressed before).
	stats := sflog.ExtractStats{Credentials: 9, Duplicates: 9}
	target := filepath.Join(t.TempDir(), "badge-sfl.svg")
	if got := writeBadge(target, "20261128_wall", 0, true, stats, nil, nil,
		[]sflog.SourceResult{{Path: "/tmp/in/a.zip"}}); got != target {
		t.Fatalf("badge target = %q, want %q", got, target)
	}
	svg, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if b := svgText(string(svg)); !strings.Contains(b, "9 (100.0%) run dupes") {
		t.Errorf("exact-wall dup share must display plainly:\n%s", b)
	}

	// Near-wall: 1 dup in a million-credential run → "(~0%)".
	stats2 := sflog.ExtractStats{Credentials: 1_000_000, Duplicates: 1}
	target2 := filepath.Join(t.TempDir(), "badge-sfl2.svg")
	if got := writeBadge(target2, "20261128_near", 1, true, stats2, nil, nil,
		[]sflog.SourceResult{{Path: "/tmp/in/a.zip"}}); got != target2 {
		t.Fatalf("badge target = %q, want %q", got, target2)
	}
	svg2, err := os.ReadFile(target2)
	if err != nil {
		t.Fatal(err)
	}
	if b := svgText(string(svg2)); !strings.Contains(b, "1 (~0%) run dupes") {
		t.Errorf("near-zero dup share must carry the ~ marker:\n%s", b)
	}
}

// badge-sfl-<YYYYMMDD>_<6 id>.png — the stamped dir-hint filename.
var filepathStampRe = regexp.MustCompile(`^badge-sfl-\d{8}_[a-z0-9]{6}\.png$`)

// Dir-hint target with injected RunStamps: the write lands as
// <dir>/badge-sfl-<RunStamp>.png, and a second run with a different stamp
// adds a file instead of overwriting (THE badge-stamp fix; the stamp here is
// the same one ensureRunStamp mints for a real run).
func TestRunBadgeDirHintStampedNoClobber(t *testing.T) {
	haveRasterizer(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "logs.zip")
	writeEncryptedRunZip(t, archivePath, "ice", "victim/Passwords.txt",
		"URL: https://zip.example.com\nUSER: u\nPASS: p\n")
	pwPath := filepath.Join(dir, "passwords.txt")
	if err := os.WriteFile(pwPath, []byte("ice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	badgeDir := filepath.Join(dir, "badges") + "/"
	for _, stamp := range []string{"20261122_fq7ctj", "20261123_vd9w2h"} {
		if err := run(runConfig{
			Input: archivePath, OutputDir: outDir, Password: pwPath, Workers: 1, NoTUI: true,
			RunStamp: stamp, Badge: badgeDir,
		}); err != nil {
			t.Fatal(err)
		}
	}
	matches, gerr := filepath.Glob(filepath.Join(badgeDir, "badge-sfl-*.png"))
	if gerr != nil || len(matches) != 2 {
		t.Fatalf("two runs must write two stamped badges: glob=%v err=%v", matches, gerr)
	}
	for _, want := range []string{"badge-sfl-20261122_fq7ctj.png", "badge-sfl-20261123_vd9w2h.png"} {
		if _, err := os.Stat(filepath.Join(badgeDir, want)); err != nil {
			t.Errorf("expected %s: %v", want, err)
		}
	}
}

// TestBadgeRemovedRowNoMinus pins the round-5 wording on the rendered badge:
// the Removed row's counts carry NO minus sign (U+2212 or ASCII) — the
// Removed label + the "run dupes"/"in library" unit text already say it's a
// removal.
func TestBadgeRemovedRowNoMinus(t *testing.T) {
	stats := sflog.ExtractStats{Credentials: 9, Duplicates: 3, EnvCopied: 1}
	target := filepath.Join(t.TempDir(), "badge-sfl.svg")
	if got := writeBadge(target, "20261125_test", 2, true, stats, nil, nil,
		[]sflog.SourceResult{{Path: "/tmp/in/a.zip"}}); got != target {
		t.Fatalf("badge target = %q, want %q", got, target)
	}
	out, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	svg := string(out)
	if !strings.Contains(svg, ">Removed<") || !strings.Contains(svg, "run dupes") {
		t.Fatalf("Removed row missing:\n%s", svg)
	}
	if !strings.Contains(svg, ">3<") {
		t.Errorf("run-dupes count 3 missing from the rendered badge")
	}
	if strings.Contains(svg, "−") || strings.Contains(svg, ">-3<") {
		t.Errorf("Removed count must not carry a minus sign")
	}
}
