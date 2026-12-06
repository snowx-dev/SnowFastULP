//go:build unix

package main

// #13 countdown pin: after a batch, the sweep countdown must DECREASE
// through the following idle sleep (the sweep clock re-arms right BEFORE
// the sleep, never at loop top). The pre-iteration code armed at loop top,
// so the post-batch idle sleep rendered a frozen (0s) — RED-validated by
// moving the armSweep call back to loop top (test failed on constant 0).
//
// The countdown only renders in the live TTY frame, so this runs the real
// binary on a pty. The harness must ANSWER termenv's one-time OSC-11
// background probe (plus its CSI 6n cursor report), or the first
// AdaptiveColor render stalls the full 5s OSCTimeout — DefaultStyles()'s
// adaptive status/data colors made the monitor frame adaptive-rendering.

import (
	"archive/zip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func startSFLMonitorPTY(t *testing.T, cmd *exec.Cmd, cols, rows uint16) (func() string, <-chan struct{}) {
	t.Helper()
	// The child must never touch the REAL user state: internal/config's
	// migration records a version-baseline .state sidecar into the real
	// ~/.local/share/snowfast/config-state/ on first sight of every fresh
	// temp config path (F3, 2026-12-01). HOME/XDG land in the test's temp
	// tree, the same block runSandboxed uses. Later keys win in exec, so
	// these override any real values the caller appended.
	sandbox := t.TempDir()
	cmd.Env = append(cmd.Env,
		"HOME="+filepath.Join(sandbox, "home"),
		"XDG_DATA_HOME="+filepath.Join(sandbox, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(sandbox, "cfg"),
		"XDG_CACHE_HOME="+filepath.Join(sandbox, "cache"),
	)
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("pty: %v", err)
	}
	t.Cleanup(func() { _ = master.Close() })
	n, err := unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skipf("pty: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("pty unlock: %v", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR, 0)
	if err != nil {
		t.Skipf("pty slave: %v", err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	if err := unix.IoctlSetWinsize(int(master.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols}); err != nil {
		t.Skipf("winsize: %v", err)
	}

	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave

	// Reader: answer the OSC-11 probe once, accumulate the raw stream
	// behind a mutex so the stop condition can poll it live.
	var mu sync.Mutex
	var raw strings.Builder
	answered := false
	var tail []byte
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 8192)
		for {
			c, err := master.Read(buf)
			if c > 0 {
				chunk := string(buf[:c])
				mu.Lock()
				if !answered {
					// The query can be split across reads: search the
					// accumulated tail, then keep a short tail for the
					// next read.
					tail = append(tail, buf[:c]...)
					if i := strings.Index(string(tail), "\x1b]11;?\x1b\\"); i >= 0 {
						// Reply like a real terminal: dark background + the
						// cursor report termenv reads back.
						master.Write([]byte("\x1b]11;rgb:2b2b/2b2b/2b2b\x1b\\\x1b[1;1R"))
						answered = true
						tail = nil
					} else if len(tail) > 16 {
						tail = tail[len(tail)-16:]
					}
				}
				raw.WriteString(chunk)
				mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()

	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	_ = slave.Close() // EOF on the master now follows the child exit
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	snapshot := func() string {
		mu.Lock()
		defer mu.Unlock()
		return raw.String()
	}
	return snapshot, drained
}

// The sampled history read holds unit two open after unit one has committed.
// Observe both the loop's seam and a subsequent ticker paint; a wall-clock
// sleep alone would not distinguish this from an entirely finished batch.
func TestMonitorPublishedTotalsFollowDoneRows(t *testing.T) {
	r := newExitRun(t)
	dir := r.dir
	t.Setenv("SNOWFAST_TEST_FP_READ_PAUSE_MS", "900")
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	stage := func(batch string, a, b int) [2]string {
		t.Helper()
		arriving := filepath.Join(dir, batch)
		if err := os.Mkdir(arriving, 0o755); err != nil {
			t.Fatal(err)
		}
		var paths [2]string
		for i, n := range []int{a, b} {
			name := fmt.Sprintf("%s-%d.zip", batch, i)
			var content strings.Builder
			for j := 0; j < n; j++ {
				fmt.Fprintf(&content, "URL: https://%s-%d.example\nUSER: user%d\nPASS: fixture\n\n", batch, i, j)
			}
			writeHistoryZip(t, filepath.Join(arriving, name), "Passwords.txt", content.String())
			paths[i] = filepath.Join(watch, batch, name)
		}
		if err := os.Rename(arriving, filepath.Join(watch, batch)); err != nil {
			t.Fatal(err)
		}
		return paths
	}
	first := stage("batch-one", 1, 2)
	config := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(r.bin, "-config", config, "-no-update-check", "-history-path", filepath.Join(dir, "his.db"),
		"-o", r.out+"/", "-monitor", "350ms", "-debug", watch)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+dir)
	snapshot, drained := startSFLMonitorPTY(t, cmd, 80, 24)

	// Screen sampling (frame-diff round re-pin): the live frame may now emit
	// diff fragments, so content is read from the REPLAYED SCREEN after each
	// emitted frame (chunkScreens over the ptyScreenModel), never from a
	// full-frame byte regex.
	row := regexp.MustCompile(`(?m)^\r? +│ +(\d+) +\d\d:\d\d:\d\d +[^\n]*?\b(RUNNING|DONE)\b`)
	sigma := regexp.MustCompile(`\bunique \d+ \(\d+%\)`)
	frames := func() []string { return chunkScreens(snapshot(), 80, 24) }
	wait := func(label string, check func() bool) {
		t.Helper()
		for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if check() {
				return
			}
		}
		latest := frames()
		if len(latest) > 0 {
			t.Fatalf("did not observe %s, last frame:\n%s", label, latest[len(latest)-1])
		}
		t.Fatalf("did not observe %s or any PTY frame", label)
	}
	log := func() string {
		matches, _ := filepath.Glob(filepath.Join(r.out, "sfl_monitor_debug_*.log"))
		if len(matches) == 1 {
			b, _ := os.ReadFile(matches[0])
			return string(b)
		}
		return ""
	}
	latest := func(n, status string, after int) string {
		got := frames()
		if len(got) <= after {
			return ""
		}
		frame := got[len(got)-1]
		if m := row.FindStringSubmatch(frame); m != nil && m[1] == n && m[2] == status {
			return frame
		}
		return ""
	}
	observe := func(n string, paths [2]string, running, done string) {
		t.Helper()
		inFlight := func() bool {
			l := log()
			return strings.Contains(l, "run: end "+paths[0]) && strings.Contains(l, "run: start "+paths[1]) && !strings.Contains(l, "run: end "+paths[1])
		}
		wait("unit two after unit one completed", inFlight)
		after := len(frames())
		var frame string
		wait("ticker RUNNING frame with second unit open", func() bool {
			frame = latest(n, "RUNNING", after)
			return frame != ""
		})
		if !inFlight() || sigma.FindString(frame) != running {
			t.Fatalf("batch %s: expected prior totals %q with unit two open:\n%s", n, running, frame)
		}
		wait("DONE frame", func() bool { frame = latest(n, "DONE", 0); return frame != "" })
		if sigma.FindString(frame) != done {
			t.Fatalf("batch %s: DONE did not publish exactly %q:\n%s", n, done, frame)
		}
	}
	observe("1", first, "", "unique 3 (100%)")
	observe("2", stage("batch-two", 4, 5), "unique 3 (100%)", "unique 12 (100%)")
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("PTY did not drain after Ctrl+C")
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}

	// Check every completed draw, not only the ones the waits sampled.
	// A stale RUNNING composition drawn after DONE is also a failure.
	wants := map[string]string{"1RUNNING": "", "1DONE": "unique 3 (100%)", "2RUNNING": "unique 3 (100%)", "2DONE": "unique 12 (100%)"}
	last, terminal := "", false
	for _, frame := range frames() {
		if m := row.FindStringSubmatch(frame); m != nil {
			want, ok := wants[m[1]+m[2]]
			if !ok || sigma.FindString(frame) != want || m[1] < last || (m[1] == last && terminal && m[2] == "RUNNING") {
				t.Fatalf("mixed or stale frame for row %s %s:\n%s", m[1], m[2], frame)
			}
			last, terminal = m[1], m[2] == "DONE"
		}
	}
}

// A1 (2026-11-29 owner): a batch whose salvage carried data publishes its
// counts to the top-of-table total UDR even though the row reads FAILED —
// the data was written; the FAILED cell only flavors the row. The subtitle
// renders only in the live TTY frame, so this rides the pty harness.
// Fixture: a truncated multi-volume RAR (the first members decode before
// the gap) plus a zero-yield corrupt sibling whose failure sets the batch
// reason. Skips without a rar packer (like the salvage exit-code pin).
func TestMonitorFailedBatchWithSalvagePublishesTotals(t *testing.T) {
	r := newExitRun(t)
	dir := r.dir
	watch := filepath.Join(dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	parts := writeSalvageVolumeSet(t, watch, 12)
	for _, p := range parts[3:] { // keep part01..03: the first members salvage
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	broken := filepath.Join(watch, "broken.zip")
	if err := os.WriteFile(broken, []byte("not a zip"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "empty.toml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(r.bin, "-config", config, "-no-update-check", "-history-path", filepath.Join(dir, "his.db"),
		"-o", r.out+"/", "-monitor", "350ms", "-debug", watch)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+dir)
	snapshot, drained := startSFLMonitorPTY(t, cmd, 100, 24)

	// Screen sampling (frame-diff round re-pin): the live frame may now emit
	// diff fragments, so content is read from the REPLAYED SCREEN after each
	// emitted frame (chunkScreens over the ptyScreenModel), never from a
	// full-frame byte regex.
	// 2026-11-30 run-status UX: the batch carried data, so the row is an
	// orange DONE carrying the broken sibling's typed reason.
	failedRow := regexp.MustCompile(`(?m)^\r? +│ +1 +\d\d:\d\d:\d\d +[^\n]*?\bDONE\b[^\n]*\bbad archive\b`)
	sigma := regexp.MustCompile(`\bunique 9 \(100%\)`)
	frames := func() []string { return chunkScreens(snapshot(), 100, 24) }
	var failedFrame, sigmaFrame string
	for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		for _, f := range frames() {
			if failedFrame == "" && failedRow.MatchString(f) {
				failedFrame = f
			}
			if sigma.MatchString(f) {
				sigmaFrame = f
			}
		}
		if failedFrame != "" && sigmaFrame != "" {
			break
		}
	}
	if failedFrame == "" {
		t.Fatalf("did not observe the orange DONE row:\n%s", strings.Join(frames(), "\n---\n"))
	}
	if sigmaFrame == "" {
		t.Fatalf("FAILED-with-data batch must publish its salvage counts (unique 9 at 100 pct); last frames:\n%s", strings.Join(frames(), "\n---\n"))
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("PTY did not drain after Ctrl+C")
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}
}

var monitorCountdownRe = regexp.MustCompile(`MONITOR \((\d+)s\)`)

// monitorStepRe extracts the RUNNING cell's live step label — moved here
// from the deleted monitor_step_pty_test.go: the step-evolution proof rides
// THIS capture (one heavy 1.2M-line fixture, not two).
var monitorStepRe = regexp.MustCompile(`(\d+(?:\.\d+)?)%\s*\((scanning|checking-history|extracting|ingesting|done)\)`)

func TestMonitorPTYDefersPathDiagnostics(t *testing.T) {
	r := newExitRun(t)
	watched := filepath.Join(r.dir, "watched")
	if err := os.Mkdir(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(watched, "broken.7z")
	if err := os.WriteFile(bad, []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	var deleteBlocked string
	if os.Geteuid() != 0 {
		locked := filepath.Join(watched, "locked")
		if err := os.Mkdir(locked, 0o755); err != nil {
			t.Fatal(err)
		}
		deleteBlocked = filepath.Join(locked, "Passwords.zip")
		writeHistoryZip(t, deleteBlocked, "Passwords.txt", "URL: https://delete.example\nUSER: fixture\nPASS: dummy\n")
		if err := os.Chmod(locked, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = os.Chmod(locked, 0o755)
			_ = os.Chmod(filepath.Join(watched+"-moved", "locked"), 0o755)
		})
	}
	config := filepath.Join(r.dir, "empty.toml")
	if err := os.WriteFile(config, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(r.bin, "-no-update-check", "-config", config,
		"-history-path", filepath.Join(r.dir, "history.sqlite3"), "-debug", "-del",
		"-o", r.out+"/", "-monitor", "1s", watched)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+r.dir)
	snapshot, drained := startSFLMonitorPTY(t, cmd, 80, 24)
	wait := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("timed out waiting for %s", what)
	}
	const enter, leave = "\x1b[?1049h", "\x1b[?1049l\x1b8"
	wait("alt enter", func() bool { return strings.Contains(snapshot(), enter) })
	// Wait for the typed bad-archive row specifically: the sibling units
	// may batch apart now that structurally complete members bypass the
	// stability wait (2026-11-30 ingest gate), and the rename below must
	// not land before broken.7z has had its poll.
	wait("bad-archive row", func() bool { return strings.Contains(snapshot(), "bad archive") })
	if err := os.Rename(watched, watched+"-moved"); err != nil {
		t.Fatal(err)
	}
	// Wait for two observed polls to exercise diagnostic deduplication.
	wait("repeated root walk", func() bool {
		logs, _ := filepath.Glob(filepath.Join(r.out, "sfl_monitor_debug_*.log"))
		if len(logs) != 1 {
			return false
		}
		b, _ := os.ReadFile(logs[0])
		return strings.Count(string(b), "poll: walk error:") >= 2
	})
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("pty did not drain after SIGINT")
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}
	raw := snapshot()
	if strings.Count(raw, enter) != 1 || strings.Count(raw, leave) != 1 {
		t.Fatal("expected exactly one alt-screen enter and leave/restore pair")
	}
	alt, primary, _ := strings.Cut(strings.SplitN(raw, enter, 2)[1], leave)
	if row := regexp.MustCompile(`FAILED [0-9:]+ +bad archive`); !row.MatchString(monitorANSIRe.ReplaceAllString(alt, "")) || !row.MatchString(primary) {
		t.Error("typed bad-archive reason must be visible live and in final snapshot")
	}
	wantDiagnostics := []string{"sfl: -monitor: " + bad + ": all 1 source(s) failed", "recorded " + bad + " (skips on later polls)", "sfl: -monitor: lstat " + watched + ": no such file or directory"}
	if deleteBlocked != "" {
		wantDiagnostics = append(wantDiagnostics, "sfl: -monitor: delete "+deleteBlocked+": ")
		// A1 (2026-11-29 owner): the deleted-data unit publishes its counts
		// to the live totals even though the row reads FAILED (filesDone > 0);
		// the exit summary still counts it.
		if !strings.Contains(stripMonitorANSI(alt), "unique 1 (") || !regexp.MustCompile(`Unique +1\b`).MatchString(stripMonitorANSI(primary)) {
			t.Error("a post-ingest deletion failure must publish live AND count at exit")
		}
		logs, _ := filepath.Glob(filepath.Join(r.out, "sfl_monitor_debug_*.log"))
		b, err := os.ReadFile(logs[0]) // the earlier log wait established exactly one log
		if err != nil || !strings.Contains(string(b), "session summary runs=2 unique=1 dupes=0 rejected=0 removed=0") {
			t.Errorf("post-ingest deletion failure missing from debug exit accounting: %v\n%s", err, b)
		}
	}
	for _, want := range wantDiagnostics {
		if strings.Contains(alt, want) || strings.Count(primary, want) != 1 {
			t.Errorf("%q: want only once on primary screen, got alt=%t primary=%d", want, strings.Contains(alt, want), strings.Count(primary, want))
		}
	}
}

// TestMonitorCountdownDecrementsThroughIdleSleep: after the batch's DONE
// frame, the following idle sleep's frames show the countdown running
// interval→0 (distinct decreasing values), never the frozen (0s).
func TestMonitorCountdownDecrementsThroughIdleSleep(t *testing.T) {
	r := newExitRun(t)
	watched := filepath.Join(r.dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(r.dir, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The RED for the old armSweep placement needs a batch that OVERRUNS
	// the interval: with a sub-second batch the stale loop-top arm still
	// ticked plausibly, and the frozen-(0s) symptom was unreachable. A
	// ~76MB 1.2M-line stored zip parses for several seconds — far past the
	// 2s interval — so the old code's stale target expires mid-batch and
	// its whole first post-batch sleep renders (0s).
	src := filepath.Join(watched, "Passwords.zip")
	if err := writeBigStoredZip(src, 1200000); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	argv := []string{
		r.bin, "-config", filepath.Join(r.dir, "empty.toml"),
		"-no-update-check", "-od", filepath.Join(r.dir, "lib"),
		"-monitor", "2", watched,
	}
	env := append(os.Environ(),
		"HOME="+filepath.Join(r.dir, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(r.dir, "config"),
		"XDG_DATA_HOME="+filepath.Join(r.dir, "data"),
		"XDG_CACHE_HOME="+filepath.Join(r.dir, "cache"),
		"TMPDIR="+filepath.Join(r.dir, "tmp"),
		"TERM=xterm-256color",
		"COLORTERM=truecolor",
	)
	if err := os.MkdirAll(filepath.Join(r.dir, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = r.dir, env
	snapshot, drained := startSFLMonitorPTY(t, cmd, 120, 40)
	// Poll-then-pin: wait for the DONE row (the batch ran), then let TWO
	// full idle sleeps pass while frames stream, then stop cleanly.
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(monitorANSIRe.ReplaceAllString(snapshot(), ""), "DONE") {
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(monitorANSIRe.ReplaceAllString(snapshot(), ""), "DONE") {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatalf("the batch never completed on the pty:\n%s", monitorANSIRe.ReplaceAllString(snapshot(), ""))
	}
	time.Sleep(4500 * time.Millisecond) // two 2s sleeps of post-batch frames
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("signal: %v", err)
	}
	fuse := time.After(10 * time.Second)
	errCh := make(chan error, 1)
	go func() { errCh <- cmd.Wait() }()
	select {
	case err := <-errCh:
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatalf("wait: %v\noutput:\n%s", err, monitorANSIRe.ReplaceAllString(snapshot(), ""))
		}
		if code != 130 {
			t.Fatalf("exit = %d, want 130:\n%s", code, monitorANSIRe.ReplaceAllString(snapshot(), ""))
		}
	case <-fuse:
		cmd.Process.Kill()
		<-errCh // join the waiter before the helper cleanup can call Wait
		t.Fatalf("child never exited after SIGINT")
	}
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		t.Fatal("pty did not drain after child exited")
	}

	// Split the stream on the per-row erase boundary (each changed row —
	// full frame or diff fragment — begins with a \x1b[2K erase) and
	// collect the countdown of every frame AFTER the FIRST DONE frame —
	// the DONE row persists on screen, so the first DONE fragment is the
	// batch's end marker.
	frames := strings.Split(snapshot(), "\x1b[2K")
	firstDone := -1
	for i, fr := range frames {
		plain := monitorANSIRe.ReplaceAllString(fr, "")
		if firstDone < 0 && strings.Contains(plain, "DONE") {
			firstDone = i
		}
	}
	if firstDone < 0 {
		t.Fatalf("no DONE frame found:\n%s", monitorANSIRe.ReplaceAllString(snapshot(), ""))
	}
	seen := map[int]bool{}
	var seq []int
	for _, fr := range frames[firstDone+1:] {
		plain := monitorANSIRe.ReplaceAllString(fr, "")
		if m := monitorCountdownRe.FindStringSubmatch(plain); m != nil {
			v, _ := strconv.Atoi(m[1])
			if !seen[v] {
				seen[v] = true
				seq = append(seq, v)
			}
		}
	}
	// The countdown must run LIVE through the post-batch idle sleep: the
	// FIRST distinct value after the batch must still be counting down
	// (≥1s). The old code armed at loop top, so a batch that overruns the
	// interval expired its stale target mid-batch and the whole first
	// post-batch sleep rendered (0s) — RED-validated by moving the
	// armSweep call back to loop top (first value was 0).
	if len(seq) == 0 {
		t.Fatalf("no countdown values rendered after the batch")
	}
	if seq[0] < 1 {
		t.Fatalf("the first post-batch idle sleep must count down live (old loop-top arm froze at (0s)); first value %d, values %v", seq[0], seq)
	}
	live := false
	for _, v := range seq {
		if v >= 1 {
			live = true
		}
	}
	if !live {
		t.Fatalf("post-batch countdown frozen at (0s) through the idle sleep; values %v", seq)
	}

	// Step-evolution proof (folded from monitor_step_pty_test.go): the
	// RUNNING cell's step label must move through the phase vocabulary in
	// draw order — extracting frames BEFORE ingesting frames (this run is
	// -od, so the batch crosses the extract→ingest boundary). sfl's feed
	// reads .Phase live per render tick; this is an invariant lock.
	var order []string
	stepSeen := map[string]bool{}
	for _, fr := range frames {
		plain := monitorANSIRe.ReplaceAllString(fr, "")
		if !strings.Contains(plain, "RUNNING") {
			continue
		}
		if m := monitorStepRe.FindStringSubmatch(plain); m != nil && !stepSeen[m[2]] {
			stepSeen[m[2]] = true
			order = append(order, m[2])
		}
	}
	ext, ing := -1, -1
	for i, st := range order {
		switch st {
		case "extracting":
			if ext < 0 {
				ext = i
			}
		case "ingesting":
			if ing < 0 {
				ing = i
			}
		}
	}
	t.Logf("step labels first seen in draw order: %v", order)
	if ext < 0 || ing < 0 {
		t.Fatalf("capture must observe both extracting and ingesting on the RUNNING row: %v\n%s", order, monitorANSIRe.ReplaceAllString(snapshot(), ""))
	}
	if ext > ing {
		t.Fatalf("step went backwards: ingesting rendered before extracting: %v", order)
	}
}

// writeBigStoredZip writes a stored (uncompressed) zip of n credential
// lines — sized so sfl's parse pass takes several seconds.
func writeBigStoredZip(path string, n int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := zip.NewWriter(f)
	entry, err := w.Create("Passwords.txt")
	if err != nil {
		return err
	}
	var buf strings.Builder
	for i := 0; i < n; i++ {
		buf.WriteString(fmt.Sprintf("URL: https://host%d.example\nUSER: user%d\nPASS: pw%d\n", i, i, i))
	}
	if _, err := entry.Write([]byte(buf.String())); err != nil {
		return err
	}
	return w.Close()
}

// TestMonitorConfigMonitorKeyActivates: `[sfl] monitor = "1s"` alone (no
// -monitor flag) puts the binary into monitor mode — the pipe session
// prints the table snapshots and stops cleanly on SIGINT (exit 130); the
// CLI flag wins by suppression (Visited), pinned at the merge level in
// internal/config.
func TestMonitorConfigMonitorKeyActivates(t *testing.T) {
	r := newExitRun(t)
	watched := filepath.Join(r.dir, "watched")
	if err := os.MkdirAll(watched, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHistoryZip(t, filepath.Join(watched, "Passwords.zip"), "Passwords.txt", "URL: https://cfg.example\nUSER: u\nPASS: p\n")
	cfgPath := filepath.Join(r.dir, "monitor.toml")
	if err := os.WriteFile(cfgPath, []byte("[sfl]\ninput = \"./watched\"\nmonitor = \"1s\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(r.bin,
		"-config", cfgPath,
		"-no-update-check",
	)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(),
		"HOME="+filepath.Join(r.dir, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(r.dir, "config"),
		"XDG_DATA_HOME="+filepath.Join(r.dir, "data"),
		"XDG_CACHE_HOME="+filepath.Join(r.dir, "cache"),
		"TMPDIR="+filepath.Join(r.dir, "tmp"),
	)
	if err := os.MkdirAll(filepath.Join(r.dir, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	stderr := &monitorSyncBuf{} // mutex-guarded: the poll loop reads while exec's copier writes
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if b := stderr.String(); strings.Contains(b, "time") && strings.Contains(b, "status") {
			break // the pipe snapshot's table header: monitor mode is active
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("signal: %v", err)
	}
	err := cmd.Wait()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("wait: %v\nstderr:\n%s", err, stderr.String())
	}
	if code != 130 {
		t.Fatalf("exit = %d, want 130 (clean monitor interrupt):\n%s", code, stderr.String())
	}
	if b := stderr.String(); !strings.Contains(b, "time") || !strings.Contains(b, "status") {
		t.Fatalf("config monitor key did not activate monitor mode (no table snapshot):\n%s", b)
	}
}

// F1 (RV-fix-B): the live header badge is the third surface that reads the
// guarded skip counter — the lowercase `· skipped N` badge in the MONITOR
// header. One undeletable recorded source under -del re-classifies every
// poll; every sampled frame must carry exactly `skipped 1`.
func TestMonitorUndeletableHitHeaderBadgeCountsOnce(t *testing.T) {
	r := newExitRun(t)
	watch := filepath.Join(r.dir, "watch")
	if err := os.Mkdir(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	stuck := filepath.Join(watch, "stuck.zip")
	writeHistoryZip(t, stuck, "Passwords.txt", "URL: https://stuck.example\nUSER: u\nPASS: p\n")
	// Record the fixture (-history, not just the path), then make the
	// watch un-writable: the first-sight purge fails every poll and the
	// unit stays unmarked (the inflation class the guard pins).
	if _, _, code := r.runSandboxed(t, "-history", "-history-path", filepath.Join(r.dir, "his.db"), stuck); code != 0 {
		t.Fatalf("record run exited %d", code)
	}
	if err := os.Chmod(watch, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(watch, 0o755) })

	cmd := exec.Command(r.bin, "-config", filepath.Join(r.dir, "empty.toml"), "-no-update-check",
		"-history-path", filepath.Join(r.dir, "his.db"), "-o", r.out+"/",
		"-monitor", "1s", "-del", "-debug", watch)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor", "TMPDIR="+r.dir)
	snapshot, drained := startSFLMonitorPTY(t, cmd, 100, 24)

	// Screen sampling (frame-diff round re-pin): the live frame may now emit
	// diff fragments, so the badge is read from the REPLAYED SCREEN after
	// each emitted frame (chunkScreens over the ptyScreenModel), never from a
	// full-frame byte regex.
	badge := regexp.MustCompile(`skipped (\d+)`)
	frames := func() []string { return chunkScreens(snapshot(), 100, 24) }
	ones := 0
	parked := 0
	var parkedAt time.Time
	for deadline := time.Now().Add(25 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		ones = 0
		for _, f := range frames() {
			for _, m := range badge.FindAllStringSubmatch(f, -1) {
				if m[1] != "1" {
					t.Fatalf("header skip badge inflated: skipped %s in frame:\n%s", m[1], f)
				}
				ones++
			}
		}
		// Teeth: only stop once the parked retries prove the unit
		// re-classified at least twice — badge frames sampled before
		// the first re-entry all legitimately show skipped 1.
		parked = 0
		matches, _ := filepath.Glob(filepath.Join(r.out, "sfl_monitor_debug_*.log"))
		if len(matches) == 1 {
			if b, err := os.ReadFile(matches[0]); err == nil {
				parked = strings.Count(string(b), "del: RETRY FAILED")
			}
		}
		if parked >= 2 {
			if parkedAt.IsZero() {
				parkedAt = time.Now()
			}
			// Also wait one render tick past the re-entries: badge
			// frames drawn before the first re-entry legitimately
			// show skipped 1, so the sample must include a frame
			// drawn after the counter could have grown.
			if ones >= 2 && time.Since(parkedAt) >= 800*time.Millisecond {
				break
			}
		}
	}
	if ones < 2 || parked < 2 || time.Since(parkedAt) < 800*time.Millisecond {
		t.Fatalf("did not sample the guard across parked re-entries: badge frames=%d parked retries=%d:\n%s", ones, parked, strings.Join(frames(), "\n---\n"))
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("PTY did not drain after Ctrl+C")
	}
	if err, ok := cmd.Wait().(*exec.ExitError); !ok || err.ExitCode() != 130 {
		t.Fatalf("expected exit 130, got %v", err)
	}
}
