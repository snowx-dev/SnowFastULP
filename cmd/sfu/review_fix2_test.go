package main

// 2026-11-22 sfu review-fix round 2 pins: config-driven -monitor (#1),
// badge collision hardening — monitor start validates ALWAYS (#2), and every
// check covers the full durable-artifact set (#4) — and the -silent help
// contract (the bell survives -silent, #5). Fixtures follow the repo
// grammar: dotted alphanumeric hosts, exactly ONE -config per direct exec,
// every write target under t.TempDir().

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
)

// startSFUConfig starts the binary with EXACTLY ONE -config (the loader
// resolves the first), env isolation, cwd dir — the TestBadgeFromConfig
// shape, as a monitorProc for polling and interruption.
func startSFUConfig(t *testing.T, dir, configText string, argv ...string) *monitorProc {
	t.Helper()
	bin := buildSFUE2E(t)
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(configText), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, append([]string{"-config", cfgPath, "-no-tui", "-no-update-check"}, argv...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(dir, "data-home"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config-home"))
	p := &monitorProc{cmd: cmd, stdout: &syncBuf{}, stderr: &syncBuf{}}
	cmd.Stdout, cmd.Stderr = p.stdout, p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	waited := false
	p.waited = &waited
	t.Cleanup(func() {
		if !waited {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	return p
}

// #1: [sfu] monitor = "1s" starts monitor mode WITHOUT the CLI flag. A poll
// must ingest the fixture (output artifact under out/) — the same poll-and-
// batch the -monitor flag drives — and SIGINT exits 130 like the flag path.
// Pre-fix the key was never applied: the process ran one-shot and exited on
// its own instead of staying alive.
func TestSFUConfigMonitorStartsWithoutFlag(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "Passwords.txt")
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := startSFUConfig(t, dir, "[sfu]\nmonitor = \"1s\"\n",
		"-history-path", filepath.Join(dir, "hist.db"),
		"-o", outDir+"/",
		watch)
	// The stability gate holds ~3s from first observation, so the first
	// batch lands a few 1s polls in.
	waitOutputs(t, filepath.Join(dir, "out"), 1, 30*time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
}

// #1 (coexistence): an explicit CLI -monitor keeps working when the config
// also sets a monitor value — the flag path wins and the session still
// starts, ingests, and exits 130.
func TestSFUConfigMonitorCLIFlagWins(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "Passwords.txt")
	p := startSFUConfig(t, dir, "[sfu]\ninput = \"./watch\"\nmonitor = \"1s\"\n",
		"-monitor", "2", "-debug", "-history-path", filepath.Join(dir, "hist.db"))
	waitOutputs(t, dir, 1, 30*time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	log, err := os.ReadFile(findSessionDebugLog(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "monitor: session start input="+watch+" interval=2s ") {
		t.Fatalf("CLI interval must override config while using the configured input:\n%s", log)
	}
}

// #2: plain `-monitor -badge <watched>/b.svg` (no -json) is a usage error —
// the badge write would land inside the watched tree and clobber pending
// input files. Pre-fix the session started and looped forever.
func TestMonitorBadgeInWatchedTreeRefused(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runMonitorOnce(t, dir,
		"-monitor", "-no-tui",
		"-badge", filepath.Join(watch, "b.svg"),
		watch)
	if code != exitcode.Usage {
		t.Fatalf("exit = %d, want usage 2\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "invalid -badge target") {
		t.Fatalf("expected badge collision wording:\n%s", stderr)
	}
}

// #2/#4: the monitor's badge check covers the session's other durable
// artifacts — the -json session FILE and the history database.
func TestMonitorBadgeCollidesWithSessionArtifactsRefused(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	jf := filepath.Join(dir, "session.json")
	_, stderr, code := runMonitorOnce(t, dir,
		"-monitor", "-no-tui", "-json", jf, "-badge", jf, watch)
	if code != exitcode.Usage {
		t.Fatalf("json target: exit = %d, want usage 2\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "overlaps protected path") {
		t.Fatalf("expected protected-path wording:\n%s", stderr)
	}
	hp := filepath.Join(dir, "hist.db")
	_, stderr, code = runMonitorOnce(t, dir,
		"-monitor", "-no-tui", "-history-path", hp, "-badge", hp, watch)
	if code != exitcode.Usage {
		t.Fatalf("history target: exit = %d, want usage 2\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "overlaps protected path") {
		t.Fatalf("expected protected-path wording:\n%s", stderr)
	}
}

// #4: one-shot -badge must refuse the -o output target, the -json target,
// and the history database path — not just the inputs.
func TestBadgeCollidesWithDurableArtifactsRefused(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := writeHistoryInput(t, dir, "Passwords.txt", "https://a.example.com:alice:pw1\n")

	// The -o directory target.
	outDir := filepath.Join(dir, "out") + "/"
	out, err := runSFUE2EResult(t, bin, dir, input, "-o", outDir, "-badge", outDir)
	if err == nil {
		t.Fatalf("badge inside -o must be refused:\n%s", out)
	}
	if !strings.Contains(out, "overlaps protected directory") {
		t.Fatalf("expected protected-directory wording:\n%s", out)
	}

	// The -json FILE target (exact overlap → path wording).
	jf := filepath.Join(dir, "out.ndjson")
	out, err = runSFUE2EResult(t, bin, dir, input, "-json", jf, "-badge", jf)
	if err == nil {
		t.Fatalf("badge on -json target must be refused:\n%s", out)
	}
	if !strings.Contains(out, "overlaps protected path") {
		t.Fatalf("expected protected-path wording:\n%s", out)
	}

	// The history database path.
	hp := filepath.Join(dir, "hist.db")
	out, err = runSFUE2EResult(t, bin, dir, input, "-history-path", hp, "-badge", hp)
	if err == nil {
		t.Fatalf("badge on the history database must be refused:\n%s", out)
	}
	if !strings.Contains(out, "overlaps protected path") {
		t.Fatalf("expected protected-path wording:\n%s", out)
	}

	// The run itself stays refused for a plain input overlap (unchanged
	// class), and a clean non-colliding -badge still writes.
	out, err = runSFUE2EResult(t, bin, dir, input, "-badge", filepath.Join(dir, "b.svg"))
	if err != nil {
		t.Fatalf("clean badge run must succeed:\n%s", out)
	}
	if _, serr := os.Stat(filepath.Join(dir, "b.svg")); serr != nil {
		t.Fatalf("badge missing after clean run: %v", serr)
	}
}

// #5: the -silent contract is stdout-quiet only — the bell still rings — so
// the help text must not claim bell suppression. Pre-fix the description
// read "...interrupt prose, and the bell; usage errors and -json survive."
func TestSilentHelpDoesNotClaimBellSuppression(t *testing.T) {
	h := renderHelp("sfu")
	for _, line := range strings.Split(h, "\n") {
		if !strings.Contains(line, "-silent") {
			continue
		}
		if strings.Contains(line, "bell") {
			t.Fatalf("-silent help must not mention the bell:\n%s", line)
		}
		if !strings.Contains(line, "interrupt prose") {
			t.Fatalf("-silent help lost the quiet list:\n%s", line)
		}
	}
}
