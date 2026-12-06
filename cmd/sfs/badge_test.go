package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/index"
	"github.com/snowx-dev/SnowFastULP/internal/search"
)

// badge-sfs-<YYYYMMDD>_<6 id>.png — the stamped dir-hint filename.
var filepathStampRe = regexp.MustCompile(`^badge-sfs-\d{8}_[a-z0-9]{6}\.png$`)

// -badge: a stream-mode run writes the badge (PNG by default; .svg
// targets keep the SVG master) from the run metrics (Pattern, Hits, Scanned
// total LINES); the INCOMPLETE site renders OK=false; a bad target prints
// one stderr warning and leaves the exit code unchanged.
func TestBadgeE2E(t *testing.T) {
	haveRasterizer(t)
	dir := t.TempDir()
	scan := filepath.Join(dir, "scan")
	if err := os.MkdirAll(scan, 0o755); err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(scan, "sample.zst")
	writeZST(t, arch, []byte("example.com:needle\nexample.com:needle\n"))
	if _, err := index.Build(context.Background(), arch, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// File path target: stream-mode run (no -stats) writes the badge.
	p := filepath.Join(dir, "b.svg")
	_, stderr, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", p, scan, "needle")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	svg := badgeSVGText(mustReadSFS(t, p))
	for _, want := range []string{
		"SnowFastULP", "sfs", "Search", "needle",
		"Hits", "2", "Scanned", "2 lines", "COMPLETE",
	} {
		if !strings.Contains(svg, want) {
			t.Errorf("badge missing %q:\n%s", want, svg)
		}
	}
	if !regexp.MustCompile(`20[0-9]{6}_[a-z0-9]{6}`).MatchString(svg) {
		t.Errorf("badge missing slug (YYYYMMDD_6 random):\n%s", svg)
	}

	// Trailing-/ dir target resolves to <dir>/badge-sfs-<stamp>.png: the
	// written file carries the run's stamp, and the summary names it (the
	// guard-validated path and the written file are the same file).
	bd := filepath.Join(dir, "sub") + "/"
	_, stderr, code = runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", bd, scan, "needle")
	if code != 0 {
		t.Fatalf("dir-hint run exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	matches, gerr := filepath.Glob(filepath.Join(dir, "sub", "badge-sfs-*.png"))
	if gerr != nil || len(matches) != 1 {
		t.Fatalf("dir-hint target: glob=%v err=%v", matches, gerr)
	}
	// Stream-mode summaries (no -stats) don't carry the badge row; the
	// recap-name parity pin lives in the -stats arms (TestBadgeBareDefaultsToCWD,
	// TestBadgeDirHintTwoRunsNoClobber).
	if name := filepath.Base(matches[0]); !filepathStampRe.MatchString(name) {
		t.Errorf("dir-hint badge filename must carry the stamp, got %q", name)
	}

	// Parent is a file: refused at usage time (exit 2), nothing scanned.
	if err := os.WriteFile(filepath.Join(dir, "notadir"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(dir, "notadir", "x.svg")
	_, stderr, code = runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", blocked, scan, "needle")
	if code == 0 || !strings.Contains(stderr, "not a directory") {
		t.Fatalf("bad badge parent must be refused at usage: exit %d\nstderr:\n%s", code, stderr)
	}
	if _, err := os.Stat(blocked); err == nil {
		t.Errorf("bad target wrote a badge: %s", blocked)
	}

	// A runtime-only write failure (parent read-only) stays non-fatal.
	ro := filepath.Join(dir, "ro", "badge.svg")
	if err := os.MkdirAll(filepath.Dir(ro), 0o500); err != nil {
		t.Fatal(err)
	}
	_, stderr, code = runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", ro, scan, "needle")
	if code != 0 {
		t.Fatalf("runtime badge failure must not change the exit code: %d\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "badge: ") {
		t.Errorf("missing stderr warning 'badge: ':\n%s", stderr)
	}
}

// The badge always renders ✓ COMPLETE — sfs has no partial badge state
// (2026-11-23 user decision): the partial exit code lives in the terminal
// line and json stream, never the badge.
func TestBadgeAlwaysComplete(t *testing.T) {
	m := &search.Metrics{}
	m.Hits.Store(2)
	m.LinesScanned.Store(2)
	p := filepath.Join(t.TempDir(), "p.svg")
	writeRunBadge("20261122_fs7hm2", "needle", m, p, &resultRing{})
	svg := string(mustReadSFS(t, p))
	if strings.Contains(svg, "PARTIAL") {
		t.Errorf("sfs badge must never render PARTIAL:\n%s", svg)
	}
	if !strings.Contains(svg, ">COMPLETE<") {
		t.Errorf("sfs badge must render COMPLETE:\n%s", svg)
	}
	// Complete-state visuals pinned: green frame, never the amber warnGrad.
	if !strings.Contains(svg, `stroke="url(#okGrad)"`) {
		t.Errorf("COMPLETE badge must carry the green frame:\n%s", svg)
	}
	if strings.Contains(svg, `url(#warnGrad)`) {
		t.Errorf("COMPLETE badge must not carry the amber frame:\n%s", svg)
	}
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

// badgeSVGText strips tags so wording pins assert the RENDERED text, not the
// raw SVG source (tspan markup splits label/value runs).
func badgeSVGText(s string) string {
	return regexp.MustCompile(`</?[^>]+>`).ReplaceAllString(s, "")
}

// A badge target inside the search root is refused: the write would land
// inside the scanned tree (same rule -json applies).
func TestBadgeInRootRefused(t *testing.T) {
	dir := t.TempDir()
	scan := filepath.Join(dir, "scan")
	if err := os.MkdirAll(scan, 0o755); err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(scan, "sample.zst")
	writeZST(t, arch, []byte("example.com:needle\n"))
	if _, err := index.Build(context.Background(), arch, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", filepath.Join(dir, "badge.svg"), dir, "needle")
	if code == 0 {
		t.Fatalf("badge inside search root must be refused\nstderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, "overlaps protected directory") {
		t.Fatalf("expected collision wording, got:\n%s", stderr)
	}
}

// A -badge target naming a durable output of the run — the -o file or the
// -json stream file — must be refused at usage time: the badge write would
// overwrite the artifact (same guard class as the search root).
func TestBadgeTargetOnOutputRefused(t *testing.T) {
	dir := t.TempDir()
	scan := filepath.Join(dir, "scan")
	if err := os.MkdirAll(scan, 0o755); err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(scan, "sample.zst")
	writeZST(t, arch, []byte("example.com:needle\n"))
	if _, err := index.Build(context.Background(), arch, nil, nil); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	base := []string{"-config", empty, "-no-update-check", scan, "needle"}

	// -badge at the -o path.
	out := filepath.Join(dir, "hits.txt")
	_, stderr, code := runSFSCapture(t, dir,
		append([]string{"-o", out, "-badge", out}, base...)...)
	if code == 0 {
		t.Fatalf("badge at the -o path must be refused\nstderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, "overlaps protected path") {
		t.Fatalf("expected 'overlaps protected path' wording, got:\n%s", stderr)
	}

	// -badge at the -json stream file.
	jstream := filepath.Join(dir, "stream.log")
	out2 := filepath.Join(dir, "hits2.txt")
	_, stderr, code = runSFSCapture(t, dir,
		append([]string{"-o", out2, "-json=" + jstream, "-badge", jstream}, base...)...)
	if code == 0 {
		t.Fatalf("badge at the -json stream file must be refused\nstderr:\n%s", stderr)
	}
	if !strings.Contains(stderr, "overlaps protected path") {
		t.Fatalf("expected 'overlaps protected path' wording, got:\n%s", stderr)
	}
}

// F1 pin: badge validation must precede per-pattern output allocation. An
// invalid badge target exits 2 WITHOUT leaving the -o dir or per-pattern
// files as empty debris on disk (a later run would collide with its own
// leftovers).
func TestBadgeInvalidTargetLeavesNoPerPatternFiles(t *testing.T) {
	dir := t.TempDir()
	scan := filepath.Join(dir, "scan")
	if err := os.MkdirAll(scan, 0o755); err != nil {
		t.Fatal(err)
	}
	writeZST(t, filepath.Join(scan, "sample.zst"), []byte("example.com:needle\n"))
	pfile := filepath.Join(dir, "terms.txt")
	if err := os.WriteFile(pfile, []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	_, stderr, code := runSFSCapture(t, dir,
		"-config", empty, "-no-update-check",
		"-f", pfile, "-o", out, "-badge", filepath.Join(scan, "b.svg"),
		scan)
	if code != 2 {
		t.Fatalf("invalid badge target must exit 2, got %d\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "overlaps protected directory") {
		t.Fatalf("expected collision wording, got:\n%s", stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("-o dir left behind despite badge rejection (debris)")
	}
}

// Bare -badge (no value): the badge lands in the CWD as
// badge-sfs-<stamp>.png and the -stats summary carries the badge output
// path as an output row.
func TestBadgeBareDefaultsToCWD(t *testing.T) {
	haveRasterizer(t)
	dir := t.TempDir()
	scan := filepath.Join(dir, "scan")
	if err := os.MkdirAll(scan, 0o755); err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(scan, "sample.zst")
	writeZST(t, arch, []byte("example.com:needle\n"))
	if _, err := index.Build(context.Background(), arch, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-stats", scan, "needle", "-badge")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	bareMatches, gerr := filepath.Glob(filepath.Join(dir, "badge-sfs-*.png"))
	if gerr != nil || len(bareMatches) != 1 {
		t.Fatalf("bare -badge must write badge-sfs-<stamp>.png in the CWD: glob=%v err=%v", bareMatches, gerr)
	}
	bareName := filepath.Base(bareMatches[0])
	if !filepathStampRe.MatchString(bareName) {
		t.Errorf("bare -badge filename must carry the stamp, got %q", bareName)
	}
	if !strings.Contains(stderr, bareName) {
		t.Errorf("summary must carry the badge output path %q:\n%s", bareName, stderr)
	}
}

// THE badge-stamp fix: two runs with the SAME dir-hint target write two
// distinct stamped files — a rerun never overwrites a previous run's badge.
func TestBadgeDirHintTwoRunsNoClobber(t *testing.T) {
	haveRasterizer(t)
	dir := t.TempDir()
	scan := filepath.Join(dir, "scan")
	if err := os.MkdirAll(scan, 0o755); err != nil {
		t.Fatal(err)
	}
	arch := filepath.Join(scan, "sample.zst")
	writeZST(t, arch, []byte("example.com:needle\n"))
	if _, err := index.Build(context.Background(), arch, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bd := filepath.Join(dir, "badges") + "/"
	_, _, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", bd, scan, "needle")
	if code != 0 {
		t.Fatalf("first run exit = %d, want 0", code)
	}
	first, gerr := filepath.Glob(filepath.Join(dir, "badges", "badge-sfs-*.png"))
	if gerr != nil || len(first) != 1 {
		t.Fatalf("first run: glob=%v err=%v", first, gerr)
	}
	_, _, code = runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", bd, scan, "needle")
	if code != 0 {
		t.Fatalf("second run exit = %d, want 0", code)
	}
	both, gerr := filepath.Glob(filepath.Join(dir, "badges", "badge-sfs-*.png"))
	if gerr != nil || len(both) != 2 {
		t.Fatalf("two runs must write two stamped files, got %v (err %v)", both, gerr)
	}
	for _, f := range both {
		if !filepathStampRe.MatchString(filepath.Base(f)) {
			t.Errorf("stamped filename expected, got %q", f)
		}
	}
	if _, err := os.Stat(first[0]); err != nil {
		t.Fatalf("rerun must not overwrite the previous run's badge: %v", err)
	}
}
