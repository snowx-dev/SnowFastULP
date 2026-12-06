package main

// Verdict M01 (frontier-five round, 2026-11-30): a coalesced mixed batch
// classifies success RUN-wide (pipeline AllRejected = zero accepted AND
// positive rejects for the whole run), so an all-rejected member inside a
// batch with one accepted member gets history-recorded (no per-source parse
// outcome reaches commitHistory) and, under -del, removed by the monitor's
// clean-member arm. RED shape: the all-reject member must SURVIVE a mixed
// batch and must NOT be recorded — per-source evidence retention. The
// per-file monitor path already pins this for all-reject runs
// (nothing_parsed_del_e2e_test.go); only the mixed batch is at issue.
//
// POLICY NOTE (owner menu): per-source retention was the recommended shape
// until the owner DECIDED it verbatim 2026-11-30 — the MIDDLE PATH: a
// mixed batch records an all-reject member as rejected-seen (not completed)
// and retains the file; destructive approval is granted only to members
// with actual accepted output. This test now pins that decision.
// The whole-batch all-reject run's exit-4 contract is unchanged
// (nothing_parsed_del_e2e_test.go).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
)

func TestVerdictM01_MixedBatchRejectedMemberKept(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMonitorFixture(t, watch, "a.txt")
	// All lines reject: the per-file path's own all-reject fixture content.
	rej := writeHistoryInput(t, watch, "bad.txt", "invalid one\ninvalid two\n")

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-del", "-debug")
	// The accepted member runs clean and deletes — the batch therefore
	// classified success and reached the clean-member deletion arm.
	waitDebugLog(t, dir, "del: removed "+filepath.Join(watch, "a.txt"), 30*time.Second)
	// The all-reject member must survive its batch (per-source retention).
	waitStays(t, rej, 4*time.Second)
	time.Sleep(500 * time.Millisecond)
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
	dbg, err := os.ReadFile(findSessionDebugLog(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(dbg), "del: removed "+rej) {
		t.Fatalf("mixed batch deleted the all-reject member under -del:\n%s", dbg)
	}

	// The rejected member's identity must not be recorded as completed:
	// a one-shot run over the same history DB must still try it (exit 4),
	// not skip it.
	if _, stderr, code := runMonitorOnce(t, dir, "-history", rej); code != exitcode.NothingUsable {
		t.Fatalf("one-shot all-reject rerun exited %d, want %d (recorded by the batch?)\nstderr:\n%s",
			code, exitcode.NothingUsable, stderr)
	} else if strings.Contains(stderr, "already completed") {
		t.Fatalf("mixed batch recorded the all-reject member as completed:\n%s", stderr)
	}
}
