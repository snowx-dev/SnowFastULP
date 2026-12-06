//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// qa-bench item 119 row 1: sfl's fail-open arm. A corrupt history database
// must NOT hard-fail the run (RED at base: "open history: ..." exit 1): the
// run completes, warns one line, and records the history-disabled row in the
// issues file (kind/path/detail schema, shared with sfu).
func TestHistoryFailOpenE2E_SFLCorruptDBCompletesRun(t *testing.T) {
	bin := buildSFLSub(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "in")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "All Passwords.txt"),
		[]byte("URL: https://example.com/login\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "corrupt.sqlite3")
	if err := os.WriteFile(db, []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	// N1 (final review): the fail-open path must leave the database file
	// byte-identical with no -wal/-shm sidecars — same invariant the sfu
	// walks pin (A2). md5 read before, compared after the run.
	before, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(bin, "-no-tui", "-no-update-check", "-history", "-history-path", db, "-o", out, input)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"HOME="+filepath.Join(dir, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
	)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("fail-open run must complete, got: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String()+stderr.String(), "history disabled") {
		t.Fatalf("run did not warn about disabled history:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	// The issue row lands in the durable issues file with the shared schema.
	matches, _ := filepath.Glob(filepath.Join(out, "sfl-issues-*.log"))
	if len(matches) == 0 {
		t.Fatal("no issues file written")
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "history-disabled\t") {
			found = true
			if !strings.Contains(line, "not a database") {
				t.Fatalf("history-disabled row missing the open error as detail: %q", line)
			}
		}
	}
	if !found {
		t.Fatalf("no history-disabled row in the issues file:\n%s", raw)
	}
	after, err := os.ReadFile(db)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("corrupt database was modified by the failed-open run")
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(db + suffix); err == nil {
			t.Fatalf("history sidecar %s appeared during the failed-open run", suffix)
		}
	}
}
