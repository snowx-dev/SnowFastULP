package tuiframe

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// The width helpers below are the single source of truth for "how many
// terminal cells does this string occupy" across sfu/sfs/sfl. They measure in
// terminal CELLS (wide CJK counts 2, combining marks 0), never split grapheme
// clusters (ZWJ emoji families, combining sequences), and always preserve ANSI
// escape sequences so styled lines survive truncation intact.

// VisibleWidth measures s in terminal cells, ignoring ANSI escape sequences
// and accounting for wide runes and grapheme clusters.
func VisibleWidth(s string) int {
	return ansi.StringWidth(s)
}

// TruncateRight keeps the leftmost max cells of s, dropping the tail. Every
// positive budget is honored (including below eight); max <= 0 yields "".
// ANSI sequences are preserved and no grapheme cluster is split.
func TruncateRight(s string, max int) string {
	if max <= 0 {
		return ""
	}
	return ansi.Truncate(s, max, "")
}

// TruncateLeft keeps the rightmost max cells of s, marking the cut with an
// ellipsis. Every positive budget is honored; max <= 0 yields "". ANSI
// sequences are preserved and no grapheme cluster is split.
func TruncateLeft(s string, max int) string {
	if max <= 0 {
		return ""
	}
	w := VisibleWidth(s)
	if w <= max {
		return s
	}
	// Keep the rightmost max-1 cells (the ellipsis owns one cell).
	// ansi.TruncateLeft removes the head by grapheme clusters and can
	// overshoot by up to one wide cluster since it has no right budget, so
	// clamp the tail to exactly max-1 cells with TruncateRight. Both calls
	// preserve ANSI sequences and never split grapheme clusters.
	tail := ansi.TruncateLeft(s, w-(max-1), "")
	// The clamp can itself stop one cell short when the cut leaves exactly
	// 1 budget cell before a 2-cell grapheme (item 90: ansi.Truncate stops
	// at the first overflowing grapheme and drops even a narrow tail), so
	// pad the kept tail back up to max-1 — the marker stays adjacent to the
	// tail's content (no leading gap) and the result measures exactly max.
	cutAt := ansi.Truncate(tail, max-1, "")
	// The trailing pad inherits the kept tail's own trailing SGR state —
	// unstyled for plain inputs (every current left caller passes plain
	// names/paths); a styled left-cut input would color its pad.
	return "…" + cutAt + padTo(cutAt, max-1)
}

// TruncateToBudget cuts s to EXACTLY budget visible cells, marking the cut
// with the landed one-cell ellipsis. The exact-budget contract: a cut result
// measures exactly budget cells — plain ansi.Truncate stops at the first
// grapheme that does not fit (dropping even a following narrow tail), so the
// naive composition TruncateRight(s, budget-1) + "…" lands one cell SHORT
// whenever the cut leaves exactly 1 budget cell before a 2-cell grapheme
// (CJK, width-2 emoji, ZWJ families — item 90). The remainder is padded with
// UNSTYLED spaces up to budget-1 BEFORE the ellipsis, which then occupies the
// final cell within budget. mid is zero-width verbatim bytes emitted between
// the cut and the pad: styled callers pass their SGR reset so pad and marker
// are unstyled unconditionally (the reset-before-ellipsis ordering is
// preserved byte-exactly — pad is 0 cells on boundary-exact cuts); plain
// callers pass "". No-cut inputs (VisibleWidth <= budget) pass through
// unchanged; budget <= 0 yields "". ANSI sequences are preserved and no
// grapheme cluster is split. The arithmetic assumes the ellipsis is ONE cell.
//
// The mid="" plain-input invariant (Scrutizer N1): mid="" assumes the input
// carries no OPEN SGR at the kept cut — a CLOSED styled input's own trailing
// reset survives inside the kept content and closes before the pad, but an
// unclosed SGR would style the pad and marker. Styled inputs pass their
// reset as mid instead; all current mid="" callers cut plain text.
func TruncateToBudget(s string, budget int, mid string) string {
	if budget <= 0 {
		return ""
	}
	if VisibleWidth(s) <= budget {
		return s
	}
	cut := ansi.Truncate(s, budget-1, "")
	return cut + mid + padTo(cut, budget-1) + "…"
}

// padTo returns the space padding that lifts cut from its measured width up
// to exactly want cells. cut never EXCEEDS want — ansi.Truncate never
// overruns its ask (a cluster is written whole or skipped whole) — so the
// pad is never negative; when cut already fills want it is empty.
func padTo(cut string, want int) string {
	if pad := want - VisibleWidth(cut); pad > 0 {
		return strings.Repeat(" ", pad)
	}
	return ""
}

// PadOrTrim pads s with trailing spaces — or trims it — to exactly max
// terminal cells. Every positive budget is honored; max <= 0 yields "".
func PadOrTrim(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if w := VisibleWidth(s); w < max {
		return s + strings.Repeat(" ", max-w)
	}
	// Trim arm: exact-budget WITHOUT the ellipsis — ansi.Truncate can stop
	// one cell early when the cut leaves 1 cell before a 2-cell grapheme
	// (item 90), so re-measure and pad the remainder to keep the box row
	// flush against its right border. No ellipsis: this helper's contract
	// is exact width, not a cut marker (TruncateToBudget owns that shape).
	cut := ansi.Truncate(s, max, "")
	return cut + padTo(cut, max)
}
