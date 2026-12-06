package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// the monitor's delete twin: a shared .zst candidate is never -del'd
// (deleteMonitorUnit keeps it, unmarked, before any history machinery).
func TestDeleteMonitorUnitKeepsZst(t *testing.T) {
	dir := t.TempDir()
	zstPath := filepath.Join(dir, "friend_library.zst")
	if err := os.WriteFile(zstPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "dbg.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dbg := ulpengine.NewDebugLogFile(f)
	c := monCandidate{path: zstPath}
	deleted, err := deleteMonitorUnit(t.Context(), dbg, filepath.Join(dir, "h"), false, c, runResult{})
	if err != nil {
		t.Fatalf("zst delete must not error: %v", err)
	}
	if deleted {
		t.Fatal("deleteMonitorUnit must keep the shared .zst")
	}
	if _, statErr := os.Stat(zstPath); statErr != nil {
		t.Fatal("the shared .zst must still exist")
	}
}

// resolveSharedZst precedence table (pinned): config false BEATS the pro
// param (kill switch, with the one-line notice); config true enables
// persistently; absent = default off with the pro param enabling per run.
// The notice goes to stderr — captured via the shared captureStderr helper
// (tui_lifecycle_test.go) so the test stays silent.
func boolPtr(b bool) *bool { return &b }

func TestResolveSharedZstPrecedenceTable(t *testing.T) {
	cases := []struct {
		cfg   *bool
		param bool
		want  bool
	}{
		{nil, false, false},            // absent + no param = off (default)
		{nil, true, true},              // absent + pro param = on for this run
		{boolPtr(false), false, false}, // false = off
		{boolPtr(false), true, false},  // false BEATS the pro param
		{boolPtr(true), true, true},    // true + param = on
		{boolPtr(true), false, true},   // true alone = persistently on
	}
	for i, c := range cases {
		notice := captureStderr(t, func() {
			if got := resolveSharedZst(c.cfg, c.param); got != c.want {
				t.Errorf("cell %d: resolveSharedZst(%v, %v) = %v, want %v", i, c.cfg, c.param, got, c.want)
			}
		})
		onlyKill := c.cfg != nil && !*c.cfg && c.param
		if onlyKill && notice == "" {
			t.Errorf("cell %d: kill switch over an explicit pro param must emit the notice", i)
		}
		if !onlyKill && notice != "" {
			t.Errorf("cell %d: unexpected stderr notice %q", i, notice)
		}
	}
}

// the IsZstRefusal counter fold (pinned; final-reviewer truncation finding):
// the never-fully-read refusal classes (corrupt zstd reader, mid-stream
// truncated read) fold ZERO counters — the K lines a torn stream decoded
// before dying are phantom, and carrying K/0 would hit the monitor park
// predicate (exit 4, read>0, accepted==0) and park the torn share with the
// misleading "not ULP format" row instead of retrying it. The
// decoded-completion class (the foreign zero-parse gate) keeps the counters:
// the decode finished, the parse deterministically accepted none, the park
// is correct.
func TestFoldZstRefusalCounters(t *testing.T) {
	if read, accepted := foldZstRefusalCounters(false, 137, 0); read != 0 || accepted != 0 {
		t.Fatalf("torn/refusal classes must fold zeroed counters, got %d/%d", read, accepted)
	}
	if read, accepted := foldZstRefusalCounters(true, 137, 0); read != 137 || accepted != 0 {
		t.Fatalf("decoded-completion class must keep the counters, got %d/%d", read, accepted)
	}
	if read, accepted := foldZstRefusalCounters(true, 0, 0); read != 0 || accepted != 0 {
		t.Fatalf("zero-counter passthrough drifted, got %d/%d", read, accepted)
	}
}
