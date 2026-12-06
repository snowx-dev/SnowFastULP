package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/index"
)

// TestBinaryExitCodeOversizedLineIsPartial wires search.Metrics.LinesTruncated
// into the exit policy: a line force-truncated at the 4 MiB bound means the
// scan skipped bytes, so the run must exit 3 (partial) and carry the TRUNCATED
// title — never exit 0 as if nothing was missed (the SFS-5 silent-loss shape).
func TestBinaryExitCodeOversizedLineIsPartial(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sfs")
	if output, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build sfs: %v: %s", err, output)
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	// One oversized line (> 4 MiB) inside a zst archive: the needle sits in
	// the kept prefix, the line itself is force-truncated by the assembler.
	line := "needle:" + strings.Repeat("A", 4*1024*1024+64) + "\n"
	arch := filepath.Join(root, "sample.zst")
	writeZST(t, arch, []byte(line))
	if _, err := index.Build(context.Background(), arch, nil, nil); err != nil {
		t.Fatal(err)
	}

	runSFS := func() (string, int) {
		c := exec.Command(bin, "-config", filepath.Join(dir, "empty.toml"),
			"-no-update-check", "-stats", root, "needle")
		c.Dir = dir
		c.Env = append(c.Environ(),
			"HOME="+filepath.Join(dir, "home"),
			"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
			"XDG_DATA_HOME="+filepath.Join(dir, "data"),
			"XDG_CACHE_HOME="+filepath.Join(dir, "cache"),
			"TMPDIR="+filepath.Join(dir, "tmp"),
		)
		out, err := c.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("run sfs: %v\n%s", err, out)
		}
		return string(out), code
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := runSFS()
	if code != exitcode.Partial {
		t.Fatalf("oversized-line exit = %d, want %d\n%s", code, exitcode.Partial, out)
	}
	if !strings.Contains(out, "TRUNCATED") {
		t.Fatalf("oversized-line -stats summary missing TRUNCATED title:\n%s", out)
	}
}
