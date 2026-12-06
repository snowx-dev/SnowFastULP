package tuiframe

import (
	"fmt"
	"strings"
)

// Item-64 (c) two-column ingested-list engine (2026-12-03 owner ask): the
// second box's slot rows split into two side-by-side columns — NO divider —
// when MORE than 4 files are listed and the body is wide enough. One shared
// home for both binaries (item-50 drift lesson: per-binary copies of the
// column math are FORBIDDEN); the only per-binary code left is styling,
// which stays cmd-side. Width ground truth is VisibleWidth (this package)
// and truncation is TruncateRight + the landed "…" ellipsis — no second
// width model.

// TwoColumnMinBody is the minimum usable box-body width the two-column
// layout needs. The cmds' box inner is termWidth-14 in both binaries
// (leftPad 4 + 6 border/padding), so body >= 26 ⇔ terminal >= 40 — the
// owner's literal below-40-cols fallback rule, encoded on the body width
// the engine actually measures.
const TwoColumnMinBody = 26

// PadOrTrimCell fits one column cell: exact-width pad with plain trailing
// spaces, or truncate at w cells with the landed ellipsis (the same shape
// both cmds' trimToDisplayWidth emits on plain text — a cut name keeps its
// "this name was cut" affordance). The cut routes through the shared
// exact-budget primitive (item 90): a cut cell measures EXACTLY w cells —
// when the cut leaves 1 cell before a 2-cell grapheme the remainder is
// padded before the ellipsis instead of undershooting one cell.
// Grapheme-cluster safe: the cut never splits a wide rune or combining
// sequence.
func PadOrTrimCell(s string, w int) string {
	if w <= 0 {
		return ""
	}
	vw := VisibleWidth(s)
	if vw == w {
		return s
	}
	if vw < w {
		return s + strings.Repeat(" ", w-vw)
	}
	return TruncateToBudget(s, w, "")
}

// SplitColumns lays out already-sanitized names into the ingested box's
// slot rows. Two arms:
//
//   - single column: len(items) <= 4 OR bodyW < TwoColumnMinBody — the slot
//     rows hold the names one per row in insertion order; past rows-1
//     names the crop keeps the END rows-1 and the last slot becomes the
//     plain `+ N more` row (byte-identical to the pre-(c) body).
//   - two columns: bodyW >= TwoColumnMinBody AND len(items) > 4 — the slot
//     rows pack the names row-major in insertion order, LEFT cell first
//     (5 files = left 3 / right 2); the odd split gives the LEFT column
//     the extra cell (ceil left, floor right). Capacity is 2*(rows-1)
//     names (the more-row consumes one slot row); past it the crop keeps
//     the END capacity and the last slot row becomes `+ N more`.
//
// Returns exactly `rows` strings — plain text, ZERO SGR (the caller styles
// lines[moreRow] whole) — and moreRow (-1 when nothing is cropped). No
// interior divider is ever emitted: a two-column row is cellL + cellR with
// the shared cell boundary as plain spaces.
func SplitColumns(items []string, bodyW, rows int) (lines []string, moreRow int) {
	if rows < 1 {
		return nil, -1
	}
	lines = make([]string, rows)
	moreRow = -1
	if bodyW >= TwoColumnMinBody && len(items) > 4 {
		colL := (bodyW + 1) / 2
		colR := bodyW / 2
		capacity := 2 * (rows - 1)
		more := 0
		shown := items
		if len(items) > capacity {
			shown = items[len(items)-capacity:]
			more = len(items) - capacity
		}
		n := len(shown)
		for i := 0; i < rows; i++ {
			l, r := 2*i, 2*i+1
			switch {
			case i == rows-1 && more > 0:
				lines[i] = fmt.Sprintf("+ %d more", more)
				moreRow = i
			case l < n && r < n:
				lines[i] = PadOrTrimCell(shown[l], colL) + PadOrTrimCell(shown[r], colR)
			case l < n:
				lines[i] = PadOrTrimCell(shown[l], colL) + strings.Repeat(" ", colR)
			default:
				lines[i] = ""
			}
		}
		return lines, moreRow
	}
	// Single-column arm: today's bytes exactly (names one per row; past
	// `rows` names the crop keeps the END rows-1 and the last slot is the
	// more-line — the landed `>5 files` semantics).
	more := 0
	shown := items
	if len(items) > rows {
		shown = items[len(items)-(rows-1):]
		more = len(items) - (rows - 1)
	}
	for i, name := range shown {
		lines[i] = name
	}
	if more > 0 {
		lines[rows-1] = fmt.Sprintf("+ %d more", more)
		moreRow = rows - 1
	}
	return lines, moreRow
}
