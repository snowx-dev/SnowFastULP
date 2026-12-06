package main

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/monitortable"

	"github.com/charmbracelet/lipgloss"
	"github.com/lucasb-eyer/go-colorful"
	"github.com/muesli/termenv"
)

// Item-64 (a) `Library loaded` monitor header badge pins (sfl twin of
// cmd/sfu/monitor_libbadge_test.go). The badge shows for the whole session
// the library is loaded (the sticky latch, sticky-off on the first
// library-load failure), sits immediately LEFT of the elapsed clock with
// one space gap, keeps its static hue while the clock fades (post-item-40:
// no animation), and self-yields below its fit threshold (pad >= 1), which
// includes the binding below-40-cols rule.
//
// RED shape: these pins were written against the scaffold commit (latch
// plumbed, render wired off) where the badge never renders — every
// TestMonitorLibraryBadge* render pin fails on the missing badge fragment.

func withSflProfile(t *testing.T, p termenv.Profile, fn func()) {
	t.Helper()
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(p)
	defer lipgloss.SetColorProfile(old)
	fn()
}

func latchedSflFrame() []string {
	tbl := monitortable.New()
	totals := &monitorTotals{}
	totals.observeLibrary(true, false)
	started := time.Now()
	return monitorFrameLines(tbl, started, started.Add(30*time.Second), totals, "", nil, false)
}

// sflSpinnerMask normalizes the live spinner glyph so two renders at
// different instants compare byte-identical.
func sflSpinnerMask(header string) string {
	return regexp.MustCompile(`\x1b\[1;38;2;255;143;166m.\x1b\[0m`).
		ReplaceAllString(header, "\x1b[1;38;2;255;143;166m·\x1b[0m")
}

func TestMonitorLibraryBadgeTrueColorSfl(t *testing.T) {
	withSflProfile(t, termenv.TrueColor, func() {
		header := latchedSflFrame()[1]
		frag := "\x1b[38;2;167;129;136mLibrary loaded\x1b[0m \x1b[38;2;166;129;143m"
		if !strings.Contains(header, frag) {
			t.Fatalf("TrueColor header must render the badge (#A78188) immediately left of the elapsed clock (#A6818F), got:\n%q", header)
		}
	})
}

// The 256-color fallback COLLAPSES the badge onto the elapsed clock's own
// xterm 138 slot (every in-family candidate quantizes there — the elapsed
// itself is a low-chroma fixed hex). The matrix only requires the badge to
// RENDER under 256 (pinned present); "NOT identical" holds at TrueColor.
// Documented residual, asserted as rendered-present.
func TestMonitorLibraryBadge256Sfl(t *testing.T) {
	withSflProfile(t, termenv.ANSI256, func() {
		header := latchedSflFrame()[1]
		frag := "\x1b[38;5;138mLibrary loaded\x1b[0m \x1b[38;5;138m"
		if !strings.Contains(header, frag) {
			t.Fatalf("256-color header must render the badge (xterm 138), got:\n%q", header)
		}
	})
}

func TestMonitorLibraryBadgeMonoSfl(t *testing.T) {
	withSflProfile(t, termenv.Ascii, func() {
		header := latchedSflFrame()[1]
		if !strings.Contains(header, "Library loaded") {
			t.Fatalf("mono profile must render the badge uncolored (pinned present), got:\n%q", header)
		}
		if strings.Contains(header, "\x1b[38;2") || strings.Contains(header, "\x1b[38;5") {
			t.Fatalf("mono profile must render the badge with no SGR, got:\n%q", header)
		}
	})
}

