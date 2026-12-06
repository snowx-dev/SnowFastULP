package main

// -monitor / -silent e2e coverage per plan v6 §II.14: exact inputs, the
// stability seam, session-seen, FAILED retries, output self-exclusion, the
// Ctrl+C exit contract, -silent's both-stream quiet, the -json FILE
// truncate-once lifecycle, per-run stamp freshness (blocker 3), and the
// DONE-row ↔ one-shot parity gate. Fixtures follow the repo grammar: URL
// lines with dotted alphanumeric hosts, SNOWFAST config isolated to an empty
// -config file, every write target under t.TempDir().

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// lineStats: the §II.11 adapter — U unique, D within-run dupes plus library
// skips only while -od/-odr is active, R rejected.
func TestLineStatsAdapters(t *testing.T) {
	m := &ulpengine.Metrics{}
	m.LinesRead.Store(9)
	m.LinesAccepted.Store(8) // 2 unique + 1 within-run dupe + 5 library skips
	m.LinesRejected.Store(1)
	m.LinesUnique.Store(2)
	m.LinesSkippedByDest.Store(5)

	u, d, r := lineStats(m, false)
	if u != 2 || d != 1 || r != 1 {
		t.Fatalf("plain: got U%d/D%d/R%d, want U2/D1/R1", u, d, r)
	}
	u, d, r = lineStats(m, true)
	// dest dedup folds the library skips into D.
	if u != 2 || d != 6 || r != 1 {
		t.Fatalf("-od: got U%d/D%d/R%d, want U2/D6/R1", u, d, r)
	}
	if u, d, r := lineStats(nil, true); u != 0 || d != 0 || r != 0 {
		t.Fatalf("nil metrics: got U%d/D%d/R%d", u, d, r)
	}
}

// monitorFixtureLines yields exactly U2/D1/R1: two unique credential lines,
// one within-run duplicate, one reject.
var monitorFixtureLines = []string{
	"https://site-a.example:alpha:secret-one",
	"https://site-a.example:alpha:secret-one",
	"https://site-a.example:beta:secret-two",
	"not a credential line at all",
}

func writeMonitorFixture(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(monitorFixtureLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// syncBuf is a mutex-guarded buffer so the test can poll the child's output
// while the pipe copy goroutine writes it.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// monitorProc is one running `sfu -monitor` child.
type monitorProc struct {
	cmd    *exec.Cmd
	stdout *syncBuf
	stderr *syncBuf
	waited *bool
}

// monitorCmd builds the isolated-config child (empty config file, per-run
// -history-path, -no-update-check) for the extra argv and starts it.
func monitorCmd(t *testing.T, workdir string, argv ...string) *monitorProc {
	t.Helper()
	bin := buildSFUE2E(t)
	cfgPath := filepath.Join(workdir, "config.toml")
	if err := os.WriteFile(cfgPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	full := append([]string{"-config", cfgPath, "-no-update-check",
		"-history-path", filepath.Join(workdir, "hist.db")}, argv...)
	cmd := exec.Command(bin, full...)
	cmd.Dir = workdir
	cmd.Env = append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(workdir, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(workdir, "cfg"))
	p := &monitorProc{cmd: cmd, stdout: &syncBuf{}, stderr: &syncBuf{}}
	cmd.Stdout, cmd.Stderr = p.stdout, p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start monitor: %v", err)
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

// startMonitorSession starts a -monitor child on watched; extra flags (and a
// duration positional) go in args before the directory.
func startMonitorSession(t *testing.T, workdir, watched string, args ...string) *monitorProc {
	t.Helper()
	return monitorCmd(t, workdir, append(append([]string{}, args...), watched)...)
}

// runMonitorOnce runs a monitor-shaped invocation expected to exit on its
// own (usage errors) and returns both streams plus the exit code. argv
// carries the whole tail, watched directory included.
func runMonitorOnce(t *testing.T, workdir string, argv ...string) (string, string, int) {
	t.Helper()
	p := monitorCmd(t, workdir, argv...)
	code := p.wait(t)
	return p.stdout.String(), p.stderr.String(), code
}

// interrupt delivers SIGINT and returns the child's exit code.
func (p *monitorProc) interrupt(t *testing.T) int {
	t.Helper()
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal: %v", err)
	}
	return p.wait(t)
}

func (p *monitorProc) wait(t *testing.T) int {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	select {
	case err := <-done:
		*p.waited = true
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		if err != nil {
			t.Fatalf("wait monitor: %v", err)
		}
		return 0
	case <-time.After(30 * time.Second):
		_ = p.cmd.Process.Kill()
		t.Fatal("monitor did not exit in time")
		return -1
	}
}

// sfuOutputs lists the run output artifacts in dir (sfu_<stamp>* files;
// debug logs are sfu-debug-* and never match).
func sfuOutputs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "sfu_") {
			out = append(out, e.Name())
		}
	}
	return out
}

