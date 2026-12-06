package main

// Content-aware seen stamps (Fix A, owner round 2026-12-01): the session seen
// walk filter skips only a file whose size AND mtime both still match the
// stamp recorded at mark time — a same-path replacement (either delta)
// re-discovers and re-runs it in-session. Pins: replacement re-runs (RED at
// c48e803), unchanged file stays skipped, touch-only re-run is caught by the
// identity hit (no double export).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// seenUnitForTest stats path and builds the single-file unit the loop marks
// after a successful run (the mark records what the WALK observed).
func seenUnitForTest(t *testing.T, path string) monitorUnit {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	key, err := monitorKey(path)
	if err != nil {
		t.Fatal(err)
	}
	c := monitorCandidate{path: path, key: key, info: info}
	return monitorUnit{head: c, parts: []monitorCandidate{c}}
}

func requireCandidate(t *testing.T, cands []monitorCandidate, path string) {
	t.Helper()
	for _, c := range cands {
		if c.path == path {
			return
		}
	}
	t.Fatalf("path %s is not a candidate: %+v", path, cands)
}

func refuseCandidate(t *testing.T, cands []monitorCandidate, path string) {
	t.Helper()
	for _, c := range cands {
		if c.path == path {
			t.Fatalf("path %s must not be a candidate: %+v", path, cands)
		}
	}
}

// Pin 1 (was RED at base): a post-success replacement (new size + new mtime,
// same path) re-runs in-session.
func TestMonitorSeenStampReplacementReruns(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "ickis.zip")
	writeHistoryZip(t, f, "Passwords.txt", "URL: https://first.example\nUSER: u\nPASS: p\n")
	seen := map[string]monitorStamp{}
	monitorMarkSeen(seen, seenUnitForTest(t, f))
	writeHistoryZip(t, f, "Passwords.txt", "URL: https://second.example\nUSER: u\nPASS: "+strings.Repeat("q", 60)+"\n")
	cands, err := monitorCandidates(dir, false, seen, nil)
	if err != nil {
		t.Fatal(err)
	}
	requireCandidate(t, cands, f)
}

// Pin 2 (GREEN): an unchanged file (same size + same mtime) stays skipped.
func TestMonitorSeenStampUnchangedStaysSkipped(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "same.zip")
	writeHistoryZip(t, f, "Passwords.txt", "URL: https://same.example\nUSER: u\nPASS: p\n")
	seen := map[string]monitorStamp{}
	monitorMarkSeen(seen, seenUnitForTest(t, f))
	cands, err := monitorCandidates(dir, false, seen, nil)
	if err != nil {
		t.Fatal(err)
	}
	refuseCandidate(t, cands, f)
}

// Pin 3 (was RED at base): identical bytes at a NEW mtime (touch) re-run the
// walk — the {size, mtime} stamp does not match. The identity hit then makes
// the re-run cheap (history skip, no second export — e2e pin below).
func TestMonitorSeenStampMtimeOnlyReruns(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "touch.zip")
	writeHistoryZip(t, f, "Passwords.txt", "URL: https://touch.example\nUSER: u\nPASS: p\n")
	seen := map[string]monitorStamp{}
	monitorMarkSeen(seen, seenUnitForTest(t, f))
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(f, future, future); err != nil {
		t.Fatal(err)
	}
	cands, err := monitorCandidates(dir, false, seen, nil)
	if err != nil {
		t.Fatal(err)
	}
	requireCandidate(t, cands, f)
}

// Pin 4: a VolumeSet sibling that was ABSENT at mark time keeps the old
// blanket mark (wildcard sentinel) — when it arrives later it stays hidden
// and can never be approved as a lone part (head seen/filtered).
func TestMonitorSeenStampAbsentSiblingStaysHidden(t *testing.T) {
	dir := t.TempDir()
	parts := writeSplitZip(t, dir, "set.zip", "Passwords.txt", "URL: https://set.example\nUSER: u\nPASS: p\n", 2)
	seen := map[string]monitorStamp{}
	monitorMarkSeen(seen, seenUnitForTest(t, parts[0])) // mark the head alone
	cands, err := monitorCandidates(dir, false, seen, nil)
	if err != nil {
		t.Fatal(err)
	}
	refuseCandidate(t, cands, parts[0])
	refuseCandidate(t, cands, parts[1])
}

// E2E (was RED at base): a same-path replacement with new content and size
// after a successful run is discovered and re-run by the live loop, in-session.
func TestMonitorReplacedSamePathRerunsInSession(t *testing.T) {
	newMonitorLoopHarness(t)
	watched := t.TempDir()
	source := filepath.Join(watched, "replaced.zip")
	writeHistoryZip(t, source, "Passwords.txt", "URL: https://first.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	replaced := false
	_, log := monitorHistorySession(t, cfg, func(log string) bool {
		if strings.Count(log, "run: end "+source) >= 2 {
			return true
		}
		// Replace only after the mark landed: first run's end plus one
		// full later sweep (the file skipped as seen).
		if !replaced &&
			strings.Count(log, "run: end "+source) >= 1 &&
			strings.Count(log, "sweep: ") >= 2 {
			replaced = true
			writeHistoryZip(t, source, "Passwords.txt", "URL: https://second.example\nUSER: u\nPASS: "+strings.Repeat("q", 60)+"\n")
			future := time.Now().Add(5 * time.Second)
			if err := os.Chtimes(source, future, future); err != nil {
				t.Error(err)
			}
		}
		return false
	})
	if got := strings.Count(log, "run: start "+source); got < 2 {
		t.Errorf("same-path replacement must re-run in-session: runs=%d:\n%s", got, log)
	}
}

// E2E (was RED at base): a touch-only re-run (same bytes, new mtime) must not
// double-export: the stamp re-discovers it, the identity hit skips it.
func TestMonitorTouchedSamePathSkipsOnHistoryHit(t *testing.T) {
	newMonitorLoopHarness(t)
	watched := t.TempDir()
	source := filepath.Join(watched, "touch.zip")
	writeHistoryZip(t, source, "Passwords.txt", "URL: https://touch.example\nUSER: u\nPASS: p\n")
	cfg := monitorTestConfig(t, watched)
	touched := false
	stderr, log := monitorHistorySession(t, cfg, func(log string) bool {
		if strings.Count(log, "skip: "+source+" (history hit)") >= 1 &&
			strings.Count(log, "run: end "+source) >= 1 {
			return true
		}
		if !touched &&
			strings.Count(log, "run: end "+source) >= 1 &&
			strings.Count(log, "sweep: ") >= 2 {
			touched = true
			future := time.Now().Add(5 * time.Second)
			if err := os.Chtimes(source, future, future); err != nil {
				t.Error(err)
			}
		}
		return false
	})
	if got := strings.Count(log, "run: start "+source); got != 1 {
		t.Errorf("a touch-only re-run must be skipped by identity, not re-run: runs=%d:\n%s", got, log)
	}
	if got := strings.Count(log, "skip: "+source+" (history hit)"); got != 1 {
		t.Errorf("want exactly one post-touch history-hit skip:\n%s", log)
	}
	if got := countOutputs(cfg.OutputDir); got != 1 {
		t.Errorf("outputs=%d, want 1 (no double export):\n%s", got, stderr)
	}
}
