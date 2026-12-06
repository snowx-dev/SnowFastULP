package main

import (
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/lucasb-eyer/go-colorful"
	"github.com/muesli/termenv"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/pathdisp"
	"github.com/snowx-dev/SnowFastULP/internal/plural"
	"github.com/snowx-dev/SnowFastULP/internal/selfupdate"
	"github.com/snowx-dev/SnowFastULP/internal/termctl"
	"github.com/snowx-dev/SnowFastULP/internal/tuiframe"
	"github.com/snowx-dev/SnowFastULP/internal/tuishiny"
	"github.com/snowx-dev/SnowFastULP/internal/tuistat"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
	"golang.org/x/term"
)

// 80-col live status block. alt-screen + cursor-home redraw per tick,
// falls back to plain stdout when not a TTY

const (
	// 86 leaves room for the bordered stat block (4-col indent + 82 box)
	// w/o cramming rows. nothing important hidden at exactly 80
	tuiDisplayWidth = 86
	leftPad         = 4
	indentSpace     = "    "

	// right-aligned tagline at bottom of live TUI and DONE block.
	// frost-blue → icy-white gradient continues across both lines
	tuiFooterLine1 = "sfu is open-source ❤️"
	tuiFooterLine2 = "https://snowx.dev"
)

// Horizontal layout: the content block is indented leftPad on the LEFT and the
// same on the RIGHT so it sits balanced in the terminal rather than flush
// against the right edge.
//
//	contentWidth  — outer width of the bordered box / bar region.
//	boxInnerWidth — usable text width inside gradientBox (2 borders + 4 padding).
func contentWidth(width int) int  { return width - 2*leftPad }
func boxInnerWidth(width int) int { return contentWidth(width) - 6 }

const (
	// kept as bare SGR-reset, trimToDisplayWidth needs to emit one
	// before the ellipsis when truncating mid-styled string. lipgloss
	// cant help b/c trim runs after lipgloss already rendered the line
	ansiReset = "\033[0m"
)

// palette. semantic roles, lipgloss+termenv degrade on NO_COLOR/dumb/non-TTY

var (
	// phase tags ([1/2 PARSING], COMPLETE, ...)
	phaseStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "33", Dark: "51"})

	// rotating bar. bright magenta, no clash w/ cyan phase tag
	spinnerStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "162", Dark: "213"})

	// section labels (Throughput / Lines / Progress / System)
	labelStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "240", Dark: "245"})

	// separators (·), inline noise words, "----" placeholder
	mutedStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "245", Dark: "240"})

	// elapsed clock, top-right of every header
	timeStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "162", Dark: "213"})

	// item-64 (a) `Library loaded` monitor badge: the elapsed color rotated
	// +15° in LuvLCh along the theme gradient's own direction (sfu violet→
	// pink), C* gamut-clamped (≤6.6%), L* held — one hue step past the
	// elapsed stop on the same ramp. Static (post-item-40: no animation).
	libBadgeStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#e05b9b", Dark: "#ff8bc0"})

	// raw byte counts + B/s rates. amber reads as "data flowing",
	// stays distinct from timeStyle pink
	byteStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "178", Dark: "222"})

	// integer counts (chunks, buckets, workers)
	countStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "33", Dark: "51"})

	// accepted line count, parse phase
	acceptStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "29", Dark: "82"})

	// unique line count, dedup phase + DONE summary
	uniqueStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "29", Dark: "82"})

	// rejected count, reads "investigate me"
	warnStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "130", Dark: "214"})

	// system metrics. RAM violet, off green axis (avoids accept/unique
	// collision) and off cyan axis (separate from CPU)
	cpuStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "33", Dark: "51"})
	ramStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "99", Dark: "141"})

	// ✓ on DONE line
	okStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "29", Dark: "82"})

	// unfilled ░ portion of bars
	emptyStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "250", Dark: "238"})

	// completed phase-1 bar during phase 2. calmer sage so 80 cells of
	// solid fill dont dominate, reads "done, move on"
	solidGreenFill = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "65", Dark: "71"})
)

// gradient endpoints. two ramps:
//   - shard/dedup: purple→pink, same as bubbletea WithDefaultGradient
//   - done: forest→mint green, keeps completion in green family
//
// per-char LUV blend via go-colorful for perceptually uniform ramp
var (
	gradStart, _ = colorful.Hex("#5A56E0") // purple
	gradEnd, _   = colorful.Hex("#EE6FF8") // pink

	doneStart, _ = colorful.Hex("#3CC451") // vivid medium green
	doneEnd, _   = colorful.Hex("#88FF7B") // bright lime, ~xterm 82

	// live footer taglines, ice blue → icy white
	footerGradA, _ = colorful.Hex("#7DD3E8")
	footerGradB, _ = colorful.Hex("#F2F8FC")

	// box frames / mini progress bars, frost blue → icy white
	frostGradA, _ = colorful.Hex("#3D7EA6")
	frostGradB, _ = colorful.Hex("#F2F8FC")

	// open-source heart in the footer, bright red ❤️
	heartRed = lipgloss.Color("#FF2B2B")

	// interrupt frame, amber → muted red
	interruptStart, _ = colorful.Hex("#E0B040")
	interruptEnd, _   = colorful.Hex("#C04030")
)

// spinner. ASCII-only, 4 frames at 100ms = 400ms rotation
var lineSpinnerFrames = []string{"|", "/", "-", "\\"}

// rotating-bar frame keyed off wall-clock ms (sampled at draw, no anim tick)
func spinnerFrame(now time.Time) string {
	idx := (now.UnixMilli() / 100) % int64(len(lineSpinnerFrames))
	if idx < 0 {
		idx = 0
	}
	return lineSpinnerFrames[idx]
}

// live terminal width, capped at tuiDisplayWidth. polled per tick so
// SIGWINCH resizes show up within ~300ms
func termWidth() int {
	w := termWidthFull()
	if w > tuiDisplayWidth {
		return tuiDisplayWidth
	}
	return w
}

// termWidthFull is the real terminal width, uncapped. The muted cleanup log
// above the interrupt box uses this so long paths truncate as late as possible.
func termWidthFull() int {
	w, _, err := term.GetSize(int(os.Stderr.Fd()))
	if err != nil || w <= 0 {
		return tuiDisplayWidth
	}
	return w
}

// terminal row count. VT100 24-row default on non-TTY / query failure.
// used by OD frame to budget per-worker rows
func termHeight() int {
	_, h, err := term.GetSize(int(os.Stderr.Fd()))
	if err != nil || h <= 0 {
		return 24
	}
	return h
}

// progress bars. gradientBar (active), solidBar (completed), pendingBar
// (queued). shared barSuffixWidth so percent labels align across rows

const barSuffixWidth = 7 // " 100.0%"

// fixed title column for parsing/dedup bars, aligns percent suffixes
const progressBarLabelWidth = 9 // "Deduping "

