//go:build snowfast_bench

// Tagged-build tests for the benchfatal pair (item 119 row 8). Run with
// `go test -tags snowfast_bench ./cmd/sfl -run TestBenchFatal`.

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestBenchFatalUnknownPhasePanics: the enum cannot widen silently — an
// unknown phase argument panics in the tagged build.
func TestBenchFatalUnknownPhasePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("benchFatal(bogus): want a tagged-build panic")
		}
	}()
	benchFatal("bogus")
}

// TestBenchFatalValidPhaseInertWhenUnset: with the env unset (the test
// process never sets it), every valid enum phase is inert — no panic, no
// exit, and the unknown-phase panic guard above is the only widening trip.
func TestBenchFatalValidPhaseInertWhenUnset(t *testing.T) {
	if benchFatalPhase != "" {
		t.Fatalf("SNOWFAST_TEST_SFL_FATAL_PHASE unexpectedly set to %q in the test process", benchFatalPhase)
	}
	for _, phase := range []string{"prep", "ingest", "finalize", "recap"} {
		benchFatal(phase)
	}
}

// TestBenchFatalTaggedSmokeMidRunPrep builds the tagged binary, injects the
// prep phase, and asserts the fatal fires mid-run on a tiny synthetic
// fixture: exit code 1 with the injected reason on stderr.
func TestBenchFatalTaggedSmokeMidRunPrep(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "sfl-bench-tagged")
	build := exec.Command("go", "build", "-tags", "snowfast_bench", "-o", bin, ".")
	build.Dir = "."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build tagged sfl: %v: %s", err, output)
	}
	input := filepath.Join(dir, "in")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	// Tiny synthetic credential fixture (sandbox rules: scratch only).
	creds := "URL: https://smoke.example\nUSER: u\nPASS: fixture\n\n"
	if err := os.WriteFile(filepath.Join(input, "creds.txt"), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The redirected dirs must exist: the tool stats the temp dir up front.
	for _, sub := range []string{"tmp", "home", "config", "data", "cache"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := exec.Command(bin,
		"-config", filepath.Join(dir, "empty.toml"),
		"-no-update-check", "-no-tui",
		"-o", filepath.Join(dir, "out")+string(os.PathSeparator),
		"-history-path", filepath.Join(dir, "his.db"),
		input)
	run.Dir = dir
	run.Env = append(os.Environ(),
		"HOME="+filepath.Join(dir, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_CACHE_HOME="+filepath.Join(dir, "cache"),
		"TMPDIR="+filepath.Join(dir, "tmp"),
		"SNOWFAST_TEST_SFL_FATAL_PHASE=prep",
	)
	var stderr strings.Builder
	run.Stderr = &stderr
	err := run.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run tagged sfl: %v\nstderr:\n%s", err, stderr.String())
	}
	if code != 1 {
		t.Fatalf("injected prep fatal: exit code = %d, want 1\nstderr:\n%s", code, stderr.String())
	}
	if s := stderr.String(); !strings.Contains(s, "sfl: bench: injected fatal at phase prep") {
		t.Fatalf("injected prep fatal reason missing on stderr:\n%s", s)
	}
}
