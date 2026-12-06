package main

// Lane B cookie round-3 pins: MED-3 (all-skip monitor session summary still
// renders the activation-gated Cookies row) and MED-4 (live zero-match
// Cookies value is muted, mirroring the recap zero).

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// MED-3: an all-skip -cookies monitor session (unit history-skipped, never
// ran) still renders the session summary's Cookies row — activation-gated
// (cfg.Cookies), never counter-gated; zero-match renders muted.
func TestCookiesMonitorAllSkipSessionSummaryRow(t *testing.T) {
	watched := t.TempDir()
	zipPath := filepath.Join(watched, "logs.zip")
	writeCookieFixtureZip(t, zipPath)
	filterDir := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.Cookies = writeCookieFilterFile(t, filterDir, "example.com\n")

	// Session 1: run the unit once so history records it. The record
	// notice prints to stderr (not the debug log), so observe the live
	// capture buffer — the flip lands only after the row is committed.
	if _, log := monitorHistorySession(t, cfg, func(string) bool {
		return monitorCaptureBuf != nil &&
			strings.Count(monitorCaptureBuf.String(), "recorded ") >= 1
	}); !strings.Contains(log, "run: end ") {
		t.Fatalf("fixture unit never ran:\n%s", log)
	}
	// Session 1's successful ingest consumes the source; re-drop an
	// identical copy (fingerprint is size + head/tail xxhash, so it
	// history-hits without running). Each session gets its own OutputDir
	// so its debug log is the only one in logDir(cfg).
	writeCookieFixtureZip(t, zipPath)
	cfg.OutputDir = filepath.Join(t.TempDir(), "out2")
	// Session 1's unit run() staged the one-shot global; a real second
	// monitor process starts fresh. Reset so the pin exercises the
	// runMonitor staging, not leaked state.
	cookieRecapActive = false
	// Session 2: same history path — every poll skips, no unit calls run().
	stderr, log := monitorHistorySession(t, cfg, func(l string) bool {
		return strings.Contains(l, "skip: "+zipPath+" (history hit)")
	})
	if n := strings.Count(log, "run: end "); n != 0 {
		t.Fatalf("session 2 must be all-skip, ran %d unit(s):\n%s", n, log)
	}
	plain := monitorANSIRe.ReplaceAllString(stderr, "")
	if !strings.Contains(plain, "Skipped") {
		t.Fatalf("all-skip summary must carry the Skipped row:\n%s", plain)
	}
	if !strings.Contains(plain, "Cookies") || !strings.Contains(plain, "0 matched") {
		t.Fatalf("all-skip session summary missing the activation-gated muted Cookies row:\n%s", plain)
	}
}

// MED-4: the live zero-match value mirrors the recap zero — MUTED
// "0 matched cookies"; the positive shape stays count-styled.
func TestCookiesLiveZeroRowMuted(t *testing.T) {
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(old) })

	if row, want := renderCookieLiveRow(0, 0),
		recapRow("Cookies", sflMutedStyle.Render("0 matched cookies")); row != want {
		t.Fatalf("zero-match live row = %q, want muted %q", row, want)
	}
	if row, want := renderCookieLiveRow(2, 1),
		recapRow("Cookies", sflCountStyle.Render("2")+sflMutedStyle.Render(" matched cookies"))+
			sflMutedStyle.Render("  ·  ")+sflCountStyle.Render("1")+
			sflMutedStyle.Render(" victim"); row != want {
		t.Fatalf("positive live row = %q, want count-styled %q", row, want)
	}
}
