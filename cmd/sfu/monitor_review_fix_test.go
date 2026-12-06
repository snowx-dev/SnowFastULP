package main

// External-review correctness pins for cmd/sfu -monitor (2026-11-22 fix
// round): H3 reject-artifact recursion, H6 output exclusion on post-commit
// failures, M8 the -json display contract (no table; every enabled spelling
// routes through the session writer), M9 failure diagnostics under table
// and -silent modes. Fixtures follow the repo grammar: SNOWFAST config
// isolated to an empty -config file, every write target under t.TempDir(),
// per-run -history-path.

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/selfupdate"
	"github.com/snowx-dev/SnowFastULP/internal/version"
)

// rejectArtifacts lists the -debug-reject recorder files in dir.
func rejectArtifacts(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "sfu-rejected-") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// resContains reports whether paths holds want, compared through the
// monitor's canonical path key.
func resContains(paths []string, want string) bool {
	key := monitorPathKey(want)
	for _, p := range paths {
		if monitorPathKey(p) == key {
			return true
		}
	}
	return false
}

// H3: ONE malformed input under `-monitor -debug-reject` with CWD inside the
// watched tree mints exactly ONE reject file ever. The reject file is a .txt
// candidate for every later poll; the loop must exclude it (the run FAILED,
// so only the unconditional exclusion keeps it out) — pre-fix, each stable
// reject file was re-ingested and multiplied (13 files in 10s).
func TestMonitorDebugRejectNeverReingested(t *testing.T) {
	watch := t.TempDir() // workdir == watched dir: reject files land inside
	malformed := filepath.Join(watch, "a.txt")
	if err := os.WriteFile(malformed, []byte("not a credential line\nalso not one\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := startMonitorSession(t, watch, ".", "-monitor", "900ms", "-debug-reject")
	// The gate approves the malformed file a window in; the run fails
	// (exit 4: every read line was rejected) and mints ONE reject artifact.
	p.waitStderr(t, "FAILED", 15*time.Second)
	// Remove the broken source so the reject file is the ONLY .txt candidate
	// on every later poll: with the fix it is excluded forever; without it,
	// the loop ingests it once the gate clears it (~3s after its first
	// sighting) and mints a second reject file.
	if err := os.Remove(malformed); err != nil {
		t.Fatal(err)
	}
	time.Sleep(6 * time.Second)
	if got := rejectArtifacts(t, watch); len(got) != 1 {
		t.Fatalf("want exactly ONE reject file ever (never re-ingested), got %d: %v", len(got), got)
	}
	// The all-rejected run wrote no output archive.
	if got := sfuOutputs(t, watch); len(got) != 0 {
		t.Fatalf("all-rejected run left output artifacts: %v", got)
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
}

// M9: under -silent the FAILED run's reason still prints (diagnostics rule,
// §II.6) while success prose stays quiet. The all-rejected class is the one
// whose recap the table/silent modes suppress, so its one-line reason is the
// scriptable failure signal.
func TestMonitorSilentDebugRejectPrintsFailureReason(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(watch, "a.txt"), []byte("not a credential line\nalso not one\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := startMonitorSession(t, dir, watch, "-monitor", "900ms", "-silent", "-debug-reject")
	p.waitStderr(t, "no line parsed: every read line was rejected", 15*time.Second)
	time.Sleep(300 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstdout:\n%s\nstderr:\n%s", code, p.stdout.String(), p.stderr.String())
	}
	if strings.TrimSpace(p.stdout.String()) != "" {
		t.Fatalf("-silent wrote stdout:\n%s", p.stdout.String())
	}
	if got := rejectArtifacts(t, dir); len(got) != 1 {
		t.Fatalf("want exactly one reject file, got %d: %v", len(got), got)
	}
}

// M8b: the literal file:- escape names a FILE "-", not the stdout sentinel —
// under -monitor it must open the SESSION writer (truncate once per
// invocation, shared across per-file runs) instead of streaming to stdout.
// Pre-fix the monitor startup validation treated it as stdout, so the
// spelling bypassed the session file handling entirely.
func TestMonitorJSONLiteralFileDashRoutesSessionWriter(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")
	target := filepath.Join(dir, "-") // the literal file named "-"
	if err := os.WriteFile(target, []byte("PREVIOUS SESSION SENTINEL\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-json=file:-", "-debug")
	waitDebugLogs(t, dir, 1, 15*time.Second)
	// Second file → second per-run stream in the SAME session file.
	writeMonitorFixtureB(t, watch, "b.txt")
	waitDebugLogs(t, dir, 2, 20*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}

	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SENTINEL") {
		t.Fatalf("previous session content survived the invocation-start truncate:\n%s", raw)
	}
	starts, summaries := 0, 0
	for _, ln := range strings.Split(string(raw), "\n") {
		if ln == "" {
			continue
		}
		var snap struct {
			Event string `json:"event"`
		}
		if err := json.Unmarshal([]byte(ln), &snap); err != nil {
			t.Fatalf("non-JSON line in the file:- target: %q", ln)
		}
		switch snap.Event {
		case "start":
			starts++
		case "summary":
			summaries++
		}
	}
	if starts < 2 || summaries < 2 {
		t.Fatalf("want >=2 start and >=2 summary events across the two runs, got %d/%d:\n%s", starts, summaries, raw)
	}
	if strings.TrimSpace(p.stdout.String()) != "" {
		t.Fatalf("file:- must not stream to stdout:\n%s", p.stdout.String())
	}
}

// H6, re-aimed by the fail-open round (qa-bench item 119 row 1): a history
// database made unwritable (0444) now DISABLES history at open (the
// fail-open contract — the WritableProbe catches the unwritable file before
// any interaction), so the old "output committed, but history commit
// failed" message is gone. The invariants the pin guards survive: the run
// still commits its outputs inside the watched tree, the monitor keeps
// looping, and the outputs are never re-ingested as inputs (the dest-dedup
// / exclusion machinery does not depend on history recording).
func TestMonitorHistoryCommitFailureExcludesOutputs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file write permissions, so the database cannot be made unwritable")
	}
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	dbDir := filepath.Join(dir, "histd")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dbDir, "hist.db")
	// Seed the database (schema + sidecars) with a source OUTSIDE the
	// watched tree, then make the database FILE unwritable: the fail-open
	// contract disables history at open instead of failing the runs.
	seed := filepath.Join(dir, "seed.txt")
	if err := os.WriteFile(seed, []byte("https://site-s.example:gamma:secret-seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	seedCmd := exec.Command(buildSFUE2E(t), "-config", cfgPath, "-no-update-check",
		"-history", "-history-path", db, "-no-tui", seed)
	seedCmd.Dir = dir // default -o is CWD: keep the seed's output inside the lane
	if out, err := seedCmd.CombinedOutput(); err != nil {
		t.Fatalf("seed history database: %v\n%s", err, out)
	}
	writeMonitorFixtureB(t, watch, "broken.txt")
	if err := os.WriteFile(filepath.Join(watch, "a-rejected.txt"), []byte("not valid input\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(db, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(db, 0o644) }) // let TempDir clean up

	p := startMonitorSession(t, dir, watch, "-monitor", "900ms", "-debug", "-o",
		watch+string(os.PathSeparator))
	// The gate approves broken.txt a window in; its run commits an output
	// INSIDE the watched tree with history disabled (fail-open). The
	// diagnostics buffer flushes at teardown, so the marker is asserted
	// after the interrupt.
	// Give later polls enough time to re-approve the run's output had it
	// NOT been excluded (the gate clears it ~3s after its first sighting).
	time.Sleep(7 * time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130 (monitor keeps looping after the history disable)\nstderr:\n%s", code, p.stderr.String())
	}
	// The fail-open WARN SURFACE is not asserted here: under the harness's
	// pty the diagnostics ring only keeps the last lines and the session
	// issues tee lands in the CHILD's OS temp dir, so the one-liner is
	// pinned by the one-shot e2e walks (TestHistoryFailOpenE2E*) instead.
	// What THIS pin guards is the monitor surviving the disabled history:
	// outputs committed, never re-ingested, loop intact.
	// The runs really did commit outputs into the watched tree…
	if got := sfuOutputs(t, watch); len(got) == 0 {
		t.Fatalf("history-disabled runs left no output in the watched tree: %v", got)
	}
	// …and none was ever re-ingested: every run's debug log resolves exactly
	// one input — broken.txt. A re-ingested output would name an sfu_* path.
	logs, err := filepath.Glob(filepath.Join(dir, "sfu-debug-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) == 0 {
		t.Fatal("no debug logs: fixture did not run")
	}
	for _, log := range logs {
		raw, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		inInputs := false
		for _, ln := range strings.Split(string(raw), "\n") {
			switch {
			case strings.Contains(ln, "--- Resolved inputs ---"):
				inInputs = true
			case strings.HasPrefix(ln, "---") && strings.HasSuffix(ln, "---"):
				inInputs = false
			case inInputs && strings.Contains(ln, "sfu_"):
				t.Fatalf("run ingested its own output (%s): %q", log, ln)
			}
		}
	}
}

func TestMonitorFailureReasonVocabulary(t *testing.T) {
	for _, tc := range []struct {
		res  runResult
		want string
	}{
		{runResult{}, ""},
		{runResult{exit: exitcode.Error}, "run error"},
		{runResult{exit: exitcode.NothingUsable}, "no lines"},
		{runResult{exit: exitcode.Error, failure: monitorHistoryError}, "history error"},
		// Park class (2026-12-03): exit 4 with the parse evidence — read
		// lines, zero accepted — is the deterministic format rejection.
		{runResult{exit: exitcode.NothingUsable, linesRead: 3, linesAccepted: 0}, "not ULP format"},
		// Exit 4 with NO read lines keeps the legacy retry class.
		{runResult{exit: exitcode.NothingUsable, linesRead: 0, linesAccepted: 0}, "no lines"},
		// Exit 4 with accepted lines cannot exist through the real exit-4
		// producer (AllRejected guarantees accepted==0), but the predicate
		// must not classify it as park if a future producer ever does.
		{runResult{exit: exitcode.NothingUsable, linesRead: 5, linesAccepted: 2}, "no lines"},
	} {
		if got := tc.res.monitorReason().String(); got != tc.want {
			t.Errorf("failure reason = %q, want %q", got, tc.want)
		}
	}
}

// The loop filters ordinary history hits before runOnce. Retain the unit-seam
// pin: runOnce under -monitor still does not delete (loop owns -del).
func TestMonitorRunOnceHistoryHitKeepsInput(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	input := writeMonitorFixture(t, dir, "input.txt")
	cfg := runConfig{
		Input:         input,
		out:           dir + string(os.PathSeparator),
		historyOn:     true,
		historyPath:   filepath.Join(dir, "hist.db"),
		monitor:       true,
		quietRecap:    true,
		updateChecker: selfupdate.NewChecker(version.String, os.Args[0], true),
	}
	if got := runOnce(cfg); got.exit != 0 || got.skipped {
		t.Fatalf("seed outcome: exit=%d skipped=%t", got.exit, got.skipped)
	}
	cfg.delSrc = true
	if got := runOnce(cfg); got.exit != 0 || !got.skipped {
		t.Fatalf("per-unit history hit: exit=%d skipped=%t", got.exit, got.skipped)
	}
	if _, err := os.Stat(input); err != nil {
		t.Fatalf("per-unit history hit did not retain the input: %v", err)
	}
}

// H6 (unit seam): the same commit-failure class driven in-process through the
// syncHistoryOutputs seam, pinning that runOnce itself returns the outputs
// and reject artifact on the failed result — the data the loop excludes.
func TestRunOnceHistoryCommitFailureExcludesOutputs(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // -debug/-debug-reject artifacts land in CWD: keep them in the lane
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	input := writeMonitorFixture(t, watch, "a.txt")
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	orig := syncHistoryOutputs
	syncHistoryOutputs = func([]string) error { return errors.New("fixture: forced pre-commit sync failure") }
	t.Cleanup(func() { syncHistoryOutputs = orig })

	cfg := runConfig{
		Input:         input,
		out:           out + string(os.PathSeparator),
		historyOn:     true,
		historyPath:   filepath.Join(dir, "hist.db"),
		debugReject:   true,
		monitor:       true,
		quietRecap:    true, // -monitor table mode: recap surfaces suppressed
		updateChecker: selfupdate.NewChecker(version.String, os.Args[0], true),
	}
	var res runResult
	stderrText := captureStderr(t, func() { res = runOnce(cfg) })

	if res.exit != exitcode.Error {
		t.Fatalf("exit = %d, want %d (history commit failed)\nstderr:\n%s", res.exit, exitcode.Error, stderrText)
	}
	if got := res.monitorReason().String(); res.signaled || got != "history error" {
		t.Fatalf("forced commit failure misclassified: signaled=%t reason=%q", res.signaled, got)
	}
	// The committed output exists and must ride the result…
	outs := sfuOutputs(t, out)
	if len(outs) != 1 {
		t.Fatalf("want exactly one output archive in %s, got %v", out, outs)
	}
	if !resContains(res.outputs, filepath.Join(out, outs[0])) {
		t.Fatalf("runResult.outputs = %v, missing the run output %s", res.outputs, outs[0])
	}
	// …and so must the -debug-reject artifact minted before the run (H3).
	rej := rejectArtifacts(t, dir)
	if len(rej) != 1 {
		t.Fatalf("want exactly one reject artifact, got %v", rej)
	}
	if !resContains(res.outputs, rej[0]) {
		t.Fatalf("runResult.outputs = %v, missing the reject artifact %s", res.outputs, rej[0])
	}
	// M9: the FAILED run's reason still reaches stderr with the recaps
	// suppressed (diagnostics print under -silent too).
	if !strings.Contains(stderrText, "output committed, but history commit failed") {
		t.Fatalf("stderr missing the commit-failure reason:\n%s", stderrText)
	}
}
