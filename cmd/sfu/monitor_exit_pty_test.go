//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Item 83 pin (supersedes the P3 band-survival contract): after close the
// visible pane must show ONLY the exit summary — the teardown's post-leave
// ED2 clears the restored primary's visible pane, so the seeded shell lines
// are wiped from it (scrollback keeps them). Sentinels are seeded INSIDE
// the pane — below the DECSC row (row 18) — so the pin proves the clear
// covers the whole visible pane, not just the rows the restore cursor
// touched. The bottom-row CUP anchor itself is unchanged: COMPLETE must be
// present and exit stays 130.
// RED on a plain revert of the post-leave ED2 (sentinels remain visible).
//
// seed() couples block position and cursor (it always leaves the cursor one
// row BELOW the block, i.e. on the DECSC row), so seeding a band below the
// restore row needs a bypass: seed at the bottom, then poke the cursor back
// UP to row 18 before the binary's first draw takes the DECSC there.
//
// Measured exit-output length L = 17 rows (final snapshot 5 + interrupt
// prose 3 + session summary 9, blank separators included). Constraints:
//   - pre-fix RED needs L > 24 − 18 = 6 (prose reaches the band) ✓
//   - post-fix GREEN needs topmost sentinel row ≥ L−1 = 16: band at 20-22 ✓
//   - existing pin TestMonitorExitSummaryDoesNotOverlapPriorLines (band
//     18-20) stays valid: its bound is L ≤ 19, measured 17 ✓
func TestMonitorExitProseSurvivesBandBelowRestoreRow(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")

	// The pty's stderr carries the frame; master output feeds the model.
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|os.O_CREATE, 0)
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	defer master.Close()
	n, err := unix.IoctlGetUint32(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("TIOCGPTN: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("TIOCSPTLCK: %v", err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open slave pty: %v", err)
	}
	defer slave.Close()
	ws := unix.Winsize{Row: 24, Col: 80}
	if err := unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &ws); err != nil {
		t.Fatalf("winsize: %v", err)
	}

	term := newMiniTerm(80, 24)
	sentinels := []string{"BAND-SENTINEL-ONE", "BAND-SENTINEL-TWO", "BAND-SENTINEL-THREE"}
	term.seed(22, sentinels) // rows 20-22; cursor lands on 23
	term.mu.Lock()
	term.row, term.col = 18, 0 // seed()-bypass: restore row ABOVE the band
	term.mu.Unlock()

	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(buildSFUE2E(t), "-config", cfgPath, "-no-update-check",
		"-history-path", filepath.Join(dir, "hist.db"),
		"-monitor", "1s", watch)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.Env = append(os.Environ(),
		"TERM=xterm-256color", "LINES=24", "COLUMNS=80",
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "cfg"))
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})

	replies := map[string]string{
		"\x1b]11;?\x1b\\": "\x1b]11;rgb:2b2b/2b2b/2b2b\x1b\\\x1b[1;1R",
		"\x1b[6n":         "\x1b[1;1R",
	}
	replied := map[string]bool{}
	var replyMu sync.Mutex
	go func() {
		chunk := make([]byte, 4096)
		for {
			n, err := master.Read(chunk)
			if n > 0 {
				s := string(chunk[:n])
				replyMu.Lock()
				for probe, reply := range replies {
					if !replied[probe] && strings.Contains(s, probe) {
						_, _ = master.Write([]byte(reply))
						replied[probe] = true
					}
				}
				replyMu.Unlock()
				term.feed(s)
			}
			if err != nil {
				return
			}
		}
	}()

	deadline := time.Now().Add(40 * time.Second)
	var foundAt time.Time
	for {
		if strings.Contains(term.screen(), "DONE") {
			if foundAt.IsZero() {
				foundAt = time.Now()
			}
			if time.Since(foundAt) >= 1500*time.Millisecond {
				break
			}
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
			t.Fatalf("timed out waiting for the DONE row:\n%s", term.screen())
		}
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal: %v", err)
	}
	code := -1
	exit := make(chan int, 1)
	go func() {
		err := cmd.Wait()
		if ee, ok := err.(*exec.ExitError); ok {
			exit <- ee.ExitCode()
		} else {
			exit <- 0
		}
	}()
	select {
	case code = <-exit:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("monitor did not exit after SIGINT:\n%s", term.screen())
	}
	// Let the reader goroutine drain the last bytes into the model.
	time.Sleep(500 * time.Millisecond)
	_ = master.Close()
	if code != 130 {
		t.Fatalf("exit = %d, want 130\nfinal screen:\n%s", code, term.screen())
	}
	final := term.screen()
	if !strings.Contains(final, "COMPLETE") {
		t.Fatalf("exit summary missing from the final screen:\n%s", final)
	}
	// Item 83 (owner: NO post-exit residue, supersedes the band-survival
	// contract): the teardown's post-leave ED2 clears the restored primary's
	// visible pane — including the band BELOW the restore row seeded here —
	// so post-exit the pane shows ONLY the summary. Seeding below the
	// restore row keeps proving the clear covers the whole pane, not just
	// the rows the restore cursor touched.
	for _, s := range sentinels {
		if strings.Contains(final, s) {
			t.Fatalf("sentinel %q still visible after exit — the post-leave primary clear is missing:\n%s", s, final)
		}
	}
}