// waitOutputs polls until dir holds n output artifacts.
func waitOutputs(t *testing.T, dir string, n int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if got := len(sfuOutputs(t, dir)); got >= n {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d output(s) in %s; have %v", n, dir, sfuOutputs(t, dir))
}

// waitStderr polls the child's stderr until it contains want.
func (p *monitorProc) waitStderr(t *testing.T, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(p.stderr.String(), want) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %q in monitor stderr:\n%s", want, p.stderr.String())
}

// Usage rejections resolve the flag value separately from the input path.
func TestMonitorUsageRejections(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "dir")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	file := writeMonitorFixture(t, dir, "in.txt")
	const rule = "-monitor takes a time interval; the watched folder is the input folder"
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"file input", []string{file, "-monitor"}, "must be a directory"},
		{"missing input", []string{"-monitor"}, "no input path provided"},
		{"time without input", []string{"-monitor", "5"}, "no input path provided"},
		{"path after monitor", []string{"-monitor", "./dir"}, rule},
		{"garbage interval", []string{"-monitor", "abc", watch}, rule},
		{"zero seconds", []string{"-monitor", "0", watch}, rule},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := runMonitorOnce(t, dir, tc.args...)
			if code != 2 {
				t.Fatalf("exit = %d, want 2\nstderr:\n%s", code, stderr)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("stderr missing %q:\n%s", tc.want, stderr)
			}
			if strings.TrimSpace(stdout) != "" {
				t.Fatalf("stdout not empty:\n%s", stdout)
			}
		})
	}
}

// monitorFixtureLinesWide yields U<n>/D0/R0: n distinct credential lines,
// enough to push the DONE recap's counters past the thousands-separator
// threshold (item 32).
func monitorFixtureLinesWide(n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("https://site-w%04d.example:alpha:secret-%04d", i, i)
	}
	return lines
}