// TestMonitorLibraryBadgeStickyOffSfl pins the one-rule-both-arms display
// rule (sfl twin): the first library-load failure hides the badge for the
// REST of the session; a zero session totals shows no badge.
func TestMonitorLibraryBadgeStickyOffSfl(t *testing.T) {
	totals := &monitorTotals{}
	if totals.libraryBadge() {
		t.Fatal("zero totals must show no badge")
	}
	totals.observeLibrary(true, false)
	if !totals.libraryBadge() {
		t.Fatal("a completed library scan must show the badge")
	}
	totals.observeLibrary(false, true)
	if totals.libraryBadge() {
		t.Fatal("a library-load failure must hide the badge")
	}
	totals.observeLibrary(true, false)
	if totals.libraryBadge() {
		t.Fatal("a later success must NOT re-show the badge (sticky-off, no flicker re-entry)")
	}
}

// TestMonitorHeaderWithoutLibraryByteIdentitySfl: a session whose library
// latch never fired renders the header byte-identical to the badge-less
// landed shape (regression pin, passes at base AND tip).
func TestMonitorHeaderWithoutLibraryByteIdentitySfl(t *testing.T) {
	withSflProfile(t, termenv.TrueColor, func() {
		tbl := monitortable.New()
		started := time.Now()
		header := monitorFrameLines(tbl, started, started.Add(30*time.Second), &monitorTotals{}, "", nil, false)[1]
		golden := "    \x1b[1;38;2;255;143;166m·\x1b[0m  \x1b[1;38;2;255;143;166m[sfl] MONITOR (30s)\x1b[0m" +
			strings.Repeat(" ", 48) + "\x1b[38;2;166;129;143m0s\x1b[0m"
		if got := sflSpinnerMask(header); got != golden {
			t.Fatalf("header without library must stay byte-identical to the landed badge-less shape, got:\n%q", got)
		}
	})
}

// TestMonitorLibraryBadgePinch28Sfl: below the fit threshold the badge
// drops and the elapsed keeps its color/position (28-col arm). sfl's frame
// width comes from termWidth() (capped at sflDisplayWidth) — stub the
// termWidthFull seam to 28 for the pinch.
func TestMonitorLibraryBadgePinch28Sfl(t *testing.T) {
	withSflProfile(t, termenv.TrueColor, func() {
		oldW := termWidthFull
		termWidthFull = func() int { return 28 }
		t.Cleanup(func() { termWidthFull = oldW })
		tbl := monitortable.New()
		totals := &monitorTotals{}
		totals.observeLibrary(true, false)
		started := time.Now()
		next := started.Add(30 * time.Second)
		badgeOn := monitorFrameLines(tbl, started, next, totals, "", nil, false)[1]
		badgeOff := monitorFrameLines(tbl, started, next, &monitorTotals{}, "", nil, false)[1]
		if strings.Contains(badgeOn, "Library loaded") {
			t.Fatalf("28 cols must drop the badge, got:\n%q", badgeOn)
		}
		if badgeOn != badgeOff {
			t.Fatalf("28 cols with the latch on must render byte-identical to the badge-less header, got:\n%q want:\n%q", badgeOn, badgeOff)
		}
	})
}

// TestMonitorLibraryBadgeHueAcceptanceSfl pins sfl's derivation pair:
// #A6818F → #A78188 (Δh in [8,30], ΔC within ±10%). The sfu pairs are
// pinned in cmd/sfu's twin test.
func TestMonitorLibraryBadgeHueAcceptanceSfl(t *testing.T) {
	a, err := colorful.Hex("#A6818F")
	if err != nil {
		t.Fatal(err)
	}
	b, err := colorful.Hex("#A78188")
	if err != nil {
		t.Fatal(err)
	}
	_, ca, ha := a.LuvLCh()
	_, cb, hb := b.LuvLCh()
	if ha < 0 {
		ha += 360
	}
	if hb < 0 {
		hb += 360
	}
	dh := hb - ha
	if dh < 0 {
		dh += 360
	}
	if dh < 8 || dh > 30 {
		t.Fatalf("hue delta %.2f outside [8,30]", dh)
	}
	if dC := (cb - ca) / ca * 100; dC < -10 || dC > 10 {
		t.Fatalf("chroma delta %.2f%% outside the ±10%% family window", dC)
	}
}
