package main

// M01 middle path on the ONE-SHOT -del arm (frontier-five fix round,
// 2026-11-30): a mixed run's all-rejected source has no accepted output, so
// -del retains it — same retention rule as the monitor, on both the
// history-on (staged) and history-off (DeleteParsedInputs) branches.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
)

func TestMixedBatchOneShotDelRetainsRejectedSource(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"history-off", []string{"-del", "-o", out + string(os.PathSeparator)}},
		{"history-on", []string{"-del", "-o", out + string(os.PathSeparator), "-history", "-history-path", filepath.Join(dir, "hist")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Fresh fixtures per arm (the first arm deleted clean.txt).
			clean := writeMonitorFixture(t, watch, "a.txt")
			rej := writeHistoryInput(t, watch, "bad.txt", "invalid one\ninvalid two\n")
			output, err := runSFUE2EResult(t, bin, dir, watch, tc.args...)
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatalf("run sfu: %v\n%s", err, output)
			}
			if code != exitcode.Clean {
				t.Fatalf("mixed -del run exited %d, want clean:\n%s", code, output)
			}
			if _, serr := os.Stat(clean); !os.IsNotExist(serr) {
				t.Fatalf("the accepted member must be deleted: %v\n%s", serr, output)
			}
			if _, serr := os.Stat(rej); serr != nil {
				t.Fatalf("the all-reject member must be retained: %v\n%s", serr, output)
			}
		})
	}
}
