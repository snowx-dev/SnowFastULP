package main

// Badge review-fix pins (2026-11-22 round): the -badge collision guard
// protects EVERY durable artifact of the run (not just the input), and the
// Secrets row maps the counters per their sflog semantics (EnvCopied = flat
// env/key FILES, EnvDirsCopied = tdata/env DIRECTORIES) with honest units.

import (
	"archive/zip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// TestBadgeCollidesWithDurableArtifactsRefused: a -badge target on (or
// inside) the classic output, the -env secrets dir, the -json file target,
// the history database (+ sidecars), or the -od library is a usage error
// with the pinned wording — the badge write truncates its target at end of
// run, so any of these clobbers a durable artifact.
func TestBadgeCollidesWithDurableArtifactsRefused(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "logs", "victim")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "Passwords.txt"),
		[]byte("URL: https://a.example\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	jsonTarget := filepath.Join(dir, "run.ndjson")
	histPath := filepath.Join(dir, "hist", "history.sqlite3")
	libDir := filepath.Join(dir, "lib")
	// The library's dir-branch check needs the directory to exist (the
	// run would create it; the guard stats what is there).
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := runConfig{
		Input:       input,
		OutputDir:   outDir,
		RunStamp:    "20261122_fq7ctj",
		Env:         true,
		JSONOut:     jsonTarget,
		HistoryPath: histPath,
		LibraryDir:  libDir,
	}
	for name, badgePath := range map[string]string{
		"classic output":   classicOutputPath(base),
		"env secrets dir":  filepath.Join(resolveEnvDir(base), "stolen.pem"),
		"env dir itself":   resolveEnvDir(base),
		"-json target":     jsonTarget,
		"history db":       histPath,
		"history sidecar":  histPath + "-wal",
		"-od library":      libDir,
		"inside -od lib":   filepath.Join(libDir, "x.svg"),
		"inside input dir": filepath.Join(input, "b.svg"),
	} {
		cfg := base
		cfg.Badge = badgePath
		err := validateBadgeTarget(cfg, cfg.RunStamp)
		if err == nil {
			t.Errorf("%s: badge target %q must be refused", name, badgePath)
			continue
		}
		var uerr *usageError
		if !errors.As(err, &uerr) {
			t.Errorf("%s: want usage error, got %v", name, err)
			continue
		}
		if !strings.Contains(err.Error(), "invalid -badge target") ||
			!(strings.Contains(err.Error(), "overlaps protected path") ||
				strings.Contains(err.Error(), "overlaps protected directory")) {
			t.Errorf("%s: wrong wording: %v", name, err)
		}
	}
	// No badge: pass.
	if err := validateBadgeTarget(base, base.RunStamp); err != nil {
		t.Errorf("badge-free config must pass: %v", err)
	}
	// A badge unrelated to every artifact passes.
	cfg := base
	cfg.Badge = filepath.Join(dir, "badges", "b.svg")
	if err := validateBadgeTarget(cfg, cfg.RunStamp); err != nil {
		t.Errorf("unrelated badge target must pass: %v", err)
	}
	// The compressed classic output joins when -zstd is on.
	comp := base
	comp.Compress = true
	comp.Badge = classicOutputPath(comp) // the .zst spelling
	if err := validateBadgeTarget(comp, comp.RunStamp); err == nil {
		t.Error("compressed classic output must be refused")
	}
}

// TestBadgeCollidesWithInputWording pins the new guard wording at the input
// itself (the guard's oldest protected artifact).
func TestBadgeCollidesWithInputWording(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.zip")
	if err := os.WriteFile(in, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := validateBadgeTarget(runConfig{Input: in, RunStamp: "20261122_fq7ctj", Badge: in}, "20261122_fq7ctj")
	if err == nil {
		t.Fatal("badge on the input must be refused")
	}
	if !strings.Contains(err.Error(), `overlaps protected path`) {
		t.Fatalf("expected pinned wording, got %v", err)
	}
}

// TestBadgeSecretsMappingUnits: the Secrets row renders files from EnvCopied
// and tdata dirs from EnvDirsCopied — "tdata" is a proper noun (the Telegram
// folder) and is never pluralized (2026-11-24 round 3).
func TestBadgeSecretsMappingUnits(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "badge.svg")
	captureRunStderr(t, func() {
		writeBadge(target, "20261122_fq7ctj", 3, true, sflog.ExtractStats{
			EnvCopied: 2, EnvDirsCopied: 1,
		}, nil, nil, nil)
	})
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	b := svgText(string(got))
	for _, want := range []string{"Secrets", "2 files", "1 tdata"} {
		if !strings.Contains(b, want) {
			t.Fatalf("badge missing %q:\n%s", want, b)
		}
	}
	for _, bad := range []string{"(s)", "1 files", "0 files · 0 dirs", "1 tdatas"} {
		if strings.Contains(b, bad) {
			t.Fatalf("badge must not contain %q:\n%s", bad, b)
		}
	}
}

// TestRunBadgeSecretsFromEnvCapture: an end-to-end -env fixture — 2 flat env
// files + 1 tdata dir captured — renders Secrets with files=2 dirs=1 (the
// old code rendered files=1 dirs=0).
func TestRunBadgeSecretsFromEnvCapture(t *testing.T) {
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "logs.zip")
	if err := writeEnvFixtureZip(archivePath); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	badgePath := filepath.Join(dir, "badge.svg")
	if err := run(runConfig{
		Input: archivePath, OutputDir: outDir, Env: true, Workers: 1, NoTUI: true,
		RunStamp: "20261122_fq7ctm", Badge: badgePath,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(badgePath)
	if err != nil {
		t.Fatal(err)
	}
	b := svgText(string(got))
	if !strings.Contains(b, "2 files") || !strings.Contains(b, "1 tdata") {
		t.Fatalf("Secrets row must render files=2 tdata=1:\n%s", b)
	}
}

// writeEnvFixtureZip writes an unencrypted zip carrying two flat env/key
// files (basename allowlist) and a tdata directory (staged + promoted whole).
func writeEnvFixtureZip(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := zip.NewWriter(f)
	members := map[string]string{
		// A credential-named member: without one the discovery filters
		// reject the whole archive as a source (no ULP detected).
		"Passwords.txt":   "URL: https://env.example\nUSER: u\nPASS: p\n",
		"id_rsa":          "-----BEGIN OPENSSH PRIVATE KEY-----\n",
		".env":            "API_KEY=abc123\n",
		"tdata/key_datas": "tdata-bytes\n",
	}
	for name, body := range members {
		entry, err := w.Create(name)
		if err != nil {
			return err
		}
		if _, err := entry.Write([]byte(body)); err != nil {
			return err
		}
	}
	return w.Close()
}
