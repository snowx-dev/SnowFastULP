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

// Item-64 (a) `Library loaded` monitor header badge pins. The badge shows
// for the whole session the library is loaded (the sticky latch, sticky-off
// on the first library-load failure), sits immediately LEFT of the elapsed
// clock with one space gap, keeps its static hue while the clock fades
// (post-item-40: no animation), and self-yields below its fit threshold
// (pad >= 1), which includes the binding below-40-cols rule.
//
// RED shape: these pins were written against the scaffold commit (latch
// plumbed, render wired off) where the badge never renders — every
// TestMonitorLibraryBadge* render pin fails on the missing badge fragment.

// withProfile runs fn under a forced lipgloss profile and restores.
func withProfile(t *testing.T, p termenv.Profile, fn func()) {
	t.Helper()
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(p)
	defer lipgloss.SetColorProfile(old)
	fn()
}

// latchedFrame renders the monitor frame at w with the badge latch on.
func latchedFrame(w int) []string {
	tbl := monitortable.New()
	tot := &monTotals{}
	tot.observeLibrary(true, false)
	started := time.Now()
	return monitorFrameLines(w, tbl, started, started.Add(30*time.Second), tot, false, true, nil)
}

// spinnerMask normalizes the live spinner glyph (frame-of-now) so two
// renders at different instants compare byte-identical.
func spinnerMask(header string) string {
	return regexp.MustCompile(`\x1b\[1;38;5;213m.\x1b\[0m`).
		ReplaceAllString(header, "\x1b[1;38;5;213m·\x1b[0m")
}

func TestMonitorLibraryBadgeTrueColor(t *testing.T) {
	withProfile(t, termenv.TrueColor, func() {
		header := latchedFrame(80)[1]
		frag := "\x1b[38;2;255;139;192mLibrary loaded\x1b[0m \x1b[38;5;213m"
		if !strings.Contains(header, frag) {
			t.Fatalf("TrueColor header must render the badge (#FF8BC0) immediately left of the elapsed clock, got:\n%q", header)
		}
	})
}

func TestMonitorLibraryBadge256(t *testing.T) {
	withProfile(t, termenv.ANSI256, func() {
		header := latchedFrame(80)[1]
		frag := "\x1b[38;5;211mLibrary loaded\x1b[0m \x1b[38;5;213m"
		if !strings.Contains(header, frag) {
			t.Fatalf("256-color header must render the badge (xterm 211), got:\n%q", header)
		}
	})
}

func TestMonitorLibraryBadgeMono(t *testing.T) {
	withProfile(t, termenv.Ascii, func() {
		header := latchedFrame(80)[1]
		if !strings.Contains(header, "Library loaded") {
			t.Fatalf("mono profile must render the badge uncolored (pinned present), got:\n%q", header)
		}
		if strings.Contains(header, "\x1b[38;2") || strings.Contains(header, "\x1b[38;5") {
			t.Fatalf("mono profile must render the badge with no SGR, got:\n%q", header)
		}
	})
}

// TestMonitorLibraryBadgeStickyOff pins the one-rule-both-arms display rule:
// the first library-load failure hides the badge for the REST of the session
// (a later success must not re-show), and a zero session totals (library
// never touched) shows no badge.
func TestMonitorLibraryBadgeStickyOff(t *testing.T) {
	tot := &monTotals{}
	if tot.libraryBadge() {
		t.Fatal("zero totals must show no badge")
	}
	tot.observeLibrary(true, false)
	if !tot.libraryBadge() {
		t.Fatal("a completed od scan must show the badge")
	}
	tot.observeLibrary(false, true)
	if tot.libraryBadge() {
		t.Fatal("a library-load failure must hide the badge")
	}
	tot.observeLibrary(true, false)
	if tot.libraryBadge() {
		t.Fatal("a later success must NOT re-show the badge (sticky-off, no flicker re-entry)")
	}
}

// TestMonitorHeaderWithoutLibraryByteIdentity: a session whose library latch
// never fired renders the header byte-identical to the badge-less landed
// shape (regression pin, passes at base AND tip; boss critique #27
// header-without-library arm).
func TestMonitorHeaderWithoutLibraryByteIdentity(t *testing.T) {
	withProfile(t, termenv.TrueColor, func() {
		tbl := monitortable.New()
		started := time.Now()
		header := monitorFrameLines(80, tbl, started, started.Add(30*time.Second), &monTotals{}, false, true, nil)[1]
		golden := "    \x1b[1;38;5;213m·\x1b[0m  \x1b[1;38;5;51mMONITOR (30s)\x1b[0m" +
			strings.Repeat(" ", 48) + "\x1b[38;5;213m00:00:00\x1b[0m"
		if got := spinnerMask(header); got != golden {
			t.Fatalf("header without library must stay byte-identical to the landed badge-less shape, got:\n%q", got)
		}
	})
}

// TestMonitorLibraryBadgePinch28: below the fit threshold the badge drops
// and the elapsed keeps its color/position (item 64 a pinch; 28-col arm —
// under the fit rule the threshold is 48 cols, which includes the binding
// below-40 rule). The pin compares against the badge-less render directly.
func TestMonitorLibraryBadgePinch28(t *testing.T) {
	withProfile(t, termenv.TrueColor, func() {
		tbl := monitortable.New()
		tot := &monTotals{}
		tot.observeLibrary(true, false)
		started := time.Now()
		next := started.Add(30 * time.Second)
		badgeOn := monitorFrameLines(28, tbl, started, next, tot, false, true, nil)[1]
		badgeOff := monitorFrameLines(28, tbl, started, next, &monTotals{}, false, true, nil)[1]
		if strings.Contains(badgeOn, "Library loaded") {
			t.Fatalf("28 cols must drop the badge, got:\n%q", badgeOn)
		}
		if badgeOn != badgeOff {
			t.Fatalf("28 cols with the latch on must render byte-identical to the badge-less header, got:\n%q want:\n%q", badgeOn, badgeOff)
		}
	})
}

// TestMonitorLibraryBadgeHueAcceptance pins the derivation numbers: each
// binary's badge hex is the elapsed color rotated +15° in LuvLCh with L*
// held and C* gamut-adjusted; acceptance Δh in [8,30], ΔC within ±10%.
// Pinned hex pairs: sfu dark #FF87D7→#FF8BC0, sfu light #D75FAF→#E05B9B
// (one AdaptiveColor pair), sfl #A6818F→#A78188.
func TestMonitorLibraryBadgeHueAcceptance(t *testing.T) {
	pairs := [][3]string{
		{"sfu dark", "#FF87D7", "#FF8BC0"},
		{"sfu light", "#D75FAF", "#E05B9B"},
		{"sfl", "#A6818F", "#A78188"},
	}
	for _, p := range pairs {
		a, err := colorful.Hex(p[1])
		if err != nil {
			t.Fatalf("%s: %v", p[0], err)
		}
		b, err := colorful.Hex(p[2])
		if err != nil {
			t.Fatalf("%s: %v", p[0], err)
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
			t.Fatalf("%s: hue delta %.2f outside [8,30]", p[0], dh)
		}
		dC := (cb - ca) / ca * 100
		if dC < -10 || dC > 10 {
			t.Fatalf("%s: chroma delta %.2f%% outside the ±10%% family window", p[0], dC)
		}
	}
}
