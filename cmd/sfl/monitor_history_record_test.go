package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

// The observer reads the flushed session log, not the stderr capture. It
// advances fixtures only after the poll under test actually completed.
func monitorHistorySession(t *testing.T, cfg runConfig, stop func(string) bool) (stderr, log string) {
	t.Helper()
	h := newMonitorLoopHarness(t)
	cfg.Debug = true
	readLog := func() string {
		paths, _ := filepath.Glob(filepath.Join(logDir(cfg), "sfl_monitor_debug_*.log"))
		if len(paths) != 1 {
			return ""
		}
		data, _ := os.ReadFile(paths[0])
		return string(data)
	}
	var loopErr error
	observed := make(chan bool, 1)
	stderr = captureMonitorStderr(t, func() {
		go func() {
			ok := waitUntil(3*time.Second, func() bool { return stop(readLog()) })
			h.forced.Store(true)
			observed <- ok
		}()
		loopErr = runMonitor(cfg, 40*time.Millisecond)
	})
	ok := <-observed
	if loopErr != nil {
		t.Fatalf("monitor: %v", loopErr)
	}
	<-h.exitCod
	log = readLog()
	if !ok {
		t.Errorf("monitor did not reach the expected poll:\n%s", log)
	}
	return stderr, log
}

func monitorHistoryCandidate(t *testing.T, path string) history.Identity {
	t.Helper()
	candidate, err := history.FingerprintFile(context.Background(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return candidate.ID
}

func monitorTestPasswordHash(db string, id history.Identity) ([]byte, error) {
	store, err := sql.Open("sqlite", db)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	var got []byte
	err = store.QueryRow(`SELECT pw_hash FROM history_entries WHERE digest=unhex(?) AND size_bytes=?`,
		fmt.Sprintf("%016x", id.Hash), id.Size).Scan(&got)
	return got, err
}

// Records-then-skips, FAILED shape (zero-yield hard failure: the 2026-11-29
// UX lock never clears storage/zero-yield classes). The unit keeps its file
// on the recording poll. Superseded 2026-11-30 (owner, verdict round rec 1):
// a FAILED run's record carries no processed-OK bit, so the NEXT poll's hit
// classification is SEEN-ONLY under -del — the file survives, is marked
// seen, and is never re-ingested. The clean shape (records + deletes SAME
// poll, its own processed-OK bit) has its own pin below.
func assertMonitorRecordThenSkip(t *testing.T, cfg runConfig, source string, outputs int) {
	t.Helper()
	id := monitorHistoryCandidate(t, source)
	cfg.DeleteSources = true
	stderr, log := monitorHistorySession(t, cfg, func(log string) bool {
		return strings.Contains(log, "skip: "+source+" (history hit)") || strings.Count(log, "run: end ") >= 2
	})
	assertHistoryHit(t, cfg.HistoryPath, id, true)
	if err := checkMonitorPolls(log, source, 1); err != nil {
		t.Error(err)
	}
	if notice := "recorded " + source + " (skips on later polls)"; strings.Count(stderr, notice) != 1 {
		t.Errorf("want one record notice %q:\n%s", notice, stderr)
	}
	if !strings.Contains(stderr, "FAILED") || strings.Contains(stderr, "DONE") {
		t.Errorf("want a FAILED recording row, no DONE row:\n%s", stderr)
	}
	// Seen-only (rec 1, 2026-11-30 owner): a FAILED run's record has no
	// processed-OK bit, so the hit NEVER authorizes deletion — the file
	// survives the skip poll. The clean shape (processed-OK bit) is the
	// deletable exception; password-tagged conditional hits stay kept too.
	if _, err := os.Stat(source); err != nil {
		t.Errorf("a FAILED run's history hit must not be deleted under -del: %v", err)
	}
	if got := countOutputs(cfg.OutputDir); got != outputs {
		t.Errorf("outputs=%d, want %d", got, outputs)
	}
}

// A data-bearing parse-issue unit is CLEAN under the 2026-11-29 UX lock
// ("if data came in it's good"): runErr == nil → the monitor's clean arm.
// With -del it records and deletes the SAME POLL — the first-sight purge
// only ever removed it a poll later, and the reclassification removes that
// latency. Every failure surface must be absent: no fail: debug line, no
// -monitor: diagnostic, no record notice (the same-poll delete consumed it),
// and the row renders a DONE stats cell (U:1 R:1).
func TestMonitorParseIssueDataUnitRecordsAndDeletesClean(t *testing.T) {
	watched := t.TempDir()
	source := filepath.Join(watched, "mixed.zip")
	writeHistoryZip(t, source, "Passwords.txt", "URL: clean.example\nUSER: user\nPASS: pw\n\n"+
		"URL: bad.example\nUSER: user\nPASS: "+strings.Repeat("p", 65)+"\n")
	id := monitorHistoryCandidate(t, source)
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	stderr, log := monitorHistorySession(t, cfg, func(log string) bool {
		return strings.Contains(log, "del: unit "+source+": 1 path(s) removed")
	})
	assertHistoryHit(t, cfg.HistoryPath, id, true)
	if got := strings.Count(log, "run: start "+source); got != 1 {
		t.Errorf("want exactly one run:\n%s", log)
	}
	if strings.Contains(log, "skip: "+source+" (history hit)") {
		t.Errorf("same-poll deleted unit must not return as a history skip:\n%s", log)
	}
	if strings.Contains(log, "fail: "+source) ||
		strings.Contains(stderr, "sfl: -monitor: "+source) {
		t.Errorf("clean parse-issue unit must not log failure surfaces:\n%s\n%s", log, stderr)
	}
	if strings.Count(stderr, "recorded "+source) != 0 {
		t.Errorf("same-poll delete must suppress the record notice:\n%s", stderr)
	}
	if strings.Contains(stderr, "FAILED") || !strings.Contains(stderr, "DONE") {
		t.Errorf("want a DONE stats row, no FAILED row:\n%s", stderr)
	}
	if !strings.Contains(stderr, "U:1") || !strings.Contains(stderr, "R:1") {
		t.Errorf("DONE row must show the ingested U and rejected R cells:\n%s", stderr)
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Errorf("recorded clean unit must delete same poll under -del (err=%v)", err)
	}
	if got := countOutputs(cfg.OutputDir); got != 1 {
		t.Errorf("outputs=%d, want 1", got)
	}
}

func checkMonitorPolls(log, source string, want int) error {
	start, skip := "run: start "+source, "skip: "+source+" (history hit)"
	var events []string
	for _, line := range strings.Split(log, "\n") {
		switch {
		case strings.HasSuffix(line, start):
			events = append(events, "run")
		case strings.HasSuffix(line, skip):
			events = append(events, "skip")
		}
	}
	if len(events) == 0 || events[0] != "run" {
		return fmt.Errorf("want the first event to be a run:\n%s", log)
	}
	// Since the seen-map poison fix (2026-12-01 audit fix 3a) an on-disk
	// history hit is NOT marked seen: it re-classifies and skips EVERY
	// poll while the file stays. Pin the run count and the run-after-skip
	// shape, not the skip multiplicity.
	runs, prev := 0, ""
	for _, e := range events {
		if e == "run" {
			if prev == "run" {
				return fmt.Errorf("a rerun without an intervening skip:\n%s", log)
			}
			runs++
		}
		prev = e
	}
	if runs != want {
		return fmt.Errorf("want %d recording poll(s), got %d:\n%s", want, runs, log)
	}
	return nil
}

func TestMonitorPasswordHashEvictsOnChange(t *testing.T) {
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	first, second := []byte("wrong-a\n"), []byte("wrong-b\n")
	if err := os.WriteFile(cfg.Password, first, 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(watched, "locked.zip")
	writeEncryptedRunZip(t, source, "fixture-password", "Passwords.txt", "URL: locked.example\nUSER: u\nPASS: p\n")
	id := monitorHistoryCandidate(t, source)
	var step int
	var stepErr error
	stderr, log := monitorHistorySession(t, cfg, func(log string) bool {
		skips := strings.Count(log, "skip: "+source+" (history hit)")
		if skips == step && strings.Count(log, "run: end ") <= step+1 {
			return false // allow the next poll to skip before changing the file
		}
		if skips != step+1 {
			stepErr = fmt.Errorf("password poll %d: a password miss reran without a history skip", step+1)
			return true
		}
		want := sha256.Sum256(first)
		if step == 1 {
			want = sha256.Sum256(second)
		}
		got, err := monitorTestPasswordHash(cfg.HistoryPath, id)
		if err != nil || !bytes.Equal(got, want[:]) {
			stepErr = fmt.Errorf("password poll %d: stored hash=%x want %x, err=%v", step+1, got, want, err)
			return true
		}
		step++
		if step == 2 {
			return true
		}
		stepErr = os.WriteFile(cfg.Password, second, 0o600)
		return stepErr != nil
	})
	if stepErr != nil {
		t.Error(stepErr)
	}
	if err := checkMonitorPolls(log, source, 2); err != nil {
		t.Error(err)
	}
	if !regexp.MustCompile(`FAILED [0-9:]+ +password\?`).MatchString(stderr) {
		t.Errorf("want typed password-miss reason in table:\n%s", stderr)
	}
	if notice := "recorded " + source + " (retries when the password file changes)"; strings.Count(stderr, notice) != 2 {
		t.Errorf("want two password record notices %q:\n%s", notice, stderr)
	}
	if _, err := os.Stat(source); err != nil {
		t.Errorf("failed source did not survive -del: %v", err)
	}
}

func TestMonitorPasswordHashHealsAndDeletes(t *testing.T) {
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.DeleteSources = true
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	if err := os.WriteFile(cfg.Password, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(watched, "heals.zip")
	writeEncryptedRunZip(t, source, "fixture-password", "Passwords.txt", "URL: heals.example\nUSER: u\nPASS: p\n")
	id := monitorHistoryCandidate(t, source)
	var changed bool
	var changeErr error
	_, log := monitorHistorySession(t, cfg, func(log string) bool {
		if !changed && strings.Contains(log, "skip: "+source+" (history hit)") {
			changeErr = os.WriteFile(cfg.Password, []byte("fixture-password\n"), 0o600)
			changed = true
		}
		return changeErr != nil || strings.Contains(log, "del: removed "+source) || strings.Count(log, "run: end ") >= 3
	})
	if changeErr != nil {
		t.Fatal(changeErr)
	}
	if !changed || strings.Count(log, "run: start "+source) != 2 || !strings.Contains(log, "del: removed "+source) {
		t.Errorf("want miss, skip, then clean run with deletion:\n%s", log)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("healed source was not deleted: %v", err)
	}
	if got, err := monitorTestPasswordHash(cfg.HistoryPath, id); err != nil || got != nil {
		t.Errorf("healed archive should record NULL password hash: got=%x err=%v", got, err)
	}
}

func TestMonitorPasswordHashEvictsWhenFileDisappears(t *testing.T) {
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	if err := os.WriteFile(cfg.Password, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(watched, "locked.zip")
	writeEncryptedRunZip(t, source, "fixture-password", "Passwords.txt", "URL: locked.example\nUSER: u\nPASS: p\n")
	id := monitorHistoryCandidate(t, source)
	var removed bool
	var removeErr error
	var skipped bool
	_, log := monitorHistorySession(t, cfg, func(log string) bool {
		skips := strings.Count(log, "skip: "+source+" (history hit)")
		if !removed && skips == 1 {
			removeErr = os.Remove(cfg.Password)
			removed = true
		}
		if removed && skips >= 2 {
			skipped = true
		}
		return skipped || removeErr != nil || strings.Count(log, "run: end ") >= 3
	})
	if removeErr != nil {
		t.Fatal(removeErr)
	}
	// Removal semantics (2026-12-01 audit compose): with the file gone,
	// the documented file-or-literal syntax reads the path as a LITERAL
	// password — the pin mismatch re-runs the unit ONCE (settle), the
	// record re-pins to the path-literal hash, and the next poll matches
	// (conditional hit). The pin still works: a restored password file
	// re-opens the entry through the hash mismatch.
	if err := checkMonitorPolls(log, source, 2); err != nil {
		t.Error(err)
	}
	want := sha256.Sum256([]byte(cfg.Password)) // removed path read as a literal
	if got, err := monitorTestPasswordHash(cfg.HistoryPath, id); err != nil || !bytes.Equal(got, want[:]) {
		t.Errorf("settle must re-pin to the path-as-literal hash: got=%x want=%x err=%v", got, want[:], err)
	}
}

// Harmonized 2026-12-05: one-shot -history shares the monitor's password-pin
// override — a completed entry pinned to a DIFFERENT password-file hash
// re-opens as pending and retries; the same-hash and nil-pin siblings stay
// skipped. A successful retry clears the pin (heal), and the next run skips
// everything again.
func TestHistoryOneShotPasswordHashIsPerSourceAndReopensOnChange(t *testing.T) {
	input := t.TempDir()
	locked, clean := filepath.Join(input, "locked.zip"), filepath.Join(input, "clean.zip")
	writeEncryptedRunZip(t, locked, "fixture-password", "Passwords.txt", "URL: locked.example\nUSER: u\nPASS: p\n")
	writeHistoryZip(t, clean, "Passwords.txt", "URL: clean.example\nUSER: u\nPASS: p\n")
	dir := t.TempDir()
	cfg := historyRunConfig(input, filepath.Join(dir, "out"), filepath.Join(dir, "history.sqlite3"))
	cfg.Password = filepath.Join(dir, "candidates.txt")
	wrong := []byte("wrong\n")
	if err := os.WriteFile(cfg.Password, wrong, 0o600); err != nil {
		t.Fatal(err)
	}
	var outcome *runOutcome
	if err := run(cfg); !errors.As(err, &outcome) || outcome.code != exitcodePartial {
		t.Fatalf("mixed one-shot run: %v, want partial", err)
	}
	want := sha256.Sum256(wrong)
	lockedID := monitorHistoryCandidate(t, locked)
	if got, err := monitorTestPasswordHash(cfg.HistoryPath, lockedID); err != nil || !bytes.Equal(got, want[:]) {
		t.Errorf("one-shot miss hash=%x want=%x err=%v", got, want, err)
	}
	if got, err := monitorTestPasswordHash(cfg.HistoryPath, monitorHistoryCandidate(t, clean)); err != nil || got != nil {
		t.Errorf("clean sibling hash=%x want NULL, err=%v", got, err)
	}
	if err := os.WriteFile(cfg.Password, []byte("fixture-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The pin mismatch re-opens ONLY the locked archive: it retries with the
	// corrected password list and succeeds; the clean sibling (nil pin)
	// stays a hit. Success clears the pin (heal), so the next run skips both.
	var runErr error
	stderr := captureMonitorStderr(t, func() { runErr = run(cfg) })
	if runErr != nil || strings.Contains(stderr, "history: 2 sources already completed") {
		t.Errorf("pin mismatch must re-open the locked archive: err=%v stderr=%s", runErr, stderr)
	}
	if got, err := monitorTestPasswordHash(cfg.HistoryPath, lockedID); err != nil || got != nil {
		t.Errorf("healed archive should record NULL password hash: got=%x err=%v", got, err)
	}
	if got, err := monitorTestPasswordHash(cfg.HistoryPath, monitorHistoryCandidate(t, clean)); err != nil || got != nil {
		t.Errorf("clean sibling hash=%x want NULL, err=%v", got, err)
	}
	var runErr3 error
	stderr3 := captureMonitorStderr(t, func() { runErr3 = run(cfg) })
	if runErr3 != nil || !strings.Contains(stderr3, "history: 2 sources already completed") {
		t.Errorf("post-heal rerun must skip both: err=%v stderr=%s", runErr3, stderr3)
	}
}