func writeMonitorFixtureWide(t *testing.T, dir, name string, n int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(monitorFixtureLinesWide(n), "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// Exact inputs + DONE row parity (§II.14.1 + §II.11 aggregate gate): only the
// stable file is ingested, its table row carries the same U/D/R a one-shot
// run of the same fixture reports, and a DONE file never re-triggers.
func TestMonitorExactInputsAndDoneRowParity(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// 1,200 distinct lines: the recap's U counter crosses the comma threshold,
	// so this pin discriminates the comma'd cell shape from the bare one.
	writeMonitorFixtureWide(t, watch, "a.txt", 1200)

	// One-shot parity probe of the same fixture bytes: the -json FILE summary
	// carries the adapter's inputs.
	one := t.TempDir()
	oneCfg := filepath.Join(one, "config.toml")
	if err := os.WriteFile(oneCfg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fixtureCopy := writeMonitorFixtureWide(t, one, "a.txt", 1200)
	oneJSON := filepath.Join(one, "stats.jsonl")
	cmd := exec.Command(buildSFUE2E(t), "-config", oneCfg, "-no-tui", "-no-update-check",
		"-history-path", filepath.Join(one, "h.db"), "-json", oneJSON, fixtureCopy)
	cmd.Dir = one
	cmd.Env = append(os.Environ(),
		"XDG_DATA_HOME="+filepath.Join(one, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(one, "cfg"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("one-shot failed: %v\n%s", err, out)
	}
	probeRaw, err := os.ReadFile(oneJSON)
	if err != nil {
		t.Fatal(err)
	}
	var u, d, r int64
	sawSummary := false
	for _, ln := range strings.Split(string(probeRaw), "\n") {
		if ln == "" {
			continue
		}
		var snap struct {
			Event   string `json:"event"`
			Summary *struct {
				Lines *struct {
					Unique   int64 `json:"unique"`
					Dupes    int64 `json:"dupes"`
					Rejected int64 `json:"rejected"`
				} `json:"lines"`
			} `json:"summary"`
		}
		if json.Unmarshal([]byte(ln), &snap) != nil || snap.Event != "summary" || snap.Summary == nil || snap.Summary.Lines == nil {
			continue
		}
		u, d, r = snap.Summary.Lines.Unique, snap.Summary.Lines.Dupes, snap.Summary.Lines.Rejected
		sawSummary = true
	}
	if !sawSummary {
		t.Fatalf("no summary event in one-shot stream:\n%s", probeRaw)
	}

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p.waitStderr(t, "DONE", 15*time.Second)
	// The DONE data cell is the per-counter MULTILINE shape (sfu-table lane):
	// three physical lines `U:2 (50%)` / `D:1 (25%)` / `R:1 (25%)` — space
	// before the paren, pct = share of the row's own u+d+r. Parity with the
	// one-shot summary's U/D/R means each counter's value (not its row
	// percent) must match.
	cell := p.stderr.String()
	// The recap cell renders thousands separators (item 32): the expectation
	// is built through the shared formatter so it matches the comma'd shape
	// for any count (a bare "U:%d (" pin here read green across the comma
	// flip once the fixture stayed sub-threshold).
	for _, want := range []string{
		fmt.Sprintf("U:%s (", monitortable.FormatCount(u)),
		fmt.Sprintf("D:%s (", monitortable.FormatCount(d)),
		fmt.Sprintf("R:%s (", monitortable.FormatCount(r)),
	} {
		if !strings.Contains(cell, want) {
			t.Fatalf("monitor stderr missing DONE counter %q:\n%s", want, cell)
		}
	}

	// Session-seen: two extra polls must not re-run the file.
	time.Sleep(2500 * time.Millisecond)
	if got := len(sfuOutputs(t, dir)); got != 1 {
		t.Fatalf("re-triggered after DONE: %d output(s): %v", got, sfuOutputs(t, dir))
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
}

// Stability seam (§II.14.2): a file still being written is never ingested —
// its (size, mtime) keeps changing, so the gate keeps it out of every batch.
func TestMonitorMidWriteFileNotIngested(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p.waitStderr(t, "DONE", 15*time.Second)

	// b.txt lands mid-write: appended to every 500ms, so never stable.
	if err := os.WriteFile(filepath.Join(watch, "b.txt"), []byte("https://site-b.example:gamma:secret-one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go func() {
		tk := time.NewTicker(500 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				f, err := os.OpenFile(filepath.Join(watch, "b.txt"), os.O_APPEND|os.O_WRONLY, 0o644)
				if err != nil {
					return
				}
				fmt.Fprintf(f, "https://site-b.example:gamma:secret-one\n")
				f.Close()
			}
		}
	}()
	time.Sleep(4500 * time.Millisecond)
	close(stop)
	if got := len(sfuOutputs(t, dir)); got != 1 {
		t.Fatalf("mid-write file ingested: %d output(s): %v", got, sfuOutputs(t, dir))
	}
	if strings.Count(p.stderr.String(), "DONE") < 1 || strings.Contains(p.stderr.String(), "RUNNING") && strings.Count(p.stderr.String(), "| 2 |") > 0 {
		t.Fatalf("mid-write file produced a batch:\n%s", p.stderr.String())
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
}

// A USAGE-class per-run failure (invalid -o target) is deterministic: the
// session exits 2 with the usage prose instead of re-running the same failed
// invocation every poll (v6 final review amendment 1).
func TestMonitorUsageFailureExits(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")

	_, stderr, code := runMonitorOnce(t, dir, "-monitor", "1s", "-o", filepath.Join(dir, "nope"), watch)
	if code != exitcode.Usage {
		t.Fatalf("bad -o under -monitor: exit = %d, want %d (usage)\nstderr:\n%s", code, exitcode.Usage, stderr)
	}
	if !strings.Contains(stderr, "-h for help") {
		t.Fatalf("usage failure must print the usage hint:\n%s", stderr)
	}
}

// FAILED retries (§II.14.8): a RUNTIME per-file failure (unreadable source)
// fails its row, the file is not marked seen, and the loop keeps watching —
// one FAILED row per poll, paced by the interval (amendment 2).
func TestMonitorFailedRowRetries(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	src := writeMonitorFixture(t, watch, "a.txt")
	if err := os.Chmod(src, 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(src, 0o644) // let t.TempDir clean up

	p := startMonitorSession(t, dir, watch, "-monitor", "900ms")
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(p.stderr.String(), "FAILED") >= 2 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got := strings.Count(p.stderr.String(), "FAILED"); got < 2 {
		t.Fatalf("want >=2 FAILED rows (runtime failure retries next poll), got %d:\n%s", got, p.stderr.String())
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130 (monitor keeps looping after FAILED)\nstderr:\n%s", code, p.stderr.String())
	}
}

// Output self-exclusion (§II.14.5, v6 blocker 4): running from inside the
// watched directory puts the run's outputs back into the discovery tree —
// they are excluded by exact path after the producing run, never
// re-ingested, and directories are never excluded wholesale.
func TestMonitorSelfExcludesOutputs(t *testing.T) {
	watch := t.TempDir() // workdir == watched dir: default -o (CWD) lands here
	writeMonitorFixture(t, watch, "a.txt")

	p := startMonitorSession(t, watch, ".", "-monitor", "1s")
	// a.txt + exactly one output once ingested...
	waitOutputs(t, watch, 1, 15*time.Second)
	// ...and two extra polls must not rediscover the output as a source.
	time.Sleep(2500 * time.Millisecond)
	txt := 0
	entries, err := os.ReadDir(watch)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".txt") {
			txt++
		}
	}
	if txt != 2 {
		t.Fatalf("want a.txt + 1 output (2 .txt), got %d:\n%v", txt, entries)
	}
	if got := len(sfuOutputs(t, watch)); got != 1 {
		t.Fatalf("output re-ingested: %v", sfuOutputs(t, watch))
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
}

// Ctrl+C between batches (§II.14.6): clean stop with exit 130. Re-pinned to
// the 2026-11-22 display contract: on a PIPE (the test harness captures via
// pipes) an idle session prints ZERO table bytes — snapshots are per state
// change only and the final snapshot is TTY-only — while the exit prose
// stays.
func TestMonitorCtrlCBetweenBatchesExits130(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	time.Sleep(1500 * time.Millisecond) // one empty poll
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	stderr := p.stderr.String()
	if !strings.Contains(stderr, "cleaning up and exiting") {
		t.Fatalf("stderr missing clean-stop message:\n%s", stderr)
	}
	if strings.Contains(stderr, "time      files") {
		t.Fatalf("idle pipe session printed table bytes (snapshots are per state change, no final duplicate):\n%s", stderr)
	}
}

// Ctrl+C during a batch (§II.14.7): graceful drain, STOPPED row, exit 130.
func TestMonitorCtrlCDuringBatchStopsRow(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// ~60MB: the parse provably outlasts the signal window, while the
	// post-signal drain stays well inside termctl's 5s interrupt grace —
	// a bigger fixture force-exits on the cleanup timeout instead of
	// rendering the STOPPED row.
	writeRepeatedInput(t, watch, "big.txt", "https://site-a.example:user:password123456\n", 1_500_000)

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	p.waitStderr(t, "RUNNING", 20*time.Second)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	if !strings.Contains(p.stderr.String(), "STOPPED") {
		t.Fatalf("stderr missing STOPPED row:\n%s", p.stderr.String())
	}
}

// Pinned display contract (2026-11-22 rework), pipe half: the table on a
// PIPE is ONE plain snapshot per actual STATE change — never per tick, no
// final duplicate at exit. An idle session prints zero table bytes; a
// one-file batch prints exactly two snapshots (RUNNING at batch start, DONE
// at batch end) and extra polls after DONE add nothing.
func TestMonitorPipeSnapshotsPerStateChange(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}

	// Idle: polls only, no batch → zero table bytes on the pipe.
	idle := startMonitorSession(t, dir, watch, "-monitor", "300ms")
	time.Sleep(1200 * time.Millisecond) // several empty polls
	if code := idle.interrupt(t); code != 130 {
		t.Fatalf("idle exit = %d, want 130\nstderr:\n%s", code, idle.stderr.String())
	}
	if strings.Contains(idle.stderr.String(), "time      files") {
		t.Fatalf("idle pipe session printed table bytes:\n%s", idle.stderr.String())
	}

	// One-file batch: exactly RUNNING then DONE, once each.
	writeMonitorFixture(t, watch, "a.txt")
	p := startMonitorSession(t, dir, watch, "-monitor", "300ms")
	p.waitStderr(t, "DONE", 15*time.Second)
	time.Sleep(1500 * time.Millisecond) // >=2 extra polls after DONE
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	stderr := p.stderr.String()
	if got := strings.Count(stderr, "time      files"); got != 2 {
		t.Fatalf("want exactly 2 table snapshots (RUNNING then DONE), got %d:\n%s", got, stderr)
	}
	if got := strings.Count(stderr, "RUNNING"); got != 1 {
		t.Fatalf("want exactly 1 RUNNING snapshot, got %d:\n%s", got, stderr)
	}
	if r, d := strings.Index(stderr, "RUNNING"), strings.Index(stderr, "DONE"); r < 0 || d < r {
		t.Fatalf("snapshots out of order (want RUNNING before DONE):\n%s", stderr)
	}
}

// Pinned display contract (2026-11-22 rework), frame half: the live TTY
// frame composes like renderMainFrame minus the bars — MONITOR phase header
// (spinner icon + elapsed clock), the table rows inside the gradient box,
// and the live-screen footer.
func TestMonitorFrameWidthBudget(t *testing.T) {
	tbl := monitortable.New()
	i := tbl.Start(1, 12)
	tbl.Finish(i, 1, 12, 1, 2, 3)
	now := time.Now()
	for _, w := range []int{80, 76, 75, 66, 38, 24, 23, 16, 14, 8, 7, 80} {

		lines := monitorFrameLines(w, tbl, now, now.Add(time.Second), &monTotals{}, false, true, nil)
		for _, line := range lines {
			if n := tuiVisibleWidth(line); n > w {
				t.Errorf("width %d: line spans %d cells: %q", w, n, line)
			}
		}
		plain := strings.Join(lines, "\n")
		if strings.Contains(plain, "run time") || (w == 80 && !regexp.MustCompile(`DONE [0-9]{2}:[0-9]{2}`).MatchString(plain)) {
			t.Errorf("width %d: elapsed must be in DONE, not a separate column:\n%s", w, plain)
		}
	}
}

func TestMonitorSubtitleDoesNotReadInFlightTotals(t *testing.T) {
	var totals monTotals
	totals.addRun("/tmp/in/a.txt", 17, 3, 1) // the first clean unit finished, the batch has not
	tbl := monitortable.New()
	tbl.Start(2, 1024)
	now := time.Now()
	w := 80
	got := stripANSI(strings.Join(monitorFrameLines(w, tbl, now, now, &totals, true, true, nil), "\n"))
	if !strings.Contains(got, "RUNNING") || strings.Contains(got, "unique 17") {
		t.Fatalf("RUNNING frame exposed uncommitted batch totals:\n%s", got)
	}
}

func TestMonitorSubtitlePublishesZeroLineDone(t *testing.T) {
	var totals monTotals
	totals.addRun("/tmp/in/a.txt", 0, 0, 0)
	if got := monitorSubtitle(&totals, 80, 7); got != nil {
		t.Fatalf("clean unit while still RUNNING published %q", got)
	}
	totals.publish(0, 0, 0)
	const want = "unique 0 (0%) · dupes 0 (0%) · rejected 0 (0%)"
	if got := strings.TrimSpace(stripANSI(strings.Join(monitorSubtitle(&totals, 80, 7), " "))); got != want {
		t.Fatalf("zero-lines DONE = %q; want %q", got, want)
	}
}

func TestMonitorSubtitleAlignsToTitle(t *testing.T) {
	var totals monTotals
	totals.publish(1_234_567, 8_765_432, 9_876_543)
	tbl := monitortable.New()
	tbl.Start(1, 12)
	now := time.Now()
	for _, w := range []int{80, 50, 24} {
		lines := monitorFrameLines(w, tbl, now, now, &totals, true, true, nil)
		hdr := stripANSI(lines[1])
		m := strings.Index(hdr, "MONITOR")
		if m < 0 {
			t.Fatalf("width %d: MONITOR title absent: %q", w, hdr)
		}
		anchor := tuiVisibleWidth(hdr[:m])
		want := 1
		if w < 80 {
			want = 3
		}
		for _, raw := range lines[2 : 2+want] {
			plain := stripANSI(raw)
			offset := len(plain) - len(strings.TrimLeft(plain, " "))
			if offset != anchor || tuiVisibleWidth(raw) > w {
				t.Errorf("width %d: subtitle offset/width %d/%d, want offset %d: %q", w, offset, tuiVisibleWidth(raw), anchor, plain)
			}
		}
		if !strings.Contains(stripANSI(lines[len(lines)-1]), "ctrl+c to quit") || len(lines) > termHeight()-1 {
			t.Errorf("width %d: frame clipped its quit hint or exceeds the height budget", w)
		}
	}
}

func TestMonitorFrameLinesComposition(t *testing.T) {
	tbl := monitortable.New()
	tbl.Start(2, 4096)
	lines := monitorFrameLines(termWidth(), tbl, time.Now().Add(-time.Minute), time.Now().Add(30*time.Second), &monTotals{}, false, true, nil)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "MONITOR (") {
		t.Fatalf("frame missing the MONITOR countdown tag:\n%s", joined)
	}
	if !regexp.MustCompile(`MONITOR \((2[89]|30)s\)`).MatchString(joined) {
		t.Fatalf("countdown must show ~30s (fresh 30s sweep): %s", joined)
	}
	if !regexp.MustCompile(`time +files +size +status +data +│`).MatchString(joined) {
		t.Fatalf("frame missing the six-column table header:\n%s", joined)
	}
	if !strings.Contains(joined, "RUNNING") {
		t.Fatalf("frame missing the RUNNING row:\n%s", joined)
	}
	for _, line := range lines {
		if strings.Contains(line, "RUNNING") && strings.Count(line, "│") != 2 {
			t.Fatalf("want outer walls only: %q", line)
		}
	}
	if !strings.Contains(joined, "sfu is open-source") || !strings.Contains(joined, "snowx.dev") {
		t.Fatalf("frame missing the footer taglines:\n%s", joined)
	}
}

// -silent (§II.14.10): quiet on BOTH streams across a full cycle — no table,
// no recaps, no interrupt prose — while usage errors keep printing and exit
// codes stay.
func TestMonitorSilentQuietBothStreams(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-silent", "-debug")
	waitOutputs(t, dir, 1, 15*time.Second)
	time.Sleep(1500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstdout:\n%s\nstderr:\n%s", code, p.stdout.String(), p.stderr.String())
	}
	if strings.TrimSpace(p.stdout.String()) != "" || strings.TrimSpace(p.stderr.String()) != "" {
		t.Fatalf("-silent produced output\nstdout:\n%s\nstderr:\n%s", p.stdout.String(), p.stderr.String())
	}
	// -debug is a file, not stdout prose: the session log still writes.
	if _, err := os.Stat(findSessionDebugLog(t, dir)); err != nil {
		t.Fatalf("session debug log missing under -silent: %v", err)
	}

	// usage errors survive -silent (the old -del combination check is gone:
	// -monitor -del is legal since monitor iteration 2).
	badInput := writeMonitorFixture(t, dir, "plain.txt")
	_, stderr, code := runMonitorOnce(t, dir, badInput, "-monitor", "-silent")
	if code != 2 || !strings.Contains(stderr, "must be a directory") {
		t.Fatalf("usage error under -silent: exit=%d stderr:\n%s", code, stderr)
	}
}

// 4th review fix 1: -silent is quiet in ONE-SHOT mode too — quietRecap is
// initialized from the flag at cfg construction (not only inside the
// monitor branch), so a plain `sfu -silent INPUT` stays wordless.
func TestSilentOneShotQuiet(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in.txt")
	if err := os.WriteFile(in, []byte("https://site-s.example:user:pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out") + string(filepath.Separator)
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	stderr, code := runSFUSpaceForm(t, dir, "",
		"-no-update-check", "-silent", "-o", out,
		"-history-path", filepath.Join(dir, "h.sqlite3"), in)
	if code != 0 {
		t.Fatalf("one-shot -silent exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	if strings.Contains(stderr, "COMPLETE") || strings.Contains(stderr, "Unique") {
		t.Fatalf("one-shot -silent must suppress the recap:\n%s", stderr)
	}
}

// -json FILE lifecycle (§II.14.11): the file is truncated ONCE per invocation
// (a previous session's content is gone), this invocation's run-1 events
// survive run-2, the summary carries the U/D/R adapter, and stdout stays
// pure (the stream never touches it in FILE mode).
func TestMonitorJSONFileTruncateOnceSurvivesRuns(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")
	jsonl := filepath.Join(dir, "stats.jsonl")
	if err := os.WriteFile(jsonl, []byte("PREVIOUS SESSION SENTINEL\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-json", jsonl)
	waitOutputs(t, dir, 1, 15*time.Second)
	// Second file → second per-run stream in the SAME file.
	writeMonitorFixtureB(t, watch, "b.txt")
	waitOutputs(t, dir, 2, 20*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}

	raw, err := os.ReadFile(jsonl)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SENTINEL") {
		t.Fatalf("previous session content survived the invocation-start truncate:\n%s", raw)
	}
	starts, summaries := 0, 0
	var lastLines struct {
		Unique, Dupes, Rejected int64
	}
	for _, ln := range strings.Split(string(raw), "\n") {
		if ln == "" {
			continue
		}
		var snap struct {
			Event   string `json:"event"`
			Summary *struct {
				Lines *struct {
					Unique   int64 `json:"unique"`
					Dupes    int64 `json:"dupes"`
					Rejected int64 `json:"rejected"`
				} `json:"lines"`
			} `json:"summary"`
		}
		if json.Unmarshal([]byte(ln), &snap) != nil {
			t.Fatalf("non-JSON line in -json file: %q", ln)
		}
		switch snap.Event {
		case "start":
			starts++
		case "summary":
			summaries++
			if snap.Summary != nil && snap.Summary.Lines != nil {
				lastLines.Unique, lastLines.Dupes, lastLines.Rejected = snap.Summary.Lines.Unique, snap.Summary.Lines.Dupes, snap.Summary.Lines.Rejected
			}
		}
	}
	if starts < 2 || summaries < 2 {
		t.Fatalf("want >=2 start and >=2 summary events across the two runs, got %d/%d:\n%s", starts, summaries, raw)
	}
	if lastLines.Unique != 2 || lastLines.Dupes != 1 || lastLines.Rejected != 1 {
		t.Fatalf("last summary adapter = U%d/D%d/R%d, want U2/D1/R1", lastLines.Unique, lastLines.Dupes, lastLines.Rejected)
	}
	if strings.TrimSpace(p.stdout.String()) != "" {
		t.Fatalf("stdout not pure in FILE mode:\n%s", p.stdout.String())
	}
	// M8a re-pin: -json disables the session table (§II.7 — NDJSON is THE
	// output); stderr carries only the plain per-run recaps, never a frame.
	if strings.Contains(p.stderr.String(), "time      files") {
		t.Fatalf("table rendered on stderr under -json FILE:\n%s", p.stderr.String())
	}
}

// The kept in-tree -json collision rejection (§II.7): a target inside the
// watched tree is a usage error before anything runs.
func TestMonitorJSONInTreeTargetRejected(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runMonitorOnce(t, dir, watch, "-monitor", "-json", filepath.Join(watch, "in.jsonl"))
	if code != 2 {
		t.Fatalf("exit = %d, want 2\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "overlaps input directory") {
		t.Fatalf("stderr missing collision rejection:\n%s", stderr)
	}
}

// -json stdout target under -monitor (§II.14.11): stdout carries only the
// NDJSON stream — every line parses — while the table owns stderr. The bare
// `-json` form means stdout; it rides in front of another flag so the
// positional splitter does not read the watched directory as its value.
func TestMonitorJSONStdoutPurity(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-json", "-no-fast-path")
	waitOutputs(t, dir, 1, 15*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstdout:\n%s\nstderr:\n%s", code, p.stdout.String(), p.stderr.String())
	}
	stdout := p.stdout.String()
	if strings.TrimSpace(stdout) == "" {
		t.Fatal("stdout stream empty under -json")
	}
	starts := 0
	for _, ln := range strings.Split(stdout, "\n") {
		if ln == "" {
			continue
		}
		var snap map[string]any
		if json.Unmarshal([]byte(ln), &snap) != nil {
			t.Fatalf("non-JSON line on stdout: %q", ln)
		}
		if snap["event"] == "start" {
			starts++
		}
	}
	if starts < 1 {
		t.Fatalf("no start event on stdout:\n%s", stdout)
	}
	// M8a re-pin: -json disables the session table (§II.7 — NDJSON is THE
	// output); stderr carries only the plain per-run recaps, never a frame.
	if strings.Contains(p.stderr.String(), "time      files") {
		t.Fatalf("table rendered on stderr under -json:\n%s", p.stderr.String())
	}
}

// Blocker 3 pin (§II.14.12), coalesced (2026-11-30): one run per poll-batch
// mints ONE fresh run identity — a two-file batch produces ONE output — and
// a LATER batch's run mints a distinct one. Fresh per-RUN identity, never
// per process.
func TestMonitorDistinctStampsAcrossPerFileRuns(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")
	writeMonitorFixtureB(t, watch, "b.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s")
	waitOutputs(t, dir, 1, 20*time.Second)
	time.Sleep(500 * time.Millisecond)
	// The two same-poll files ran as ONE coalesced batch: exactly one
	// output so far, despite both being approved together.
	if outs := sfuOutputs(t, dir); len(outs) != 1 {
		t.Fatalf("two same-poll files produced %v, want ONE batch output", outs)
	}
	// A file arriving in a LATER poll starts a second batch — a fresh
	// identity, never a reuse of the first run's stamp.
	writeMonitorFixtureC(t, watch, "c.txt")
	waitOutputs(t, dir, 2, 20*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	outs := sfuOutputs(t, dir)
	if len(outs) != 2 {
		t.Fatalf("want 2 outputs (one per batch), got %v", outs)
	}
	stamp := func(name string) string {
		m := strings.SplitN(strings.TrimPrefix(name, "sfu_"), ".", 2)
		return m[0]
	}
	if stamp(outs[0]) == stamp(outs[1]) {
		t.Fatalf("batch runs reused one run identity: %v", outs)
	}
}

// monitorFixtureLinesC is a third fixture with DIFFERENT content (byte-equal
// fixtures share a history fingerprint and -monitor implies history).
var monitorFixtureLinesC = []string{
	"https://site-c.example:epsilon:secret-five",
	"https://site-c.example:zeta:secret-six",
	"also not a credential line",
}

func writeMonitorFixtureC(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(monitorFixtureLinesC, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// -monitor -no-tui (§II.14.12): no table, plain per-run recaps on stderr.
func TestMonitorNoTuiPlainRecaps(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-no-tui")
	waitOutputs(t, dir, 1, 15*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	stderr := p.stderr.String()
	if strings.Contains(stderr, "time      files") {
		t.Fatalf("-no-tui still rendered the table:\n%s", stderr)
	}
	if !strings.Contains(stderr, "COMPLETE") {
		t.Fatalf("-no-tui missing the plain per-run recap:\n%s", stderr)
	}
}

// -odr under -monitor (§II.14.4): a dry-run ingest records nothing, but the
// file is still session-seen — no re-extract loop on later polls (one debug
// log per run proves exactly one run happened).
func TestMonitorOdrNoReextractLoop(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(dir, "lib")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-odr", lib+string(os.PathSeparator), "-debug")
	waitDebugLogs(t, dir, 1, 15*time.Second)
	time.Sleep(2500 * time.Millisecond)
	waitDebugLogs(t, dir, 1, 2*time.Second) // still exactly one
	if got := len(sfuOutputs(t, dir)); got != 0 {
		t.Fatalf("dry run wrote output: %v", sfuOutputs(t, dir))
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
}

// monitorFixtureLinesB is a second fixture with DIFFERENT content: byte-equal
// fixtures share a history fingerprint, and -monitor implies history — the
// second file would be a legitimate all-skip, not a second ingest.
var monitorFixtureLinesB = []string{
	"https://site-b.example:gamma:secret-three",
	"https://site-b.example:gamma:secret-three",
	"https://site-b.example:delta:secret-four",
	"still not a credential line",
}

func writeMonitorFixtureB(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(strings.Join(monitorFixtureLinesB, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// waitDebugLogs polls until dir holds n sfu-debug-* logs (one per run).
func waitDebugLogs(t *testing.T, dir string, n int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	count := func() int {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		c := 0
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "sfu-debug-") {
				c++
			}
		}
		return c
	}
	for time.Now().Before(deadline) {
		if count() == n {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d debug log(s); have %d", n, count())
}