func gradientBar(percent float64, width int) string {
	if width < barSuffixWidth+2 {
		width = barSuffixWidth + 2
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 1 {
		percent = 1
	}
	body := width - barSuffixWidth
	fill := int(math.Round(float64(body) * percent))
	if fill > body {
		fill = body
	}
	if fill < 0 {
		fill = 0
	}

	var b strings.Builder
	for i := 0; i < fill; i++ {
		// stretch gradient across full bar (not just filled) so
		// visible colours shift slowly as percent grows. matches
		// bubbletea progress.WithDefaultGradient (non-scaled)
		t := 0.0
		if body > 1 {
			t = float64(i) / float64(body-1)
		}
		c := gradStart.BlendLuv(gradEnd, t)
		b.WriteString(lipgloss.NewStyle().
			Foreground(lipgloss.Color(c.Hex())).
			Render("█"))
	}
	if rem := body - fill; rem > 0 {
		b.WriteString(emptyStyle.Render(strings.Repeat("░", rem)))
	}
	suffix := fmt.Sprintf(" %5.1f%%", percent*100)
	b.WriteString(mutedStyle.Render(suffix))
	return b.String()
}

func solidBar(percent float64, width int, fillStyle lipgloss.Style) string {
	if width < barSuffixWidth+2 {
		width = barSuffixWidth + 2
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 1 {
		percent = 1
	}
	body := width - barSuffixWidth
	fill := int(math.Round(float64(body) * percent))
	if fill > body {
		fill = body
	}
	if fill < 0 {
		fill = 0
	}
	full := fillStyle.Render(strings.Repeat("█", fill))
	empty := emptyStyle.Render(strings.Repeat("░", body-fill))
	suffix := fmt.Sprintf(" %5.1f%%", percent*100)
	return full + empty + mutedStyle.Render(suffix)
}

// "queued" placeholder bar, all empty + dashed suffix. exactly
// barSuffixWidth chars in the suffix to align w/ other bars
func pendingBar(width int) string {
	if width < barSuffixWidth+2 {
		width = barSuffixWidth + 2
	}
	body := width - barSuffixWidth
	const suffix = "   ----" // 7 chars, matches " 100.0%"
	return mutedStyle.Render(strings.Repeat("░", body) + suffix)
}

func progressBarLabel(name string) string {
	s := labelStyle.Render(name)
	if w := lipgloss.Width(s); w < progressBarLabelWidth {
		return s + strings.Repeat(" ", progressBarLabelWidth-w)
	}
	return s
}

func mainPhaseBarWidth(width int) int {
	body := contentWidth(width) - progressBarLabelWidth
	min := barSuffixWidth + 2
	if body < min {
		return min
	}
	return body
}

// parsing/dedup bar pair below the stat frame.
// parsing phase: active Parsing + queued Deduping.
// dedup phase: solid Parsing + active Deduping
func renderMainProgressBars(parsingPct, dedupPct float64, parsingComplete bool, width int) [2]string {
	body := mainPhaseBarWidth(width)
	if parsingComplete {
		return [2]string{
			indentSpace + progressBarLabel("Parsing") + solidBar(1.0, body, solidGreenFill),
			indentSpace + progressBarLabel("Deduping") + gradientBar(dedupPct, body),
		}
	}
	return [2]string{
		indentSpace + progressBarLabel("Parsing") + gradientBar(parsingPct, body),
		indentSpace + progressBarLabel("Deduping") + pendingBar(body),
	}
}

func renderFastPathProgressBars(pct float64, width int) [2]string {
	body := mainPhaseBarWidth(width)
	return [2]string{
		indentSpace + progressBarLabel("Parsing") + gradientBar(pct, body),
		indentSpace + progressBarLabel("Deduping") + gradientBar(pct, body),
	}
}

// width-aware utilities. visible-width math (cells, ANSI escapes, grapheme
// clusters) is centralized in internal/tuiframe so sfu/sfs/sfl stay identical.

func tuiVisibleWidth(s string) int {
	return tuiframe.VisibleWidth(s)
}

// stderrIsCharDevice gates the live TUI: the alt-screen and per-tick frames
// render to stderr (keeping stdout clean for `sfu -o ./out | grep`), so the
// gate must follow stderr's TTY status, not stdout's.
func stderrIsCharDevice() bool {
	fi, err := os.Stderr.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// stdoutIsCharDevice reports whether stdout is a terminal. Tests replace it.
// -json hides the live screen only when the stream and the terminal are
// the same device.
var stdoutIsCharDevice = func() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// applyStderrColorProfile downgrades lipgloss to plain ASCII when stderr is not
// a terminal. Both the live TUI and the DONE summary render to stderr, so when
// stderr is redirected (e.g. `sfu ... 2> run.log`, even with stdout a TTY) the
// log must stay free of ANSI escapes. Mirrors sfl/sfs.
func applyStderrColorProfile() {
	if !stderrIsCharDevice() {
		lipgloss.SetColorProfile(termenv.Ascii)
	}
}

// DEC save/restore cursor: taken on the primary screen before an
// alt-screen stay and replayed after ?1049l, so the post-exit cursor
// never depends on the terminal's own ?1049 save/restore handling.
// Local spellings — the shared constants live in internal/termctl, which
// this lane must not touch.
const (
	ansiSaveCursor    = "\0337"
	ansiRestoreCursor = "\0338"
)

// fixed multi-line status block on the alt-screen. each draw homes the cursor,
// rewrites every line, then erases below to wipe a taller prior frame. Draw and
// close are serialized so a teardown from the signal/force-exit goroutine can
// never interleave between line writes and spill onto the primary screen.
// close is idempotent, and once closed the frame never re-enters the
// alt screen — a ticker draw racing the close cannot reopen it.
type tuiFrame struct {
	mu     sync.Mutex
	tty    bool
	altOn  bool
	closed bool
	// em holds the line-diff state for the alt screen; guarded by mu like
	// every other field (draw and redrawOnResize both hold it).
	em tuiframe.Emitter
}

func (f *tuiFrame) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	if !f.tty || !f.altOn {
		return
	}
	// reset any scroll region defensively before leaving the alt-screen.
	// DECRC closes the DECSC taken at alt enter, so the cursor lands back
	// on the row it left even on terminals whose ?1049 handling does not
	// restore it. But that row is wherever the shell prompt sat at launch:
	// when it sat near the TOP, exit prose printed downward from it and
	// overwrote the terminal's prior lines. The explicit CUP to the LAST
	// row re-anchors the exit prose at the screen bottom, so scrolling
	// pushes prior lines up intact, never overwrites them.
	// After the leave + DECRC, PrimaryClear (ED2) wipes the RESTORED
	// primary's visible pane (item 83: the owner wants NO post-exit
	// residue — the restored shell lines above the final summary used to
	// remain; scrollback keeps them), and the CUP re-anchors the summary
	// at the bottom of the cleared pane. The leave + DECRC + ED2 + CUP
	// suffix is the landed contract.
	fmt.Fprint(os.Stderr, termctl.ANSIResetScroll+termctl.ANSIShowCursor+termctl.AltScreenClear+ansiReset+termctl.AltScreenLeave+ansiRestoreCursor+termctl.PrimaryClear+
		fmt.Sprintf("\033[%d;1H", termHeight()))
	f.altOn = false
}

// wipes viewport on SIGWINCH so next draw lays out from a clean state
func (f *tuiFrame) redrawOnResize() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.tty || !f.altOn {
		return
	}
	fmt.Fprint(os.Stderr, "\033[2J\033[H")
	// The wipe empties the screen: forget the remembered rows or the next
	// draw would emit a diff fragment against a blanked viewport.
	f.em.Reset()
}

func (f *tuiFrame) draw(lines []string) {
	if !f.tty || len(lines) == 0 {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	rows := make([]string, len(lines))
	for i, ln := range lines {
		rows[i] = trimToDisplayWidth(ln, tuiDisplayWidth)
	}
	var b strings.Builder
	if !f.altOn {
		// DECSC taken on the PRIMARY screen before entering the alt one;
		// close() replays DECRC after ?1049l so the restored cursor never
		// depends on the terminal's own ?1049 save/restore.
		b.WriteString(ansiSaveCursor + termctl.AltScreenEnter + termctl.ANSIHideCursor)
		f.altOn = true
		// The alt screen is freshly empty; belt-and-braces alongside the
		// Emitter's own first-call full-repaint behavior.
		f.em.Reset()
	}
	// A terminal narrower than the fixed display width soft-wraps every row
	// at write time; the per-tick full repaint is the only thing keeping that
	// degraded layout self-consistent, so stay on the full path there — a
	// fragment's CUP would land on wrapped rows.
	if termWidthFull() < tuiDisplayWidth {
		f.em.Reset()
	}
	// Clamp to one row shy of the terminal height so the bottom line can't
	// scroll the buffer; the Emitter reuses Compose's exact bytes for full
	// repaints and emits a minimal fragment (unchanged rows untouched) for
	// same-shape ticks. The synchronized-update pair brackets the emission
	// so supporting terminals paint it atomically; others ignore it.
	if out := f.em.Emit(rows, termHeight()-1, tuiDisplayWidth); out != "" {
		// Re-assert the cursor hide before EVERY emission: the enter-time
		// ?25l can be lost mid-session (echoed DSR/CPR reply on an ECHO-on
		// pty, a terminal reset, a second viewing surface), and a renderer
		// that re-showed the cursor turns each Emitter CUP re-landing into
		// a visible bounce. ~6 bytes per tick, renderer-agnostic; an
		// unchanged tick still emits nothing at all.
		b.WriteString(termctl.ANSIHideCursor + tuiframe.SyncBegin + out + tuiframe.SyncEnd)
	}
	fmt.Fprint(os.Stderr, b.String())
}

func trimToDisplayWidth(s string, max int) string {
	if max < 1 {
		max = 1
	}
	if tuiVisibleWidth(s) <= max {
		return s
	}
	// The shared primitive cuts to EXACTLY max cells (item 90: the naive
	// TruncateRight(s, max-1)+"…" undershoots one cell when the cut leaves
	// 1 cell before a 2-cell grapheme); the reset before the ellipsis keeps
	// a cut mid-styled string from bleeding color onto the marker.
	return tuiframe.TruncateToBudget(s, max, ansiReset)
}

// number / duration formatting. counts get thousands separators
// (no K/M/B shorthand) for at-a-glance comparability

func formatDuration(d time.Duration) string {
	total := int64(d.Seconds())
	h := total / 3600
	mm := (total % 3600) / 60
	ss := total % 60
	return fmt.Sprintf("%02d:%02d:%02d", h, mm, ss)
}

// formatCount renders a count with thousands separators; the formatter moved
// to internal/monitortable (item 32) so the shared monitor table groups its
// recap identically.
func formatCount(n int64) string {
	return monitortable.FormatCount(n)
}

// compact K/M/B/T for header badges and library rows at billion scale.
// sub-million values keep formatCount commas for precision.
func formatCompactCount(n int64) string {
	if n < 0 {
		return "0"
	}
	if n < compactCountThreshold {
		return formatCount(n)
	}
	units := []string{"", "K", "M", "B", "T"}
	v := float64(n)
	u := 0
	for v >= 1000 && u < len(units)-1 {
		v /= 1000
		u++
	}
	if v >= 100 {
		return fmt.Sprintf("%.0f%s", v, units[u])
	}
	if v >= 10 {
		return fmt.Sprintf("%.1f%s", v, units[u])
	}
	return fmt.Sprintf("%.2f%s", v, units[u])
}

const compactCountThreshold = 1_000_000

func formatLibraryCount(n int64) string {
	if n >= compactCountThreshold {
		return formatCompactCount(n)
	}
	return formatCount(n)
}

func humanBytes(n int64) string {
	if n < 0 {
		return "0 B"
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	v := float64(n)
	u := 0
	// roll to next unit at 1000 (not 1024) so display never exceeds
	// 8 chars. divisor stays 1024, only the threshold moves earlier
	// so 1000 MB displays as "1.0 GB" instead of "1000.0 MB"
	for v >= 1000 && u < len(units)-1 {
		v /= 1024
		u++
	}
	return fmt.Sprintf("%.1f %s", v, units[u])
}

func formatRate(bps float64) string {
	if bps <= 0 {
		return "0 B/s"
	}
	if bps < 1024 {
		return fmt.Sprintf("%.0f B/s", bps)
	}
	return humanBytes(int64(bps)) + "/s"
}

// layout helpers

// labeled pipeline step count. -od = 3 (parse, dedup, output index),
// step total in the phase tag. -od and plain runs both have 2 labeled steps
// (parse, dedup); library prep is a step-1 sub-label, not a 3rd step.
func tuiPhaseTotal(r *ulpengine.Resolved) int {
	return 2
}

// 1-based step label, eg "[2/2 DEDUPING]"
func renderPhaseTag(r *ulpengine.Resolved, step int, label string) string {
	return renderPhaseTagWithTotal(tuiPhaseTotal(r), step, label)
}

// step-1 tag while -od library prep runs. parsing still active → PARSING;
// inputs fully read but sidecar work continues → LIBRARY PREP.
func renderStep1PhaseTag(r *ulpengine.Resolved, m *ulpengine.Metrics) string {
	if r != nil && r.Cfg.DestDedup && ulpengine.ODPhaseInFlight(r.OdMetrics) && shardInputsFullyRead(m, r) {
		return renderPhaseTag(r, 1, "LIBRARY PREP")
	}
	return renderPhaseTag(r, 1, "PARSING")
}

// muted header badges after the phase tag during dedup. Narration badges
// ("compressing", "vs N library") were cut as AI-slop; the library total now
// lives in the OD panel's Library row ("· N in library").
func renderDedupHeaderBadges(r *ulpengine.Resolved) string {
	if r == nil {
		return ""
	}
	var badges []string
	if r.Cfg.DryRun {
		// lead with the dry-run flag so it's the first thing the eye catches
		badges = append(badges, warnStyle.Render("DRY RUN"))
	}
	return joinHeaderBadges(badges)
}

// joinHeaderBadges renders " · a · b". Plain badges get mutedStyle; badges that
// are already lipgloss-styled (DRY RUN, -loose ignored, …) keep their own SGR.
// Shared by shard + dedup headers.
func joinHeaderBadges(badges []string) string {
	if len(badges) == 0 {
		return ""
	}
	var out strings.Builder
	for _, b := range badges {
		out.WriteString(" ")
		// already lipgloss-styled: keep as-is
		if strings.Contains(b, "\x1b[") {
			out.WriteString("· " + b)
			continue
		}
		out.WriteString(mutedStyle.Render("· " + b))
	}
	return out.String()
}

// parserBadges describes the active input parser in the shard (PARSING)
// header: custom mode gets a muted "parser: …" badge; a supplied-but-ignored
// -loose gets a warn badge so the misconfig is visible without a hard error.
func parserBadges(r *ulpengine.Resolved) string {
	if r == nil || r.ParserDesc == "" {
		return ""
	}
	badges := []string{"parser: " + r.ParserDesc}
	if r.LooseIgnored {
		badges = append(badges, warnStyle.Render("-loose ignored"))
	}
	return joinHeaderBadges(badges)
}

func shardInputsFullyRead(m *ulpengine.Metrics, r *ulpengine.Resolved) bool {
	if m == nil || r == nil {
		return false
	}
	if ct := m.ChunksTotal.Load(); ct > 0 && m.ChunksDone.Load() >= ct {
		return true
	}
	if r.TotalInputs > 0 && m.BytesRead.Load() >= r.TotalInputs {
		return true
	}
	return false
}

// for -od-only panels where total is always 3 even if test omits DestDedup
func renderPhaseTagWithTotal(total, step int, label string) string {
	return fmt.Sprintf("[%d/%d %s]", step, total, label)
}

// indented spinner + phase tag, elapsed pushed flush right
// renderHeader lays out a phase header line: left text flush-left (after the
// shared indent), right text flush-right at width-leftPad, padded between.
// Generic on purpose so the dedup header — which composes its own left from a
// spinner + phase tag + badges — reuses the exact same pad math as every other
// phase, instead of re-deriving it inline.
func renderHeader(left, right string, width int) string {
	pad := (width - leftPad) - tuiVisibleWidth(left) - tuiVisibleWidth(right)
	if pad < 1 {
		pad = 1
	}
	line := left + strings.Repeat(" ", pad) + right
	// Width pinch (items 32/64): below the header's intrinsic width the pad
	// floor overflows by construction, so the composed line clamps through
	// the exact-budget primitive — mid=ansiReset because a cut can land
	// mid-styled run (item 119 row 5; sfl's sflDoneHeader mirrors it).
	return tuiframe.TruncateToBudget(line, width, ansiReset)
}

// renderPhaseHeader is the common phase-header shape: a spinner/icon, a styled
// phase tag, and the elapsed clock flush-right. It builds left/right and
// delegates the pad math to renderHeader.
func renderPhaseHeader(icon, phase string, elapsed time.Duration, width int) string {
	left := indentSpace + icon + "  " + phaseStyle.Render(phase)
	right := timeStyle.Render(formatDuration(elapsed))
	return renderHeader(left, right, width)
}

// prepends n spaces to every line. used to inset DONE box
func indentBlock(s string, n int) string {
	if n <= 0 {
		return s
	}
	pad := strings.Repeat(" ", n)
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = pad + lines[i]
	}
	return strings.Join(lines, "\n")
}

// "<n> rejected" in muted gray. shared mutedStyle on number AND word
// reads as one de-emphasised unit, leaving accept/unique to draw the eye
func renderRejected(n int64) string {
	return mutedStyle.Render(formatCount(n) + " rejected")
}

// first-stat column in boxed rows. "Lines"+8, "Progress"+5,
// "System"+7 all sum to 13
const statLabelColWidth = 13

// renders name in labelStyle, right-pads to exactly statLabelColWidth
func statLabel(name string) string {
	s := labelStyle.Render(name)
	vw := tuiVisibleWidth(s)
	if vw < statLabelColWidth {
		return s + strings.Repeat(" ", statLabelColWidth-vw)
	}
	return s
}

// one row of the stacked Lines layout
type lineStat struct {
	sublabel string
	value    string
	style    lipgloss.Style
}

// renderStatRow returns a labeled stat row inline when it fits innerW,
// else stacks one stat per line under the label. Mirrors the Lines row's
// compact-or-stack behavior so the Progress row (bytes/chunks/workers,
// or buckets/workers) stops getting trimmed by gradientBox on narrow
// terminals — the workers segment was the part being cut off.
func renderStatRow(label, inline string, stats []lineStat, innerW int) []string {
	if innerW <= 0 || tuiVisibleWidth(inline) <= innerW {
		return []string{inline}
	}
	maxValW := 0
	for _, s := range stats {
		if w := tuiVisibleWidth(s.value); w > maxValW {
			maxValW = w
		}
	}
	header := statLabel(label)
	blank := strings.Repeat(" ", statLabelColWidth)

	// value-first stacked layout (2026-10-08, user): mirrors the inline
	// form's value-before-label reading order.
	out := make([]string, 0, len(stats))
	for i, s := range stats {
		prefix := blank
		if i == 0 {
			prefix = header
		}
		val := s.style.Render(padLeft(s.value, maxValW))
		sub := mutedStyle.Render(s.sublabel)
		out = append(out, prefix+val+" "+sub)
	}
	return out
}

// returns rows for Lines metric, inline if it fits else 3-row stacked.
// stacks only when inline would be ellipsised, so typical runs keep
// compact look. on stack we ignore inline and rebuild from stats
func renderLinesRow(inline string, stats []lineStat, innerW int) []string {
	return renderStatRow("Lines", inline, stats, innerW)
}

// pads plain ASCII s w/ trailing spaces to visible width w
func padRight(s string, w int) string {
	if len(s) >= w {
		return s
	}
	return s + strings.Repeat(" ", w-len(s))
}

// padRight mirror, prepends spaces (right-align s within w)
func padLeft(s string, w int) string {
	if len(s) >= w {
		return s
	}
	return strings.Repeat(" ", w-len(s)) + s
}

// fixed widths for jiggly high-frequency rows.
//
//	rateColWidth: "999.9 GB/s" (10) + 1 slack
//	bytesColWidth: "999.9 GB" (8)
const (
	rateColWidth  = 11
	bytesColWidth = 8
)

// pads/trims styled s to exactly w visible cells. used by gradientBox
// to keep rows flush against the right border
func padOrTrim(s string, w int) string {
	if w <= 0 {
		return ""
	}
	vw := tuiVisibleWidth(s)
	if vw == w {
		return s
	}
	if vw < w {
		return s + strings.Repeat(" ", w-vw)
	}
	return trimToDisplayWidth(s, w)
}

// bordered box w/ per-char LUV gradient on top/bottom borders, solid
// mid-tone on verticals. inner content padded/truncated to fit.
// outerWidth = full row width (corner + body + corner), inner = outer-6
func gradientBox(innerLines []string, outerWidth int, start, end colorful.Color) string {
	const minWidth = 8
	if outerWidth < minWidth {
		outerWidth = minWidth
	}
	inner := outerWidth - 6
	if inner < 1 {
		inner = 1
	}

	mid := start.BlendLuv(end, 0.5)
	midStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(mid.Hex()))

	// border w/ single LUV-blended ramp across all outerWidth cells,
	// corners carry the endpoints
	buildBorder := func(left, right string) string {
		var b strings.Builder
		for i := 0; i < outerWidth; i++ {
			t := 0.0
			if outerWidth > 1 {
				t = float64(i) / float64(outerWidth-1)
			}
			c := start.BlendLuv(end, t)
			ch := "─"
			switch i {
			case 0:
				ch = left
			case outerWidth - 1:
				ch = right
			}
			b.WriteString(lipgloss.NewStyle().
				Foreground(lipgloss.Color(c.Hex())).
				Render(ch))
		}
		return b.String()
	}

	rows := make([]string, 0, len(innerLines)+2)
	rows = append(rows, buildBorder("╭", "╮"))
	for _, ln := range innerLines {
		row := midStyle.Render("│") + "  " + padOrTrim(ln, inner) + "  " + midStyle.Render("│")
		rows = append(rows, row)
	}
	rows = append(rows, buildBorder("╰", "╯"))
	return strings.Join(rows, "\n")
}

// Idle ingested-box waiting text (item 40, 2026-12-03 owner pick): the
// EMPTY idle box swaps its muted Ingested title for
// `Waiting for next ingest…` in ONE static color — item 31's breathing
// animation (hue travel + brightness envelope + per-tick lerp) is removed
// as too strong and distracting. The color is the theme pair's own
// midpoint at full brightness, gradStart.BlendLuv(gradEnd, 0.5) — the
// lighter purple the traveling hue peaked at, seen and accepted through
// the item-31 review. No hue travel, no envelope, no frames.
const monitorIdleWaitingText = "Waiting for next ingest…"

// monitorIdleWaitingStyle renders the waiting text's one static color
// (item 40). Computed once from the theme pair at package init — never a
// function of phase, clock, or tick, so every render tick emits
// byte-identical title bytes.
var monitorIdleWaitingStyle = lipgloss.NewStyle().
	Foreground(lipgloss.Color(gradStart.BlendLuv(gradEnd, 0.5).Hex()))

// sanitizeBoxName strips C0 controls (CR/BS/TAB/BEL/…), DEL, and whole
// ESC-initiated sequences (CSI, OSC, two-byte escapes, charset designates)
// from a box line. Lane B (item 31 round): a raw basename can legally
// carry cursor-mutating escapes that tuiVisibleWidth counts as 0 cells
// while a terminal EXECUTES them — the row's border then renders cells
// left of the others (tmux-proven: a CUB-4 name row's border drew 4 cells
// left of the title's). Display-only: the box-feed state, history and
// -del semantics keep the raw name. Raw C1 bytes (invalid UTF-8) are not
// reinterpreted — the proven misalignment class is C0 + escapes.
func sanitizeBoxName(s string) string {
	if s == "" {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == 0x1b:
			if i+1 < len(s) {
				switch s[i+1] {
				case '[': // CSI: swallow through the final byte
					j := i + 2
					for j < len(s) && s[j] >= 0x20 && s[j] < 0x40 {
						j++
					}
					if j < len(s) {
						j++
					}
					i = j
				case ']': // OSC: swallow through BEL or ST
					j := i + 2
					for j < len(s) && s[j] != 0x07 && !(s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\') {
						j++
					}
					if j < len(s) {
						if s[j] == 0x07 {
							j++
						} else {
							j += 2
						}
					}
					i = j
				case '(':
					i += 3 // charset designates ESC ( X
				default:
					i += 2 // two-byte escapes ESC <X>
				}
			} else {
				i++
			}
		case c < 0x20, c == 0x7f:
			i++
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// "Removed N rej · M dup · K already in library" recap row. single
// line when it fits, else one bullet per row indented under the label.
// nil when bullets empty
func renderRemovedRows(bullets []string, maxInnerWidth int) []string {
	if len(bullets) == 0 {
		return nil
	}
	const label = "Removed  " // 9 cells, matches Input/Output/Unique
	sep := mutedStyle.Render(" · ")

	// try single-line first. tuiVisibleWidth strips ANSI styling
	singleLineRest := strings.Join(bullets, sep)
	totalWidth := tuiVisibleWidth(label) + tuiVisibleWidth(singleLineRest)
	if maxInnerWidth <= 0 || totalWidth <= maxInnerWidth {
		return []string{labelStyle.Render(label) + singleLineRest}
	}

	// multi-line fallback, one bullet per row. drop indent when indent+bullet
	// would still overflow (Merge-style), so padOrTrim can't mid-cut shares.
	indent := strings.Repeat(" ", tuiVisibleWidth(label))
	fits := func(s string) bool {
		return tuiVisibleWidth(s) <= maxInnerWidth
	}
	first := labelStyle.Render(label) + bullets[0]
	if !fits(first) {
		first = bullets[0]
	}
	rows := make([]string, 0, len(bullets))
	rows = append(rows, first)
	for _, b := range bullets[1:] {
		cont := indent + b
		if !fits(cont) {
			cont = b
		}
		rows = append(rows, cont)
	}
	return rows
}

// live -od dedup row: full comma-separated key counts, single line when
// innerW allows else label on row 1 and counts on row 2 (no ellipsis).
func renderLibraryMatchingRows(done, total int64, innerW int) []string {
	const label = "Library      " // 13 cells, matches Progress/System rows
	doneStr := countStyle.Render(formatCount(done))
	totalStr := countStyle.Render(formatCount(total))
	countsPart := doneStr + mutedStyle.Render(" / ") + totalStr + mutedStyle.Render(" loaded")
	singleLineRest := mutedStyle.Render("matching · ") + countsPart
	labelRendered := labelStyle.Render(label)
	totalWidth := tuiVisibleWidth(label) + tuiVisibleWidth(singleLineRest)
	if innerW <= 0 || totalWidth <= innerW {
		return []string{labelRendered + singleLineRest}
	}
	indent := strings.Repeat(" ", tuiVisibleWidth(label))
	return []string{
		labelRendered + mutedStyle.Render("matching"),
		indent + countsPart,
	}
}

// chars fmt would use for n in base 10
func numDigits(n int64) int {
	if n == 0 {
		return 1
	}
	d := 0
	if n < 0 {
		d = 1
		n = -n
	}
	for n > 0 {
		d++
		n /= 10
	}
	return d
}

// per-rune frost gradient without width padding.
//
// The open-source heart (❤ + optional VS16) is styled as one grapheme so
// width libraries and terminals agree; splitting SGR across the cluster
// under-counts by one cell and soft-wraps junk onto the next row.
func renderFrostTagline(text string, spanStart, spanEnd float64) string {
	run := []rune(text)
	if len(run) == 0 {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(run); i++ {
		r := run[i]
		// bright red heart cluster, not the frost ramp
		if r == '❤' {
			cluster := string(r)
			if i+1 < len(run) && run[i+1] == '\uFE0F' {
				cluster += string(run[i+1])
				i++
			}
			b.WriteString(lipgloss.NewStyle().Foreground(heartRed).Render(cluster))
			continue
		}
		if r == '\uFE0F' {
			continue
		}
		t := spanStart
		if len(run) > 1 {
			t = spanStart + (spanEnd-spanStart)*float64(i)/float64(len(run)-1)
		} else if spanEnd != spanStart {
			t = (spanStart + spanEnd) / 2
		}
		c := footerGradA.BlendLuv(footerGradB, t)
		st := lipgloss.NewStyle().
			Foreground(lipgloss.Color(c.Hex())).
			Faint(true)
		b.WriteString(st.Render(string(r)))
	}
	return b.String()
}

// per-rune frost gradient, left-padded to width cells, right-aligned.
// Faint for discreet footer
func renderFrostTaglineRight(text string, width int, spanStart, spanEnd float64) string {
	styled := renderFrostTagline(text, spanStart, spanEnd)
	if width <= 0 {
		// A nonpositive footer budget gets no tagline.
		return ""
	}
	vw := tuiVisibleWidth(styled)
	if vw > width {
		return trimToDisplayWidth(styled, width)
	}
	if vw < width {
		return strings.Repeat(" ", width-vw) + styled
	}
	return styled
}

func renderUpdateNoticeLine(notice *selfupdate.Notice) string {
	return warnStyle.Render("Update available: v"+notice.Latest) +
		mutedStyle.Render(" · run: ") +
		phaseStyle.Render(notice.Command)
}

func renderFooterRow(left, right string, width int) string {
	if width < 1 {
		width = 1
	}
	rw := tuiVisibleWidth(right)
	if rw > width {
		// the decorative right block never gets to widen the row
		right = trimToDisplayWidth(right, width)
		rw = tuiVisibleWidth(right)
	}
	maxLeft := width - rw - 1
	if maxLeft < 0 {
		maxLeft = 0
	}
	if lw := tuiVisibleWidth(left); lw > maxLeft {
		left = trimToDisplayWidth(left, maxLeft)
	}
	lw := tuiVisibleWidth(left)
	gap := width - lw - rw
	if gap < 1 {
		gap = 1
	}
	if lw+gap+rw > width {
		// tiny width: both trimmed blocks still can't share the row — drop
		// the left block and right-align rather than overflow the terminal.
		return strings.Repeat(" ", width-rw) + right
	}
	return left + strings.Repeat(" ", gap) + right
}

func renderSummaryFooter(width int, notice *selfupdate.Notice) []string {
	if notice == nil {
		return renderLiveScreenFooter(width)
	}
	if width < 1 {
		width = tuiDisplayWidth
	}
	rowW := width - leftPad
	if rowW < 1 {
		rowW = 1
	}
	right1 := renderFrostTagline(tuiFooterLine1, 0.0, 0.5)
	line1 := renderFooterRow(renderUpdateNoticeLine(notice), right1, rowW)
	line2 := renderFrostTaglineRight(tuiFooterLine2, rowW, 0.2, 0.7)
	return []string{"", line1, line2}
}

// blank + two right-aligned taglines for bottom of live TUI + DONE.
// URL biased blue so it reads colder than the full ramp
func renderLiveScreenFooter(width int) []string {
	if width < 1 {
		width = tuiDisplayWidth
	}
	right := width - leftPad
	if right < 1 {
		right = 1
	}
	return []string{
		"",
		renderFrostTaglineRight(tuiFooterLine1, right, 0.0, 0.5),
		renderFrostTaglineRight(tuiFooterLine2, right, 0.2, 0.7),
	}
}

// phase renderers. each returns lines, each <= caller width.
// layout: blank, header, blank, 4 stat rows, blank, parsing bar,
// blank, dedup bar, blank, frost tagline footer

func shardWorkerStatus(m *ulpengine.Metrics, r *ulpengine.Resolved) (int64, int64) {
	if r != nil && r.UseFastPath {
		if m.ChunksTotal.Load() == 0 || m.ChunksDone.Load() < m.ChunksTotal.Load() {
			return 1, 1
		}
		return 0, 1
	}
	return int64(m.BusyWorkers.Load()), int64(r.Workers)
}

func shardChunkProgress(m *ulpengine.Metrics, r *ulpengine.Resolved) (float64, int64) {
	total := m.ChunksTotal.Load()
	if total <= 0 {
		return 0, 0
	}
	progress := float64(m.ChunksDone.Load())
	if r != nil && r.TotalInputs > 0 {
		byteProgress := float64(m.BytesRead.Load()) / float64(r.TotalInputs) * float64(total)
		if byteProgress > progress {
			progress = byteProgress
		}
	}
	if progress > float64(total) {
		progress = float64(total)
	}
	return progress, total
}

// renderSystemRow renders the "System   RAM …  CPU …" stat row shared by the
// shard, dedup, and phase0 panels. The shard panel appends a "buckets" suffix
// (its denominator is the static BucketCount; dedup/phase0 carry buckets on a
// separate progress line).
func renderSystemRow(ramMB float64, cpuPct float64) string {
	return labelStyle.Render("System") + "       " +
		"RAM " + ramStyle.Render(padRight(humanBytes(int64(ramMB*1024*1024)), bytesColWidth)) + "    " +
		"CPU " + cpuStyle.Render(fmt.Sprintf("%4.0f%%", cpuPct))
}

func renderShardLines(now time.Time, elapsed time.Duration, m *ulpengine.Metrics, r *ulpengine.Resolved, ramMB float64, cpuPct float64, readBPS, shardBPS, regenBPS float64, width int) []string {
	pct := 0.0
	if r.TotalInputs > 0 {
		pct = float64(m.BytesRead.Load()) / float64(r.TotalInputs)
		if pct > 1 {
			pct = 1
		}
	}

	phaseTag := renderStep1PhaseTag(r, m)
	headerLeft := indentSpace + spinnerStyle.Render(spinnerFrame(now)) + "  " + phaseStyle.Render(phaseTag)
	headerLeft += parserBadges(r)
	// history-skip badge in the ingestion header's muted badge slot (where
	// "vs N library" / "compressing" used to sit): bar totals cover pending
	// files only, so say up front how many fed files were skipped. Ingestion
	// only — the dedup header carries no skip badge.
	if r != nil && r.HistorySkipped > 0 {
		headerLeft += joinHeaderBadges([]string{fmt.Sprintf("%d skipped", r.HistorySkipped)})
	}
	headerRight := timeStyle.Render(formatDuration(elapsed))
	header := renderHeader(headerLeft, headerRight, width)

	chunksDigits := numDigits(m.ChunksTotal.Load())
	chunkProgress, chunksTotal := shardChunkProgress(m, r)
	busyWorkers, workerTotal := shardWorkerStatus(m, r)
	workersDigits := numDigits(workerTotal)

	// stat rows w/o per-row indent, gradientBox owns framing+indent
	throughput := labelStyle.Render("Throughput") + "   " +
		"read " + byteStyle.Render(padRight(formatRate(readBPS), rateColWidth)) + "    " +
		"shard " + byteStyle.Render(padRight(formatRate(shardBPS), rateColWidth))
	linesInline := labelStyle.Render("Lines") + "        " +
		countStyle.Render(formatCount(m.LinesRead.Load())) + " total " + mutedStyle.Render("·") + " " +
		acceptStyle.Render(formatCount(m.LinesAccepted.Load())) + " accepted " + mutedStyle.Render("·") + " " +
		renderRejected(m.LinesRejected.Load())
	linesStats := []lineStat{
		{"total", formatCount(m.LinesRead.Load()), countStyle},
		{"accepted", formatCount(m.LinesAccepted.Load()), acceptStyle},
		{"rejected", formatCount(m.LinesRejected.Load()), mutedStyle},
	}
	totalBytesStr := humanBytes(r.TotalInputs)
	readBytesStr := padLeft(humanBytes(m.BytesRead.Load()), len(totalBytesStr))
	// keep this ≤ boxInnerWidth(80)=66 so common/design widths stay
	// single-row; stack only on truly narrow terms (see renderStatRow).
	progressInline := statLabel("Progress") +
		byteStyle.Render(readBytesStr) + " / " + byteStyle.Render(totalBytesStr) + "  " +
		"chunks " + countStyle.Render(fmt.Sprintf("%*.1f / %d", chunksDigits+2, chunkProgress, chunksTotal)) + "  " +
		"workers " + countStyle.Render(fmt.Sprintf("%*d / %d", workersDigits, busyWorkers, workerTotal))
	progressStats := []lineStat{
		{"read", readBytesStr + " / " + totalBytesStr, byteStyle},
		{"chunks", fmt.Sprintf("%*.1f / %d", chunksDigits+2, chunkProgress, chunksTotal), countStyle},
		{"workers", fmt.Sprintf("%*d / %d", workersDigits, busyWorkers, workerTotal), countStyle},
	}
	systemRow := renderSystemRow(ramMB, cpuPct) + "    " +
		"buckets " + countStyle.Render(fmt.Sprintf("%d", r.BucketCount))

	// gradientBox reserves 2 borders + 4 padding, remaining = inner
	innerW := boxInnerWidth(width)
	innerLines := []string{throughput}
	innerLines = append(innerLines, renderLinesRow(linesInline, linesStats, innerW)...)
	innerLines = append(innerLines, renderStatRow("Progress", progressInline, progressStats, innerW)...)
	innerLines = append(innerLines, systemRow)
	box := gradientBox(innerLines, contentWidth(width), gradStart, gradEnd)
	boxLines := strings.Split(indentBlock(box, leftPad), "\n")

	bars := renderMainProgressBars(pct, 0, false, width)
	if r != nil && r.UseFastPath {
		bars = renderFastPathProgressBars(pct, width)
	}

	out := []string{"", header, ""}
	out = append(out, boxLines...)
	out = append(out, "", bars[0], "", bars[1])
	// optional -od phase 0 frame, nil when no dest-dedup work. the worker
	// row budget counts every non-worker row of the full frame (shard box,
	// bars, footer) so the footer survives Compose's termHeight-1 clamp.
	footer := renderLiveScreenFooter(width)
	if r != nil {
		out = append(out, renderODFrame(r.OdMetrics, regenBPS, width, len(out)+len(footer), "")...)
	}
	out = append(out, footer...)
	return out
}

func renderDedupLines(now time.Time, elapsed time.Duration, m *ulpengine.Metrics, r *ulpengine.Resolved, ramMB float64, cpuPct float64, writeBPS, regenBPS float64, width int) []string {
	bd := m.BucketsDone.Load()
	bt := m.BucketsTotal.Load()
	pct2 := 0.0
	// prefer byte-level progress so bar moves smoothly within a bucket
	// (whole-bucket completions are chunky when N workers start
	// together). falls back to bucket-count ratio when bytes unknown
	if bbT := m.BucketsBytesTotal.Load(); bbT > 0 {
		pct2 = float64(m.BucketsBytesRead.Load()) / float64(bbT)
	} else if bt > 0 {
		pct2 = float64(bd) / float64(bt)
	}
	if pct2 > 1 {
		pct2 = 1
	}

	// header: phase tag + optional -od/compress badges on the left, elapsed
	// clock on the right. Routed through renderHeader so the pad math is
	// shared with every other phase header (the badges just get folded into
	// headerLeft before the call).
	headerLeft := indentSpace + spinnerStyle.Render(spinnerFrame(now)) + "  " + phaseStyle.Render(renderPhaseTag(r, 2, "DEDUPING"))
	headerLeft += renderDedupHeaderBadges(r)
	headerRight := timeStyle.Render(formatDuration(elapsed))
	header := renderHeader(headerLeft, headerRight, width)

	bucketsDigits := numDigits(bt)
	workersDigits := numDigits(int64(r.DedupWorkers))

	linesInline := labelStyle.Render("Lines") + "        " +
		uniqueStyle.Render(formatCount(m.LinesUnique.Load())) + " unique so far " + mutedStyle.Render("·") + " " +
		renderRejected(m.LinesRejected.Load()) + " " + mutedStyle.Render("(final)")
	linesStats := []lineStat{
		{"unique so far", formatCount(m.LinesUnique.Load()), uniqueStyle},
		{"rejected (final)", formatCount(m.LinesRejected.Load()), mutedStyle},
	}
	progressInline := statLabel("Progress") +
		"buckets " + countStyle.Render(fmt.Sprintf("%*d / %d", bucketsDigits, bd, bt)) + "  " +
		"workers " + countStyle.Render(fmt.Sprintf("%*d / %d", workersDigits, m.BusyWorkers.Load(), r.DedupWorkers))
	progressStats := []lineStat{
		{"buckets", fmt.Sprintf("%*d / %d", bucketsDigits, bd, bt), countStyle},
		{"workers", fmt.Sprintf("%*d / %d", workersDigits, m.BusyWorkers.Load(), r.DedupWorkers), countStyle},
	}
	systemRow := renderSystemRow(ramMB, cpuPct)

	innerW := boxInnerWidth(width)
	// Output row (v0.2 shape, relabeled from "Throughput"): first row of the
	// dedup box so the Lines/unique-so-far row keeps its pre-v0.3 position.
	outputRow := labelStyle.Render("Output") + strings.Repeat(" ", statLabelColWidth-6) +
		"write " + byteStyle.Render(padRight(formatRate(writeBPS), rateColWidth))
	innerLines := []string{outputRow}
	innerLines = append(innerLines, renderLinesRow(linesInline, linesStats, innerW)...)
	innerLines = append(innerLines, renderStatRow("Progress", progressInline, progressStats, innerW)...)
	innerLines = append(innerLines, systemRow)
	// -od: live library index scan while each bucket's dest set is loaded
	if r != nil && r.Cfg.DestDedup && r.OdMetrics != nil {
		if total := r.OdMetrics.KeysTotalEstimate.Load(); total > 0 {
			done := r.OdMetrics.KeysLoaded.Load()
			if done > total {
				done = total
			}
			innerLines = append(innerLines, renderLibraryMatchingRows(done, total, innerW)...)
		}
	}
	box := gradientBox(innerLines, contentWidth(width), gradStart, gradEnd)
	boxLines := strings.Split(indentBlock(box, leftPad), "\n")

	bars := renderMainProgressBars(1.0, pct2, true, width)

	out := []string{"", header, ""}
	out = append(out, boxLines...)
	out = append(out, "", bars[0], "", bars[1])
	// same dynamic worker-row budget as the shard phase: the OD block here
	// sits under the dedup box, so count dedup rows + footer as non-worker.
	footer := renderLiveScreenFooter(width)
	if r != nil {
		out = append(out, renderODFrame(r.OdMetrics, regenBPS, width, len(out)+len(footer), "")...)
	}
	out = append(out, footer...)
	return out
}

func outputPathsForUI(r *ulpengine.Resolved) []string {
	if r == nil {
		return nil
	}
	// dry-run writes to a per-run temp dir that's already been cleaned by the
	// time the summary renders; never surface those scratch paths.
	if r.Cfg.DryRun {
		return nil
	}
	if len(r.OutputPaths) > 0 {
		return r.OutputPaths
	}
	if strings.TrimSpace(r.Cfg.Output) != "" {
		return []string{r.Cfg.Output}
	}
	return nil
}

// final summary bordered block. box sized to (width-leftPad-2) so right
// edge stays inside the grid after 4-col indent.
// for full post-success stdout use renderFinalStdoutSummary
func renderDoneLines(elapsed time.Duration, m *ulpengine.Metrics, r *ulpengine.Resolved, width int) []string {
	uniq := m.LinesUnique.Load()
	rej := m.LinesRejected.Load()
	skippedByDest := m.LinesSkippedByDest.Load()
	accepted := m.LinesAccepted.Load()
	read := m.LinesRead.Load()
	// genuine within-run dups = parsed cleanly - unique - library hits.
	// w/o dest subtraction a -od run double-counts library hits
	dup := accepted - uniq - skippedByDest
	if dup < 0 {
		dup = 0
	}

	phaseLabel := "COMPLETE"
	headerMark := okStyle.Render("✓")
	// Exit-code policy twin (internal/exitcode): a run that read lines but
	// parsed none produced nothing usable — the title must not read as a
	// plain success while the process exits 4. DRY RUN appends after so a
	// nothing-parsed dry run reads coherently instead of dropping the
	// warning (label stays one terse line).
	if m.LinesAccepted.Load() == 0 && m.LinesRejected.Load() > 0 {
		phaseLabel += " · NOTHING PARSED"
		headerMark = warnStyle.Render("⚠")
	}
	if r.Cfg.DryRun {
		phaseLabel += " · DRY RUN"
	}
	header := renderPhaseHeader(headerMark, phaseLabel, elapsed, width)

	// "Output" reports on-disk size. -zst appends "(N.NNx compressed)"
	// against the byte counter (uncompressed input to encoder). stat
	// failure falls back to counter. Skipped entirely in dry-run: nothing
	// was written, so a size row would be misleading; the DRY RUN banner +
	// "(dry run — nothing written)" footer carry that signal instead.
	var outputRow string
	if !r.Cfg.DryRun {
		outBytes := m.BytesWritten.Load()
		outDisplay := humanBytes(outBytes)
		var ratioNote string
		if r.Cfg.Compress {
			paths := outputPathsForUI(r)
			if len(paths) > 0 {
				var diskSize int64
				for _, p := range paths {
					if fi, err := os.Stat(p); err == nil {
						diskSize += fi.Size()
					}
				}
				if diskSize > 0 {
					outDisplay = humanBytes(diskSize)
					if diskSize > 0 && outBytes > 0 {
						ratio := float64(outBytes) / float64(diskSize)
						ratioNote = fmt.Sprintf("  (%.2fx compressed)", ratio)
					}
				}
			}
		}
		outputRow = labelStyle.Render("Output   ") + byteStyle.Render(outDisplay) + mutedStyle.Render(ratioNote)
	}

	// path rendered below the frame via renderDoneOutputFooter so long
	// absolute paths stay copy-paste friendly

	// "Removed" surfaces 3 categories: rejects, in-run dups, -od
	// library hits. each bullet only renders when non-zero, and all
	// three share ONE denominator (lines read) so the group reads as
	// "what happened to everything I fed it" (2026-12-01 owner decision:
	// was rejected/read + dup/accepted + skippedByDest/accepted, which
	// summed to 119.7% on a real run).
	// multi-bullet single line can exceed inner width on 8-9 digit
	// counts, fall back to one bullet/row
	var removedBullets []string
	if rej > 0 {
		removedBullets = append(removedBullets,
			warnStyle.Render(formatCount(rej))+
				mutedStyle.Render(tuistat.ShareParen(rej, read))+
				" "+mutedStyle.Render("rejected"))
	}
	if dup > 0 {
		removedBullets = append(removedBullets,
			countStyle.Render(formatCount(dup))+
				mutedStyle.Render(tuistat.ShareParen(dup, read))+
				" "+mutedStyle.Render("duplicates"))
	}
	if skippedByDest > 0 {
		removedBullets = append(removedBullets,
			countStyle.Render(formatCount(skippedByDest))+
				mutedStyle.Render(tuistat.ShareParen(skippedByDest, read))+
				" "+mutedStyle.Render("already in library"))
	}
	removedRows := renderRemovedRows(removedBullets, boxInnerWidth(width))

	inputRow := labelStyle.Render("Input    ") + byteStyle.Render(humanBytes(r.TotalInputs)) +
		"  " + mutedStyle.Render("across") + "  " +
		countStyle.Render(fmt.Sprintf("%d", r.InputFileCount)) + " " + mutedStyle.Render(plural.Noun(r.InputFileCount, "file", "files"))
	if r.HistorySkipped > 0 {
		// skips are NOT in the totals above; "more" makes that explicit so
		// the count isn't read as a subset of the accepted files
		inputRow += mutedStyle.Render(",  ") +
			countStyle.Render(fmt.Sprintf("%d", r.HistorySkipped)) + " " + mutedStyle.Render("more skipped")
	}
	innerLines := []string{inputRow}
	innerLines = append(innerLines,
		labelStyle.Render("Lines    ")+countStyle.Render(formatCount(read))+
			" "+mutedStyle.Render("read"))
	if outputRow != "" {
		innerLines = append(innerLines, outputRow)
	}
	innerLines = append(innerLines,
		labelStyle.Render("Unique   ")+uniqueStyle.Render(formatCount(uniq))+
			mutedStyle.Render(tuistat.ShareParen(uniq, accepted))+
			" "+mutedStyle.Render(plural.Noun(int(uniq), "entry", "entries")))
	if r.Cfg.DryRun {
		// the DRY RUN banner + COMPLETE · DRY RUN header frame the run; "Unique"
		// is the would-be-added count. No Output row (nothing was written).
		innerLines = append([]string{warnStyle.Render("DRY RUN — nothing written to the library")}, innerLines...)
	}
	// rejected uses warnStyle on final recap (vs muted in live) b/c
	// number IS the actionable outcome here. label stays muted
	innerLines = append(innerLines, removedRows...)

	box := gradientBox(innerLines, contentWidth(width), doneStart, doneEnd)
	boxLines := strings.Split(indentBlock(box, leftPad), "\n")

	out := []string{"", header, ""}
	out = append(out, boxLines...)
	return out
}

// everything printed post-success on main screen: COMPLETE frame, optional
// -od library recap, output path row, frost tagline footer
func renderFinalStdoutSummary(elapsed time.Duration, m *ulpengine.Metrics, r *ulpengine.Resolved, width int, notice *selfupdate.Notice, badgePath, shinyPath string) []string {
	var out []string
	// -del paths before DONE summary so long delete lists dont
	// push stats off-screen
	out = append(out, renderDoneDeletedFooter(r)...)
	out = append(out, renderDoneLines(elapsed, m, r, width)...)
	if odLines := renderODSummary(r, m, width); len(odLines) > 0 {
		out = append(out, odLines...)
	}
	out = append(out, renderDoneOutputFooter(r)...)
	if badgePath != "" {
		out = append(out, renderDoneBadgeFooter([]string{badgePath}, ramStyle, mutedStyle)...)
	}
	if shinyPath != "" && m != nil {
		accepted := m.LinesAccepted.Load()
		pct := 0.0
		if accepted > 0 {
			pct = float64(m.LinesUnique.Load()) / float64(accepted) * 100
		}
		out = append(out, tuishiny.Box(pct, shinyPath, width)...)
	}
	out = append(out, renderSummaryFooter(width, notice)...)
	if skipLines := renderODSkippedPaths(r, width); len(skipLines) > 0 {
		out = append(out, skipLines...)
	}
	return out
}

// libraryLineCountTotal is the indexed line count across the whole library
// after this run: prior archives (phase 0) plus unique lines just written.
// In dry-run nothing is written, so it reports the unchanged pre-run total.
func libraryLineCountTotal(r *ulpengine.Resolved, m *ulpengine.Metrics) int64 {
	if r == nil || r.OdResult == nil {
		if m != nil {
			return m.LinesUnique.Load()
		}
		return 0
	}
	total := int64(r.OdResult.TotalKeysLoaded)
	if m != nil && !r.Cfg.DryRun {
		total += m.LinesUnique.Load()
	}
	return total
}

// post-run library recap shown below COMPLETE frame when -od used.
// nil when no odResult or empty library (first -od run).
// intentionally minimal so multi-billion entry libraries never ellipsise
func renderODSummary(r *ulpengine.Resolved, m *ulpengine.Metrics, width int) []string {
	if r == nil || r.OdResult == nil {
		return nil
	}
	res := r.OdResult
	if res.ArchivesTotal == 0 {
		return nil
	}

	innerLines := []string{
		uniqueStyle.Render(formatCount(libraryLineCountTotal(r, m))),
		mutedStyle.Render("lines in library"),
	}
	if res.ArchivesUpgraded > 0 {
		innerLines = append(innerLines,
			warnStyle.Render(fmt.Sprintf("Index format upgraded (one-time, %d parts)", res.ArchivesUpgraded)),
		)
	}

	box := gradientBox(innerLines, contentWidth(width), gradStart, gradEnd)
	boxLines := strings.Split(indentBlock(box, leftPad), "\n")

	out := []string{"", ""}
	out = append(out, boxLines...)
	return out
}

// per-archive skipped paths AFTER alt-screen teardown. stderr writes
// during phase 0 get wiped, so user has no way to find skipped files
// w/o -debug. capped at 5, "and N more" trailer
func renderODSkippedPaths(r *ulpengine.Resolved, width int) []string {
	if r == nil || r.OdResult == nil {
		return nil
	}
	paths := r.OdResult.SkippedArchivePaths
	if len(paths) == 0 {
		return nil
	}
	const limit = 5
	out := []string{
		"",
		indentSpace + warnStyle.Render(fmt.Sprintf("Skipped archives during indexing (%d):", len(paths))),
	}
	shown := paths
	if len(shown) > limit {
		shown = shown[:limit]
	}
	for _, p := range shown {
		out = append(out, indentSpace+"  "+mutedStyle.Render("·")+"  "+p)
	}
	if extra := len(paths) - len(shown); extra > 0 {
		out = append(out, indentSpace+"  "+mutedStyle.Render(fmt.Sprintf("· and %d more", extra)))
	}
	return out
}

// P3 lean-footer Output label = live ramp start (gradStart). Deleted uses
// warnStyle. Badge/Issues labels (ram 141 / gradEnd) wire when those footers exist.
var outputFooterLabelStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#5A56E0"))

// renderDonePathFooter is the lean stacked footer (label row, then path rows
// flush with the box left edge). P3: kind-colored label, muted paths. Paths
// wrap on '/' when over budget; never ellipsized. Paths render through
// pathdisp.ForDisplay (CWD-relative shortening — the house convention the
// Output/Issues/Deleted footers share).
func renderDonePathFooter(label string, paths []string, labelStyle, pathStyle lipgloss.Style) []string {
	return renderDonePathFooterLean(label, paths, labelStyle, pathStyle, pathdisp.LeanPlain)
}

// renderDoneBadgeFooter is the Badge row's footer: it renders the path in
// FULL (absolute) form — never CWD-shortened — so a bare/relative -badge
// target that resolves under the CWD still names where the badge actually
// landed (owner ask, 2026-12-02; the sibling path footers keep
// pathdisp.ForDisplay's CWD-relative convention).
func renderDoneBadgeFooter(paths []string, labelStyle, pathStyle lipgloss.Style) []string {
	return renderDonePathFooterLean("Badge", paths, labelStyle, pathStyle, pathdisp.LeanPlainFull)
}

// renderDonePathFooterLean is renderDonePathFooter's body with the lean
// path-display builder injected.
func renderDonePathFooterLean(label string, paths []string, labelStyle, pathStyle lipgloss.Style, lean func(string, []string, int) []string) []string {
	if len(paths) == 0 {
		return nil
	}
	pathW := termWidthFull() - leftPad
	if pathW < 8 {
		pathW = 8
	}
	pad := strings.Repeat(" ", leftPad)
	out := []string{""}
	for i, line := range lean(label, paths, pathW) {
		if i == 0 {
			out = append(out, pad+labelStyle.Render(line))
		} else {
			out = append(out, pad+pathStyle.Render(line))
		}
	}
	return out
}

func renderDoneOutputFooter(r *ulpengine.Resolved) []string {
	if r == nil {
		return nil
	}
	const doneOutputFooterLabel = "Output"
	// dry-run wrote to a per-run temp dir, already cleaned; surface an explicit
	// note instead of a path to a removed scratch file.
	if r.Cfg.DryRun {
		return renderDonePathFooter(doneOutputFooterLabel, []string{"(dry run — nothing written)"}, outputFooterLabelStyle, mutedStyle)
	}
	// Post-run r.OutputPaths is authoritative (this footer only renders on
	// success): empty means every line was rejected or already in the library
	// and the engine discarded the generated shard. Show an explicit note rather
	// than a path to a removed file -- and don't use outputPathsForUI here, whose
	// live fallback to Cfg.Output would resurrect that path.
	if len(r.OutputPaths) == 0 {
		return renderDonePathFooter(doneOutputFooterLabel, []string{"(nothing new)"}, outputFooterLabelStyle, mutedStyle)
	}
	return renderDonePathFooter(doneOutputFooterLabel, r.OutputPaths, outputFooterLabelStyle, mutedStyle)
}

// one row per -del'd input. same lean stack as output footer
func renderDoneDeletedFooter(r *ulpengine.Resolved) []string {
	if r == nil || len(r.DeletedInputPaths) == 0 {
		return nil
	}
	return renderDonePathFooter("Deleted", r.DeletedInputPaths, warnStyle, mutedStyle)
}

// "[!]" badge on interrupt frame header
var interruptWarnStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "130", Dark: "214"})

// "Library" frame stacked under the main frame during -od phase 0.
// nil when m is nil or phase idle/done.
// layout: gradient-bordered box w/ 2-3 stat lines + progress bar.
// frost-blue → icy-white border reads as "background work" vs main's
// purple-pink "active phase"
//
// renderPhase0Lines is the primary panel when phase 0 is in flight.
// shown after parsing finishes while library sidecar work continues.
func renderPhase0Lines(elapsed time.Duration, m *ulpengine.Metrics, r *ulpengine.Resolved, ramMB float64, cpuPct float64, regenBPS float64, width int) []string {
	now := time.Now()
	header := renderPhaseHeader(spinnerStyle.Render(spinnerFrame(now)), renderPhaseTag(r, 1, "LIBRARY PREP"), elapsed, width)

	// non-worker rows outside the OD block: the leading blank/header/blank
	// (3) plus the footer (3), minus the OD block's own leading blank which
	// phase-0-primary strips (1). the System row now rides INSIDE the OD
	// frame (systemRow param), matching the phase 1/2 boxes.
	footer := renderLiveScreenFooter(width)
	odLines := renderODFrame(r.OdMetrics, regenBPS, width, 5, renderSystemRow(ramMB, cpuPct))
	// renderODFrame leads w/ blank for spacing under main frame.
	// in phase-0-primary mode the header above already provides it
	if len(odLines) > 0 && odLines[0] == "" {
		odLines = odLines[1:]
	}

	out := []string{"", header, ""}
	out = append(out, odLines...)
	out = append(out, footer...)
	return out
}

// floor for per-worker rows in OD frame. dropping below 8 erodes the
// "live activity" signal. ceiling computed adaptively via workerRowCap
const maxWorkerRowsRendered = 8

// per-worker row count given terminal height, total worker slots, and the
// number of non-worker rows in the FULL rendered frame (everything already
// present plus the OD box, gaps, and bar, plus the footer). pure fn so tests
// can pass arbitrary sizes.
//
// never more than totalWorkers, never more than maxWorkerRowsRendered, never
// fewer than 0 — the ceiling (not a floor) now guards the footer: a fixed
// optimistic floor let the frame grow past termHeight-1 on short terminals
// and the Compose clamp silently dropped the footer.
func workerRowCap(termHeight, totalWorkers, nonWorkerRows int) int {
	if totalWorkers <= 0 {
		return 0
	}
	available := termHeight - 1 - nonWorkerRows
	if available > totalWorkers {
		available = totalWorkers
	}
	if available > maxWorkerRowsRendered {
		available = maxWorkerRowsRendered
	}
	if available < 0 {
		available = 0
	}
	return available
}

func renderODFrame(m *ulpengine.ODMetrics, regenBPS float64, width, outerRows int, systemRow string) []string {
	if m == nil {
		return nil
	}
	phase := ulpengine.ODPhase(m.Phase.Load())
	if phase == ulpengine.ODPhaseIdle || phase == ulpengine.ODPhaseDone {
		return nil
	}

	archivesTotal := m.ArchivesTotal.Load()
	filesTotal := m.FilesTotal.Load()
	archivesNeedRegen := m.ArchivesNeedRegen.Load()
	archivesRegenedDone := m.ArchivesRegenedDone.Load()
	archivesSkipped := m.ArchivesSkipped.Load()
	partsRegenTotal := m.PartsRegenTotal.Load()
	partsRegenDone := m.PartsRegenDone.Load()
	regenBytesTotal := m.RegenBytesTotal.Load()
	regenBytesRead := m.RegenBytesRead.Load()
	// per-part sidecars finalize inline at the end of each task, so bytes
	// hitting 100% only means the stream reached EOF: the commit window
	// (spill merge + fsync + rename) still runs after that —
	// WorkerStatus.Committing flags the worker rows, and the throughput
	// row holds a muted ellipsis until PartsRegenDone catches up

	// muted panel descriptors: prose narration ("scanning/upgrading
	// library…") was cut; the regen pass keeps a short orientation tag —
	// `· one-time re-index` — because the user flagged that it orients
	// the one-time re-index step of the UX journey ("updating library"
	// was dropped as redundant under the Library-labeled header); the
	// upgrade pass keeps a warn badge — a warning, not prose
	headerLine := labelStyle.Render("Library")
	switch phase {
	case ulpengine.ODPhaseRegen:
		headerLine += " " + mutedStyle.Render("· one-time re-index")
	case ulpengine.ODPhaseUpgrade:
		headerLine += " " + warnStyle.Render("DO NOT INTERRUPT")
	}

	// library row: archive count + on-disk file count when they differ
	// + indexing progress. "1 archive across 16 files" disarms the
	// mismatch users get from `ls` showing many .zst files.
	//
	// during regen prefer parts denominator over archives (parallel
	// per-part workers, archive counter only flips at end of run, so
	// 1-run x 16-parts sits at "0/1" for ~99% of phase 0)
	libRow := labelStyle.Render("Library     ") + countStyle.Render(fmt.Sprintf("%d %s",
		archivesTotal, plural.Noun(int(archivesTotal), "archive", "archives")))
	if filesTotal > 0 && filesTotal > archivesTotal {
		libRow += " " + mutedStyle.Render(fmt.Sprintf("across %d %s", filesTotal, plural.Noun(int(filesTotal), "file", "files")))
	}
	if partsRegenTotal > 0 {
		libRow += " " + mutedStyle.Render("·") + " " +
			countStyle.Render(fmt.Sprintf("%d / %d parts indexed", partsRegenDone, partsRegenTotal))
	} else if archivesNeedRegen > 0 {
		// legacy paths w/o parts counter, archive-grained label
		libRow += " " + mutedStyle.Render("·") + " " +
			countStyle.Render(fmt.Sprintf("%d / %d indexing", archivesRegenedDone, archivesNeedRegen))
	}
	if archivesSkipped > 0 {
		libRow += " " + mutedStyle.Render("·") + " " +
			warnStyle.Render(fmt.Sprintf("%d skipped", archivesSkipped))
	}
	// relocated "vs N library" header badge: the library's key total now
	// rides the Library row ("lines" is the unit, from the recap's
	// "<N> lines in library")
	if total := m.KeysTotalEstimate.Load(); total > 0 {
		libRow += " " + mutedStyle.Render("·") + " " +
			countStyle.Render(formatLibraryCount(total)) +
			mutedStyle.Render(" lines")
	}

	innerLines := []string{headerLine, libRow}

	// phase-specific second row
	switch phase {
	case ulpengine.ODPhaseRegen:
		if regenBytesTotal > 0 {
			innerLines = append(innerLines, labelStyle.Render("Bytes       ")+
				byteStyle.Render(humanBytes(regenBytesRead))+
				" / "+byteStyle.Render(humanBytes(regenBytesTotal)))
		}
		// throughput row stays present for whole byte-indexing phase
		// once denominator is known. byte deltas can sample 0 between
		// decoder reads, hiding the row would change frame height
		if regenBytesTotal > 0 {
			remaining := regenBytesTotal - regenBytesRead
			eta := ""
			if remaining > 0 && regenBPS > 1 {
				secs := float64(remaining) / regenBPS
				// same 99-hour display ceiling as sfs's ETA; beyond it the
				// number would be a lie, so render an em dash BEFORE the
				// duration conversion (a raw time.Duration overflows int64
				// nanoseconds near ~292y and huge remaining/rate ratios can
				// blow well past it).
				const maxETASeconds = 99 * 3600
				if secs > maxETASeconds {
					eta = " " + mutedStyle.Render("· ETA —")
				} else {
					eta = " " + mutedStyle.Render("· ETA "+formatDuration(time.Duration(secs)*time.Second))
				}
			}
			if remaining <= 0 && partsRegenTotal > 0 && partsRegenDone < partsRegenTotal ||
				remaining <= 0 && partsRegenTotal == 0 && archivesNeedRegen > 0 && archivesRegenedDone < archivesNeedRegen {
				// every byte is read but parts still commit their sidecars
				// (or, legacy archive-grained regen: archives haven't all
				// finished): formatRate would show a dishonest "0 B/s".
				// keep the row (same height) with a wordless muted
				// placeholder — the misleading 0 B/s must not return
				innerLines = append(innerLines, labelStyle.Render("Throughput  ")+
					mutedStyle.Render("…"))
			} else {
				innerLines = append(innerLines, labelStyle.Render("Throughput  ")+
					byteStyle.Render(formatRate(regenBPS))+eta)
			}
		}
	}

	// system RAM/CPU rides inside the frame like the phase 1/2 boxes, so
	// the row can't land outside the gradientBox on any layout
	if systemRow != "" {
		innerLines = append(innerLines, systemRow)
	}

	box := gradientBox(innerLines, contentWidth(width), frostGradA, frostGradB)
	boxLines := strings.Split(indentBlock(box, leftPad), "\n")

	// The OD block's own non-worker rows (leading blank + box + gap + blank +
	// bar, zero worker rows) must themselves fit under the Compose clamp.
	// When even that does not fit, the block cannot be shrunk honestly —
	// drop it entirely so the caller's frame keeps its footer rather than
	// having the clamp silently eat it.
	if termHeight()-1 < outerRows+len(boxLines)+4 {
		return nil
	}

	// per-worker rows OUTSIDE the frame, between box and main bar so
	// phase 0 mirrors phase 1/2 layout (info box on top, stack below).
	// inside-the-frame mini bars made the box feel cluttered.
	//
	// only shown when there's per-worker BYTE progress (archive decompression).
	// the in-place v2->v3 upgrade (migration) has no byte denominator, so its
	// rows would sit frozen — there we fall through to a single aggregate bar
	// below (parts-indexed), like the old routing bar.
	var workerBars []string
	if phase == ulpengine.ODPhaseRegen && regenBytesTotal > 0 {
		rowWidth := contentWidth(width)
		// non-worker rows of the full frame = rows already outside this OD
		// block (incl. footer) + this block's own blank/box/gaps/bar.
		cap := workerRowCap(termHeight(), m.WorkerCount(), outerRows+len(boxLines)+4)
		// cap<=0 = budget exhausted: ActiveWorkers can't represent that, so
		// skip the rows entirely (a stale frame row would overflow the clamp).
		active := m.ActiveWorkers(cap)
		if cap <= 0 {
			active = nil
		}
		// idx marker width must fit the WIDEST displayed index ("[16]"
		// is 5, "[8]" is 4). otherwise rows 10+ shift right by 1
		idxW := workerIdxMarkerWidth(len(active))
		for i, ws := range active {
			workerBars = append(workerBars, indentSpace+renderWorkerRow(i, ws, rowWidth, idxW))
		}
	}

	// single progress bar below the frame. byte-based during archive regen;
	// falls back to parts-indexed for the upgrade/migration pass (no bytes).
	var pct float64
	switch phase {
	case ulpengine.ODPhaseRegen:
		if regenBytesTotal > 0 {
			pct = float64(regenBytesRead) / float64(regenBytesTotal)
		} else if partsRegenTotal > 0 {
			pct = float64(partsRegenDone) / float64(partsRegenTotal)
		}
	case ulpengine.ODPhaseUpgrade:
		if partsRegenTotal > 0 {
			pct = float64(partsRegenDone) / float64(partsRegenTotal)
		}
	}
	if pct > 1 {
		pct = 1
	}
	bar := indentSpace + gradientBar(pct, contentWidth(width))

	// blank gap above OD frame separates it from main frame's bottom bar
	out := []string{""}
	out = append(out, boxLines...)
	if len(workerBars) > 0 {
		out = append(out, "")
		out = append(out, workerBars...)
	}
	out = append(out, "", bar)
	return out
}

// per-worker row layout. bars aligned to a single column so the eye
// can scan progress vertically. 22-cell bar reads as substantial
// w/o pushing bytes column off-screen on 100-col terminals
const (
	workerBarBodyW = 22
	workerPctW     = 4 // " XX%" or " ?? %"
	// each humanBytes gets a fixed slot, "999.9 GB" is widest reading
	workerByteW = 8
)

// column width for "[N] " idx marker so it stays constant across rows.
// count = number of rows being rendered. floor of 4 keeps single-digit
// layouts visually identical to pre-adaptive era
func workerIdxMarkerWidth(count int) int {
	if count < 1 {
		return 4
	}
	// "[" + digits(count) + "] "
	return 1 + numDigits(int64(count)) + 2
}

// one per-worker line for OD frame. column-aligned across rows:
//
//	"[1] xyz_part04   (4/16)  ████████░░░░░░░░ 36%   1.0 GB / 2.1 GB"
//
// name + part padded to fixed left-width so bars start at same column.
// atomic loads taken once at entry, worst case is stale-by-one-tick "97%"
func renderWorkerRow(idx int, ws *ulpengine.WorkerStatus, innerWidth, idxMarkerW int) string {
	namePtr := ws.ArchivePath.Load()
	if namePtr == nil {
		return ""
	}
	name := *namePtr
	partIdx := ws.PartIdx.Load()
	partsTotal := ws.PartsTotal.Load()
	bytesDone := ws.BytesDone.Load()
	bytesTotal := ws.BytesTotal.Load()
	committing := ws.Committing.Load()

	// trim sfu prefix + .txt.zst suffix so part id reads tightly.
	// falls back to raw name on non-matching convention
	displayName := compactArchiveName(name)

	var pct float64
	if bytesTotal > 0 {
		pct = float64(bytesDone) / float64(bytesTotal)
		if pct > 1 {
			pct = 1
		}
	}
	bar := miniGradientBar(pct, workerBarBodyW, frostGradA, frostGradB)
	// pct stays numeric even while committing: bytes are at 100% by then,
	// and keeping the 4-col pct budget fixed preserves row alignment. the
	// commit state replaces the BYTES column instead — bytes are static
	// during the commit window, so swapping the ~19-col totals for the
	// 11-col state label can never overflow the row budget
	pctText := "  ?%"
	if bytesTotal > 0 {
		pctText = fmt.Sprintf("%3d%%", int(pct*100))
	}

	partAnnot := ""
	if partsTotal > 1 {
		partAnnot = fmt.Sprintf("(%d/%d)", partIdx, partsTotal)
	}

	// bytes column: each value padded to workerByteW so "/" and
	// totals stack vertically. skipped when size unknown (first tick).
	// during the sidecar commit the frozen totals are swapped for the
	// state label so a finished stream never reads as a finished part
	var bytesText string
	switch {
	case committing:
		bytesText = "committing…"
	case bytesTotal > 0:
		bytesText = padLeft(humanBytes(bytesDone), workerByteW) + " / " + padLeft(humanBytes(bytesTotal), workerByteW)
	}

	// reserve right-side cols, rest = left-section width.
	// layout: "[N] LEFT  BAR pct  BYTES"
	rightW := 2 /*gutter*/ + workerBarBodyW + 1 /*space*/ + workerPctW + 2 /*gutter*/ + tuiVisibleWidth(bytesText)
	leftW := innerWidth - idxMarkerW - rightW
	if leftW < 12 {
		leftW = 12 // floor, name must stay readable
	}

	// compose left: name + space + partAnnot, padded to leftW
	leftPlain := displayName
	if partAnnot != "" {
		leftPlain += " " + partAnnot
	}
	if tuiVisibleWidth(leftPlain) > leftW {
		// truncate name, keep partAnnot so user always sees which
		// part of the run is in flight
		suffix := ""
		if partAnnot != "" {
			suffix = " " + partAnnot
		}
		nameMax := leftW - tuiVisibleWidth(suffix)
		if nameMax < 4 {
			nameMax = 4
		}
		if tuiVisibleWidth(displayName) > nameMax {
			// Cell- and grapheme-safe head-trim through the shared helper —
			// raw byte slicing here used to cut mid-rune on CJK names.
			displayName = tuiframe.TruncateLeft(displayName, nameMax)
		}
		leftPlain = displayName + suffix
	}

	var styledLeft strings.Builder
	styledLeft.WriteString(countStyle.Render(displayName))
	if partAnnot != "" {
		styledLeft.WriteString(" ")
		styledLeft.WriteString(mutedStyle.Render(partAnnot))
	}
	// padding unstyled, mutedStyle would tint BG on some terminals
	if pad := leftW - tuiVisibleWidth(leftPlain); pad > 0 {
		styledLeft.WriteString(strings.Repeat(" ", pad))
	}

	// pad idx marker to idxMarkerW so single/double digits land same col
	marker := fmt.Sprintf("[%d]", idx+1)
	if pad := idxMarkerW - tuiVisibleWidth(marker); pad > 0 {
		marker += strings.Repeat(" ", pad)
	}
	return fmt.Sprintf("%s%s  %s %s  %s",
		marker,
		styledLeft.String(),
		bar,
		mutedStyle.Render(pctText),
		mutedStyle.Render(bytesText))
}

// small block-character progress bar w/ per-cell gradient. distinct
// from main gradientBar: glyph ▆ (not █) so worker bars dont compete
// w/ main bar below them, no embedded percent (caller aligns it)
func miniGradientBar(percent float64, width int, start, end colorful.Color) string {
	if width < 1 {
		return ""
	}
	if percent < 0 {
		percent = 0
	}
	if percent > 1 {
		percent = 1
	}
	fill := int(math.Round(float64(width) * percent))
	if fill > width {
		fill = width
	}
	if fill < 0 {
		fill = 0
	}
	var b strings.Builder
	for i := 0; i < fill; i++ {
		// stretch across full bar (not just filled), matches gradientBar
		t := 0.0
		if width > 1 {
			t = float64(i) / float64(width-1)
		}
		c := start.BlendLuv(end, t)
		b.WriteString(lipgloss.NewStyle().
			Foreground(lipgloss.Color(c.Hex())).
			Render("▆"))
	}
	if rem := width - fill; rem > 0 {
		b.WriteString(emptyStyle.Render(strings.Repeat("░", rem)))
	}
	return b.String()
}

// trims sfu_ prefix and .txt.zst suffix from stamp-named archives so
// per-worker rows stay readable. returns input unchanged on non-match
func compactArchiveName(name string) string {
	out := name
	if strings.HasSuffix(out, ".txt.zst") {
		out = out[:len(out)-len(".txt.zst")]
	}
	if strings.HasPrefix(out, "sfu_") {
		out = out[len("sfu_"):]
	}
	return out
}

// "cleaning up after Ctrl-C" notice in place of active phase frame.
// cleanupLog lines render full-width above the box (muted grey), matching sfl's
// issue block above the summary frame.
//
// now + m + r feed a live status line so the user can tell the slow
// part (workers draining their current bucket/chunk after cancel)
// from the fast part (deferred RemoveTreeLogged) from a hang — the
// old frame showed a static "a few seconds" guess with no signal.
func renderInterruptLines(elapsed time.Duration, now time.Time, m *ulpengine.Metrics, r *ulpengine.Resolved, width int, cleanupLog []string) []string {
	header := renderPhaseHeader(interruptWarnStyle.Render(spinnerFrame(now)), "INTERRUPTED — cleaning up", elapsed, width)

	out := []string{"", header}
	if block := renderCleanupLogAbove(cleanupLog, termWidthFull()); len(block) > 0 {
		out = append(out, "")
		out = append(out, block...)
	}

	innerLines := []string{
		liveInterruptStatus(m, r, cleanupLog),
		// Honest about the bound: cleanup is best-effort and force-exits when
		// it outlasts the grace — it does not promise flushing/removal that a
		// timeout abort would contradict.
		fmt.Sprintf("Cleaning up (best-effort; force-exits after %s if unfinished).", termctl.InterruptGrace),
		"",
		mutedStyle.Render("A second Ctrl+C will force-exit without cleanup."),
	}

	box := gradientBox(innerLines, contentWidth(width), interruptStart, interruptEnd)
	boxLines := strings.Split(indentBlock(box, leftPad), "\n")

	out = append(out, "")
	out = append(out, boxLines...)
	out = append(out, renderLiveScreenFooter(width)...)
	return out
}

// liveInterruptStatus returns a one-line snapshot of what the
// interrupted run is still doing. Workers keep bumping their
// counters while finishing their current unit of work after a
// graceful cancel, so the line advances instead of the old
// static "a few seconds" guess. Falls back to a cleanup count
// once no workers are busy and the deferred RemoveTreeLogged is
// deleting temp files.
func liveInterruptStatus(m *ulpengine.Metrics, r *ulpengine.Resolved, cleanupLog []string) string {
	// no busy workers (or no metrics): cleanup phase or transition gap.
	// checked first so a nil-m test path still surfaces the cleanup count.
	if m == nil || m.BusyWorkers.Load() == 0 {
		if n := len(cleanupLog); n > 0 {
			return fmt.Sprintf("Removing temp files — %d removed.", n)
		}
		return "Waiting for workers to finish…"
	}
	busy := m.BusyWorkers.Load()
	worker := "worker"
	if busy != 1 {
		worker = "workers"
	}
	switch m.Phase.Load() {
	case int32(ulpengine.PhaseDedup):
		return fmt.Sprintf("Draining %d busy dedup %s — bucket %d / %d.",
			busy, worker, m.BucketsDone.Load(), m.BucketsTotal.Load())
	case int32(ulpengine.PhaseShard), int32(ulpengine.PhaseInit):
		return fmt.Sprintf("Draining %d busy parse %s — chunk %d / %d.",
			busy, worker, m.ChunksDone.Load(), m.ChunksTotal.Load())
	case int32(ulpengine.PhasePhase0):
		if r != nil && r.OdMetrics != nil {
			return fmt.Sprintf("Draining %d busy library %s — archive %d / %d.",
				busy, worker,
				r.OdMetrics.ArchivesRegenedDone.Load(), r.OdMetrics.ArchivesNeedRegen.Load())
		}
	}
	return fmt.Sprintf("Draining %d busy %s.", busy, worker)
}

// renderCleanupLogAbove is grey, full-terminal-width cleanup narration printed
// above the interrupt box. Uses leftPad so the block aligns with the header.
func renderCleanupLogAbove(lines []string, width int) []string {
	if len(lines) == 0 {
		return nil
	}
	pad := strings.Repeat(" ", leftPad)
	budget := width - leftPad
	if budget < 8 {
		budget = 8
	}
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		out = append(out, pad+trimToDisplayWidth(mutedStyle.Render(ln), budget))
	}
	return out
}
