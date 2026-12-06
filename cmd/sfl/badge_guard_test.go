package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// F1 (dev/0.4 review HIGH #1): the -p password-list FILE is a durable input
// the badge write would truncate — the -json guard already refused it, the
// badge guard did not (`sfl in -p pw.txt -badge pw.txt` replaced pw.txt with
// SVG, exit 0). RED observed on the 508e170 binary; one-shot and -monitor
// share validateBadgeTarget.
func TestBadgeRefusesPasswordListFile(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "Passwords.txt"),
		[]byte("URL: https://pw.example\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pw := filepath.Join(dir, "pw.txt")
	want := []byte("secret1\nsecret2\n")
	reset := func(t *testing.T) {
		if err := os.WriteFile(pw, want, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(t *testing.T, err error) {
		t.Helper()
		var uerr *usageError
		if !errors.As(err, &uerr) || !strings.Contains(err.Error(), "overlaps protected path") {
			t.Fatalf("want usage error 'overlaps protected path', got %v", err)
		}
		if got, _ := os.ReadFile(pw); !bytes.Equal(got, want) {
			t.Fatalf("password list must survive untouched, got %q", got)
		}
	}
	t.Run("oneshot", func(t *testing.T) {
		reset(t)
		check(t, run(runConfig{Input: in, OutputDir: filepath.Join(dir, "out"), Workers: 1,
			NoTUI: true, RunStamp: "20261123_kx3v9r", Password: pw, Badge: pw}))
	})
	t.Run("monitor", func(t *testing.T) {
		reset(t)
		h := newMonitorLoopHarness(t)
		cfg := monitorTestConfig(t, in)
		cfg.Password, cfg.Badge = pw, pw
		var loopErr error
		captureMonitorStderr(t, func() {
			// Pre-fix the loop starts (and its run writes the badge):
			// stop it so the RED terminates. Timer flip, not stopAfter:
			// stopAfter polls monitorCaptureBuf unsynchronized, racing
			// the capture teardown when the loop refuses at once.
			go h.stopBetweenBatches(time.Second)
			loopErr = runMonitor(cfg, 20*time.Millisecond)
		})
		check(t, loopErr)
	})
}

// A -p value that names no existing file is a LITERAL password
// (LoadPasswords), never a path: it must not become a protected path.
func TestBadgeLiteralPasswordNotProtected(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := validateBadgeTarget(runConfig{Input: "in", Password: "hunter2", Badge: "hunter2"}, ""); err != nil {
		t.Fatalf("literal -p must not protect a path: %v", err)
	}
}
