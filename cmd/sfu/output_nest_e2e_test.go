package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Row 2 e2e: -o (and -od) resolving into the input tree must refuse with a
// one-line usage error (exit 2) before anything is written — a run that
// writes its output into the scanned directory would rediscover its own
// output as a source on the next run. -odr is a dry run (nothing is
// written) and stays exempt.
func TestOutputNestInInputTreeRefusesE2E(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "logs")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	inFile := writeHistoryInput(t, input, "Passwords.txt", "https://example.com:user:pass\n")

	t.Run("-o refuses", func(t *testing.T) {
		output, err := runSFUE2EResult(t, bin, dir, input, "-o", input+string(os.PathSeparator))
		if err == nil {
			t.Fatalf("sfu -o into the input tree must refuse:\n%s", output)
		}
		code := exitCodeOf(err)
		if code != 2 {
			t.Fatalf("exit = %d, want usage 2\noutput:\n%s", code, output)
		}
		if !strings.Contains(output, "cannot nest the output directory inside the input tree") {
			t.Fatalf("missing nesting wording:\n%s", output)
		}
		if !strings.Contains(output, input) {
			t.Fatalf("refusal must name the output path:\n%s", output)
		}
		if outs := regularFiles(t, input); len(outs) != 1 || outs[0] != inFile {
			t.Fatalf("refused run polluted the input dir: %v", outs)
		}
	})
	t.Run("-od refuses", func(t *testing.T) {
		output, err := runSFUE2EResult(t, bin, dir, input, "-od", input+string(os.PathSeparator))
		if err == nil {
			t.Fatalf("sfu -od into the input tree must refuse:\n%s", output)
		}
		if exitCodeOf(err) != 2 {
			t.Fatalf("exit = %d, want usage 2\noutput:\n%s", exitCodeOf(err), output)
		}
		if !strings.Contains(output, "cannot nest the output directory inside the input tree") {
			t.Fatalf("missing nesting wording:\n%s", output)
		}
	})
	t.Run("-odr exempt", func(t *testing.T) {
		output, err := runSFUE2EResult(t, bin, dir, input, "-odr", input+string(os.PathSeparator))
		if err != nil {
			t.Fatalf("dry run must stay exempt from the nesting guard: %v\n%s", err, output)
		}
		if strings.Contains(output, "cannot nest the output directory inside the input tree") {
			t.Fatalf("dry run must not carry the nesting refusal:\n%s", output)
		}
	})
}

func exitCodeOf(err error) int {
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return -1
}
