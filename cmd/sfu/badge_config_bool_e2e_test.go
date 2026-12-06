package main

// e2e for the badge-config-bool round through the REAL binary: [sfu] badge
// is a bool and badge_dir names the directory the PNG auto-generates into.
// Each test runs the binary directly with exactly ONE -config (the loader
// resolves the first -config only, so the shared helper's implicit empty
// config cannot be used) and XDG-isolated config/data homes, like
// TestBadgeFromConfig. The old string-badge shape that lived in
// badge_e2e_test.go (item-23 territory) is superseded by these arms: retire
// TestBadgeFromConfig's `badge = "<path>"` config body at merge time — this
// file carries the config-badge coverage from here on.
//
// Sandbox: every fixture lives in t.TempDir(); the owner's real config and
// Library are never touched.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// badgeConfigBoolE2E runs one sfu invocation with a badge-bool config body
// and returns the combined output.
func badgeConfigBoolE2E(t *testing.T, bin, dir, input, cfgBody string) string {
	t.Helper()
	configPath := filepath.Join(dir, "badge-bool-config.toml")
	if err := os.WriteFile(configPath, []byte(cfgBody), 0o600); err != nil {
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
	return string(out)
}

// badgePNGs globs the auto-named badge PNGs (badge-sfu-<stamp>.png) in dir.
func badgePNGs(t *testing.T, dir string) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "badge-sfu-*.png"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

// requireRasterizer skips when no PNG rasterizer is on PATH (the badge
// writer renders SVG first); environment-unavailable, not a regression.
func requireRasterizer(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"rsvg-convert", "magick", "convert"} {
		if _, err := exec.LookPath(bin); err == nil {
			return
		}
	}
	t.Skip("no svg rasterizer on PATH (needs rsvg-convert, magick or convert)")
}

// badge = true with no badge_dir: auto-named PNG in the CWD (the CLI-run
// default, same as bare -badge).
func TestBadgeBoolConfigE2ECWDDefault(t *testing.T) {
	requireRasterizer(t)
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt",
		"https://a.example.com:alice:pw123\n")
	badgeConfigBoolE2E(t, bin, dir, input, "[sfu]\nbadge = true\n")

	matches := badgePNGs(t, dir)
	if len(matches) != 1 {
		t.Fatalf("badge = true must write exactly ONE auto-named PNG in the CWD, got %v", matches)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data[:min(8, len(data))]), "\x89PNG") {
		t.Errorf("badge %s is not a PNG", matches[0])
	}
}

// badge = true + badge_dir (existing dir): the PNG auto-generates inside
// badge_dir, not in the CWD.
func TestBadgeBoolConfigE2EDirHint(t *testing.T) {
	requireRasterizer(t)
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt",
		"https://a.example.com:alice:pw123\n")
	badges := filepath.Join(dir, "badges")
	if err := os.MkdirAll(badges, 0o755); err != nil {
		t.Fatal(err)
	}
	badgeConfigBoolE2E(t, bin, dir, input,
		"[sfu]\nbadge = true\nbadge_dir = \""+filepath.ToSlash(badges)+"/\"\n")

	if n := len(badgePNGs(t, dir)); n != 0 {
		t.Errorf("no badge PNG may land in the CWD when badge_dir is set, got %d", n)
	}
	matches := badgePNGs(t, badges)
	if len(matches) != 1 {
		t.Fatalf("badge_dir must hold exactly ONE auto-named PNG, got %v", matches)
	}
}

// badge_dir pointing at an existing FILE falls back to the CLI-run default:
// the auto-named PNG lands in the CWD, never at the file's path.
func TestBadgeBoolConfigE2EFileFallback(t *testing.T) {
	requireRasterizer(t)
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt",
		"https://a.example.com:alice:pw123\n")
	file := filepath.Join(dir, "not-a-dir.png")
	if err := os.WriteFile(file, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	badgeConfigBoolE2E(t, bin, dir, input,
		"[sfu]\nbadge = true\nbadge_dir = \""+filepath.ToSlash(file)+"\"\n")

	if data, err := os.ReadFile(file); err != nil || string(data) != "keep me" {
		t.Fatalf("badge_dir file must not be overwritten as a badge: %v %q", err, data)
	}
	matches := badgePNGs(t, dir)
	if len(matches) != 1 {
		t.Fatalf("file badge_dir must fall back to ONE auto-named PNG in the CWD, got %v", matches)
	}
}

// badge = false with badge_dir set writes nothing anywhere; badge_dir alone
// (badge absent) also stays off.
func TestBadgeBoolConfigE2EOffArms(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt",
		"https://a.example.com:alice:pw123\n")
	badges := filepath.Join(dir, "badges")
	if err := os.MkdirAll(badges, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		"[sfu]\nbadge = false\nbadge_dir = \"" + filepath.ToSlash(badges) + "/\"\n",
		"[sfu]\nbadge_dir = \"" + filepath.ToSlash(badges) + "/\"\n",
	} {
		badgeConfigBoolE2E(t, bin, dir, input, body)
	}
	if n := len(badgePNGs(t, dir)) + len(badgePNGs(t, badges)); n != 0 {
		t.Errorf("badge off must write nothing, got %d PNGs", n)
	}
}

// CLI precedence end-to-end: an explicit -badge wins over config
// badge/badge_dir entirely. Runs rasterizer-free via the SVG master path
// (.svg targets keep the SVG master; no PNG rasterizer needed).
func TestBadgeBoolConfigE2ECLIWins(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt",
		"https://a.example.com:alice:pw123\n")
	badges := filepath.Join(dir, "badges")
	if err := os.MkdirAll(badges, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "badge-bool-config.toml")
	cfg := "[sfu]\nbadge = true\nbadge_dir = \"" + filepath.ToSlash(badges) + "/\"\n"
	if err := os.WriteFile(configPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	cliBadge := filepath.Join(dir, "cli-badge.svg")
	cmd := exec.Command(bin, "-config", configPath, "-no-tui", "-no-update-check",
		"-badge", cliBadge, input)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(dir, "data-home"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config-home"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sfu failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(cliBadge); err != nil {
		t.Fatalf("explicit -badge target must win: %v", err)
	}
	if n := len(badgePNGs(t, badges)); n != 0 {
		t.Errorf("config badge_dir must be suppressed by -badge, got %d PNGs", n)
	}
}
