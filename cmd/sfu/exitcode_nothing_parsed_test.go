package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/tuistat"
)

// TestBinaryExitCodeNothingParsed: a run that reads lines but parses none
// exits 4 (nothing usable per internal/exitcode) with an honest title.
func TestBinaryExitCodeNothingParsed(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "sfu")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build sfu: %v: %s", err, out)
	}
	dir := t.TempDir()
	input := filepath.Join(dir, "garbage.txt")
	if err := os.WriteFile(input, []byte("not a credential\nalso not\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-config", filepath.Join(dir, "empty.toml"),
		// space form now works too (D1 fix); the = form keeps this test
		// independent of splitter behavior.
		"-no-tui", "-no-update-check", "-json="+filepath.Join(dir, "stats.jsonl"),
		"-o", filepath.Join(dir, "out")+string(filepath.Separator), input)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"HOME="+filepath.Join(dir, "home"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_CACHE_HOME="+filepath.Join(dir, "cache"),
		"TMPDIR="+filepath.Join(dir, "tmp"),
	)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("run sfu: %v\n%s", err, out)
	}
	if code != exitcode.NothingUsable {
		t.Fatalf("nothing-parsed exit = %d, want %d\n%s", code, exitcode.NothingUsable, out)
	}
	if !strings.Contains(string(out), "NOTHING PARSED") {
		t.Fatalf("summary title must admit nothing parsed:\n%s", out)
	}
	// The NDJSON terminal error event carries the exit code additively.
	stream, err := os.ReadFile(filepath.Join(dir, "stats.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var sawError, sawSummary bool
	for _, line := range strings.Split(strings.TrimSpace(string(stream)), "\n") {
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("bad NDJSON line %q: %v", line, err)
		}
		switch ev["event"] {
		case "error":
			sawError = true
			if ev["code"] != float64(exitcode.NothingUsable) {
				t.Fatalf("terminal code = %v, want %d", ev["code"], exitcode.NothingUsable)
			}
		case "summary":
			sawSummary = true
			if _, has := ev["code"]; has {
				t.Fatalf("summary event must not carry a code: %v", ev)
			}
		}
	}
	if !sawError || !sawSummary {
		t.Fatalf("stream missing error terminal and/or summary:\n%s", stream)
	}
}

func TestIndexedLibraryAllRejectAndDuplicateControl(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	lib := filepath.Join(dir, "library")
	const seedLine = "https://seed.example:user:pass\n"
	seed := writeHistoryInput(t, dir, "seed.txt", seedLine)
	runSFUE2E(t, bin, dir, seed, "-od", lib, "-workers", "1", "-dedup", "1")
	seedFiles := regularFiles(t, lib)
	idxDir := filepath.Join(lib, "sfu_dedup_idx")
	seedIndexes := regularFiles(t, idxDir)
	if len(seedIndexes) != 1 {
		t.Fatalf("expected exactly one inline dedup sidecar, got %v", seedIndexes)
	}

	for _, tc := range []struct {
		name, input, terminalEvent, errorMessage, footer string
		code                                             int
		accepted, rejected, keysLoaded                   int64
	}{
		{name: "all-reject", input: "invalid one\ninvalid two\n", terminalEvent: tuistat.EventError,
			errorMessage: "no line parsed: every read line was rejected", footer: "no lines exit=4 wall=",
			code: exitcode.NothingUsable, rejected: 2},
		{name: "all-library-duplicates", input: seedLine, terminalEvent: tuistat.EventDone,
			footer: "ok wall=", code: exitcode.Clean, accepted: 1, keysLoaded: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			input := writeHistoryInput(t, work, "input.txt", tc.input)
			jsonl := filepath.Join(work, "stats.jsonl")
			cmd := sfuE2ECommand(t, bin, work, input, "-od", lib, "-workers", "1", "-dedup", "1",
				"-debug", "-json="+jsonl)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code {
				t.Fatalf("want exit %d, got %v:\n%s", tc.code, err, out)
			}

			logs, err := filepath.Glob(filepath.Join(work, "sfu-debug-*.log"))
			if err != nil || len(logs) != 1 {
				t.Fatalf("want one per-run debug log: %v, %v", logs, err)
			}
			rawLog, err := os.ReadFile(logs[0])
			if err != nil {
				t.Fatal(err)
			}
			log := string(rawLog)
			if !strings.Contains(log, "useFastPath: false") || !strings.Contains(log, "PHASE shard END") ||
				!strings.Contains(log, "[od] scan done: archives=1 fresh=1 regen=0 skipped=0 sidecars=1 keys=1") {
				t.Fatalf("fixture did not shard against one already-indexed library key:\n%s", log)
			}
			if got := strings.Contains(log, "PHASE dedup"); got != (tc.keysLoaded > 0) {
				t.Errorf("dedup phase present = %t, want %t", got, tc.keysLoaded > 0)
			}
			_, footer, _ := strings.Cut(log, "--- Completion ---\n")
			if !strings.HasPrefix(footer, tc.footer) || tc.code == exitcode.NothingUsable && strings.Contains(footer, "outputPaths:") {
				t.Errorf("want completion beginning %q (no output path on exit 4), got:\n%s", tc.footer, footer)
			}

			rawJSON, err := os.ReadFile(jsonl)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(rawJSON)), "\n")
			if len(lines) < 3 {
				t.Fatalf("missing start, terminal, or summary event: %s", rawJSON)
			}
			var terminal, summary tuistat.Snapshot
			if err := json.Unmarshal([]byte(lines[len(lines)-2]), &terminal); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(lines[len(lines)-1]), &summary); err != nil {
				t.Fatal(err)
			}
			if terminal.Event != tc.terminalEvent || terminal.Error != tc.errorMessage || terminal.Code != tc.code {
				t.Errorf("unexpected terminal event: %s", rawJSON)
			}
			if tc.code == exitcode.NothingUsable && terminal.Phase == tuistat.PhaseDone {
				t.Errorf("all-reject error advertised a done phase: %s", rawJSON)
			}
			var keysLoaded int64
			if terminal.Library != nil {
				keysLoaded = terminal.Library.KeysLoaded
			}
			if keysLoaded != tc.keysLoaded {
				t.Errorf("matching keys loaded = %d, want %d", keysLoaded, tc.keysLoaded)
			}
			if summary.Summary == nil {
				t.Fatalf("missing summary: %s", rawJSON)
			}
			if l := summary.Summary.Lines; l == nil || l.Accepted != tc.accepted || l.Rejected != tc.rejected || l.InLibrary != tc.accepted || l.Unique != 0 {
				t.Errorf("wrong final line counters: %+v", l)
			}
			if terminal.Output != nil || summary.Summary.Output != nil || !slices.Equal(regularFiles(t, lib), seedFiles) || !slices.Equal(regularFiles(t, idxDir), seedIndexes) {
				t.Errorf("zero-unique run published output: %s", rawJSON)
			}
		})
	}
}
