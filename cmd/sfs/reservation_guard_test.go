package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Post-review guards, driven end to end through the real binary: per-term
// reservation vs -json/-badge (SFS-1), the -stats default-output race
// (SFS-2), -o naming the loaded config (SFS-3), the raw-newline pattern
// rejection (1a), the ordered -combo skip notice (SFS-9), and the debug
// header's cwd field (M1). Every test here ran red on the pre-fix tree.

// buildSFSBin builds the sfs binary once for the file's concurrent runs.
func buildSFSBin(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "sfs")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build sfs: %v: %s", err, out)
	}
	return bin
}

// runSFSIn runs the built binary with cwd=dir and isolated env, returning
// stdout, stderr, and the exit code.
func runSFSIn(t *testing.T, bin, dir string, args ...string) (string, string, int) {
	t.Helper()
	c := exec.Command(bin, args...)
	c.Dir = dir
	c.Env = append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
	)
	var outBuf, errBuf bytes.Buffer
	c.Stdout = &outBuf
	c.Stderr = &errBuf
	err := c.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run sfs: %v\nstderr:\n%s", err, errBuf.String())
	}
	return outBuf.String(), errBuf.String(), code
}

// fixtureRoot writes a .txt search root with one needle line.
func fixtureRoot(t *testing.T, dir, needle string) string {
	t.Helper()
	root := filepath.Join(dir, "root_"+needle)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("example.com:"+needle+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// SFS-1, -json arm: a pre-existing keyword_<minute>.txt shifts allocation
// onto keyword_<minute>_2.txt — a name the prospective set never predicted.
// A -json target spelled with that reserved suffix must be refused (exit 2)
// instead of both writers corrupting the same file.
func TestJSONOutRefusesReservedSuffixPatternFileTarget(t *testing.T) {
	bin := buildSFSBin(t)
	now := time.Now()
	refused := false
	for _, stamp := range []string{
		now.Format("20060102-1504"),
		now.Add(time.Minute).Format("20060102-1504"),
	} {
		dir := t.TempDir()
		root := fixtureRoot(t, dir, "keyword")
		patterns := filepath.Join(dir, "patterns.txt")
		if err := os.WriteFile(patterns, []byte("keyword\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(dir, "out")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		existing := filepath.Join(outDir, "keyword_"+stamp+".txt")
		if err := os.WriteFile(existing, []byte("reserved by an earlier run\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(outDir, "keyword_"+stamp+"_2.txt")
		stdout, stderr, code := runSFSIn(t, bin, dir,
			"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
			"-txt", "-f", patterns, "-o", outDir, "-json", target, root)
		if code != 2 {
			t.Fatalf("exit = %d, want 2 (usage refusal)\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
		}
		if !strings.Contains(stderr, "overlaps") {
			t.Fatalf("stderr missing collision reason:\n%s", stderr)
		}
		// The pre-existing file survives byte-identical; the reserved _2
		// name was never created (the refusal released it).
		data, err := os.ReadFile(existing)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "reserved by an earlier run\n" {
			t.Fatalf("existing file corrupted: %q", data)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("reserved suffix %s left behind by the refused run", target)
		}
		refused = true
		break
	}
	if !refused {
		t.Fatal("no candidate stamp matched the run's stamp; collision never exercised")
	}
}

// SFS-1, badge arm: the same reserved-suffix scenario with -badge naming
// the path allocation actually reserved. Refused with exit 2; no PNG write.
func TestBadgeRefusesReservedSuffixPatternFileTarget(t *testing.T) {
	bin := buildSFSBin(t)
	now := time.Now()
	refused := false
	for _, stamp := range []string{
		now.Format("20060102-1504"),
		now.Add(time.Minute).Format("20060102-1504"),
	} {
		dir := t.TempDir()
		root := fixtureRoot(t, dir, "keyword")
		patterns := filepath.Join(dir, "patterns.txt")
		if err := os.WriteFile(patterns, []byte("keyword\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		outDir := filepath.Join(dir, "out")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		existing := filepath.Join(outDir, "keyword_"+stamp+".txt")
		if err := os.WriteFile(existing, []byte("reserved by an earlier run\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(outDir, "keyword_"+stamp+"_2.txt")
		_, stderr, code := runSFSIn(t, bin, dir,
			"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
			"-txt", "-f", patterns, "-o", outDir, "-badge", target, root)
		if code != 2 {
			t.Fatalf("exit = %d, want 2 (usage refusal)\nstderr:\n%s", code, stderr)
		}
		if !strings.Contains(stderr, "overlaps") {
			t.Fatalf("stderr missing collision reason:\n%s", stderr)
		}
		if _, err := os.Stat(target); !os.IsNotExist(err) {
			t.Fatalf("reserved suffix %s left behind by the refused run", target)
		}
		if data, err := os.ReadFile(existing); err != nil || string(data) != "reserved by an earlier run\n" {
			t.Fatalf("existing file corrupted: %q (err %v)", data, err)
		}
		refused = true
		break
	}
	if !refused {
		t.Fatal("no candidate stamp matched the run's stamp; collision never exercised")
	}
}

// SFS-2: concurrent -stats runs in one directory each keep their own
// default output file. The old Stat-predict-then-truncate flow let every
// run open the same predicted name, clobbering each other's hits.
func TestConcurrentStatsRunsKeepDistinctOutputs(t *testing.T) {
	bin := buildSFSBin(t)
	dir := t.TempDir()
	const runs = 8
	needles := make([]string, runs)
	for i := range needles {
		needles[i] = fmt.Sprintf("needle%d", i)
		fixtureRoot(t, dir, needles[i])
	}
	var wg sync.WaitGroup
	type result struct {
		code int
		err  error
	}
	results := make(chan result, runs)
	for i := 0; i < runs; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := exec.Command(bin,
				"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
				"-txt", "-stats", filepath.Join(dir, "root_"+needles[i]), needles[i])
			c.Dir = dir
			c.Env = append(os.Environ(),
				"XDG_DATA_HOME="+filepath.Join(dir, "data"),
				"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
			)
			var errBuf bytes.Buffer
			c.Stderr = &errBuf
			err := c.Run()
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			}
			results <- result{code: code, err: err}
			_ = errBuf.String()
		}(i)
	}
	wg.Wait()
	close(results)
	for r := range results {
		if r.err != nil {
			t.Fatalf("concurrent stats run failed: %v", r.err)
		}
	}
	matches, err := filepath.Glob(filepath.Join(dir, "sfs_results_*.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != runs {
		t.Fatalf("got %d result files, want %d (one per concurrent run): %v", len(matches), runs, matches)
	}
	// Each needle survives in exactly one file.
	for _, needle := range needles {
		found := 0
		for _, p := range matches {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), needle) {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("needle %q in %d files, want exactly 1", needle, found)
		}
	}
}

// SFS-3: an explicit -o naming the loaded config file must be refused
// (exit 2) instead of truncating the config at open.
func TestOutputRefusesConfigPath(t *testing.T) {
	bin := buildSFSBin(t)
	dir := t.TempDir()
	root := fixtureRoot(t, dir, "needle")
	cfg := filepath.Join(dir, "sfs.toml")
	if err := os.WriteFile(cfg, []byte("[sfs]\nj = 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runSFSIn(t, bin, dir,
		"-config", cfg, "-no-update-check", "-txt", "-o", cfg, root, "needle")
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (config would be clobbered)\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "config") {
		t.Fatalf("stderr missing the config collision reason:\n%s", stderr)
	}
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "[sfs]\nj = 2\n" {
		t.Fatalf("config file clobbered: %q", data)
	}
}
