package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/badge"
	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
)

const guardRulesBody = "^(?P<url>[^ ]+) (?P<login>[^ ]+) (?P<password>[^ ]+)$\n"

func fileSum(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

// v0.4 review #1: -badge must refuse the -parse-rules file (the -json guard
// already does); pre-fix the end-of-run badge write replaced it with SVG.
func TestBadgeCollidesWithParseRulesRefused(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "input.txt", "https://a.example.com:alice:pw1\n")
	rules := writeHistoryInput(t, dir, "rules.txt", guardRulesBody)
	before := fileSum(t, rules)
	out, err := runSFUE2EResult(t, bin, dir, input,
		"-o", filepath.Join(dir, "out")+"/", "-parse-rules", rules, "-badge", rules,
		"-history-path", filepath.Join(dir, "hist")+"/")
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != exitcode.Usage {
		t.Fatalf("err = %v, want usage exit 2:\n%s", err, out)
	}
	if !strings.Contains(out, "overlaps protected path") {
		t.Fatalf("missing overlaps wording:\n%s", out)
	}
	if fileSum(t, rules) != before {
		t.Fatal("-parse-rules file was modified")
	}
}

// v0.4 review #1 (monitor arm): the session-start guard refuses the
// -parse-rules file before the first poll; pre-fix the first unit's badge
// write clobbered it.
func TestMonitorBadgeCollidesWithParseRulesRefused(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")
	rules := writeHistoryInput(t, dir, "rules.txt", guardRulesBody)
	before := fileSum(t, rules)
	_, stderr, code := runMonitorOnce(t, dir,
		"-monitor", "1s", "-no-tui", "-parse-rules", rules, "-badge", rules, watch)
	if code != exitcode.Usage {
		t.Fatalf("exit = %d, want usage 2\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "overlaps protected path") {
		t.Fatalf("missing overlaps wording:\n%s", stderr)
	}
	if fileSum(t, rules) != before {
		t.Fatal("-parse-rules file was modified")
	}
	if outs := sfuOutputs(t, watch); len(outs) != 0 {
		t.Fatalf("refused session must not run a unit; outputs: %v", outs)
	}
}

// v0.4 review #2: -monitor -del refuses uncompressed output inside the
// watched tree at session start (explicit -o and the CWD default) — per-unit
// runs see a FILE input, so the one-shot RR-6.6 guard never fired, and the
// next session ingested and deleted the previous session's sfu_*.txt.
// RED pre-fix: the session loops (the wait times out).
func TestMonitorDelRefusesOutputInWatchedTree(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	input := writeMonitorFixture(t, watch, "a.txt")
	for name, c := range map[string]struct {
		workdir string
		argv    []string
	}{
		"explicit -o": {dir, []string{"-monitor", "1s", "-no-tui", "-o", watch + "/", "-del", watch}},
		"cwd default": {watch, []string{"-monitor", "1s", "-no-tui", "-del", watch}},
	} {
		_, stderr, code := runMonitorOnce(t, c.workdir, c.argv...)
		if code != exitcode.Usage {
			t.Fatalf("%s: exit = %d, want usage 2\nstderr:\n%s", name, code, stderr)
		}
		if !strings.Contains(stderr, "cannot nest the output directory inside the input tree") {
			t.Fatalf("%s: missing nesting wording:\n%s", name, stderr)
		}
		if _, err := os.Stat(input); err != nil {
			t.Fatalf("%s: input must survive: %v", name, err)
		}
		if outs := sfuOutputs(t, watch); len(outs) != 0 {
			t.Fatalf("%s: refused session wrote outputs: %v", name, outs)
		}
	}
}

// Controls for the refusal above: the same in-tree -o without -del, and
// -del with -zst (compressed output is never a candidate), both start and
// ingest.
func TestMonitorInTreeOutputWithoutDelOrWithZstStarts(t *testing.T) {
	for name, extra := range map[string][]string{
		"no -del":   nil,
		"-del -zst": {"-del", "-zst"},
	} {
		dir := t.TempDir()
		watch := filepath.Join(dir, "watch")
		if err := os.MkdirAll(watch, 0o755); err != nil {
			t.Fatal(err)
		}
		writeMonitorFixture(t, watch, "a.txt")
		args := append([]string{"-monitor", "1s", "-no-tui", "-o", watch + "/"}, extra...)
		p := startMonitorSession(t, dir, watch, args...)
		waitOutputs(t, watch, 1, 30*time.Second)
		if code := p.interrupt(t); code != 130 {
			t.Fatalf("%s: exit = %d, want 130\nstderr:\n%s", name, code, p.stderr.String())
		}
	}
}

// Parity pin (v0.4 review #1): every path the -json guard refuses — the
// input dir, a file inside it, a collected input, the -parse-rules file —
// the badge guard refuses too. sfuBadgeProtected feeds both the one-shot and
// the -monitor session check, so this covers both arms.
func TestBadgeProtectedCoversJSONGuard(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	a := writeHistoryInput(t, in, "a.txt", "https://a.example.com:alice:pw1\n")
	rules := writeHistoryInput(t, dir, "rules.txt", guardRulesBody)
	cfg := runConfig{parseRules: rules}
	for _, target := range []string{in, a, filepath.Join(in, "new.svg"), rules} {
		if err := rejectJSONOutInputCollision(target, false, in, []string{a}, rules); err == nil {
			t.Fatalf("fixture: -json guard must refuse %q", target)
		}
		if err := badge.CheckNoCollision(target, sfuBadgeProtected(&cfg, in, a)); err == nil {
			t.Errorf("badge guard accepts %q, which the -json guard refuses", target)
		}
	}
}

// v0.4 review MINOR 2: under -monitor the low-disk preflight takes the
// non-tty policy (warn, continue, no prompt read) even on a tty — the
// session frame is live and would hide a blocking prompt.
func TestMonitorPreflightNonInteractive(t *testing.T) {
	if !preflightInteractive(false, true) {
		t.Fatal("one-shot on a tty must still prompt")
	}
	if preflightInteractive(false, false) {
		t.Fatal("no tty must never prompt")
	}
	var out bytes.Buffer
	ok, err := preflightCheck(context.Background(), bigOverflowResolved(),
		preflightInteractive(true, true), strings.NewReader("n\n"), &out)
	if err != nil || !ok {
		t.Fatalf("monitor preflight must continue: ok=%v err=%v\n%s", ok, err, out.String())
	}
	if !strings.Contains(out.String(), "warning:") {
		t.Fatalf("warning must still print:\n%s", out.String())
	}
	if strings.Contains(out.String(), "continue anyway?") {
		t.Fatalf("monitor preflight must not prompt:\n%s", out.String())
	}
}
