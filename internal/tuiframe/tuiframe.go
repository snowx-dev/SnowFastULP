// Package tuiframe centralizes the terminal control sequence that the sfu/sfs/
// sfl live status blocks share, so the whole CLI family gets one correct,
// ghost-free in-place redraw instead of three slightly different ones.
//
// The sequence is deliberately conservative: home the cursor, rewrite every
// line, emit a newline only BETWEEN lines (never after the last so the final
// line can't push the screen into a scroll), then erase everything below to
// wipe a taller previous frame's stale rows.
//
// Compose builds that full-repaint frame. Emitter layers line-level diffing on
// top of it: it remembers the rows it last emitted and hands back a minimal
// fragment when only some rows changed, so unchanged rows are never
// erased-then-rewritten (the perceived per-tick flash). SyncBegin/SyncEnd
// bracket an emission so supporting terminals present it atomically; terminals
// without the mode ignore the pair and are unaffected.
package tuiframe

import (
	"fmt"
	"strings"
)

const (
	cursorHome = "\033[H"
	clearLine  = "\033[2K\r"
	eraseBelow = "\033[J"

	// cupToRow is the ANSI CUP a diff fragment uses to reach a changed row
	// directly instead of writing over the unchanged rows between.
	cupToRow = "\033[%d;1H"

	// DEC private mode 2026 (synchronized update): a terminal holding this
	// mode keeps presenting the previous rendered state while it processes
	// everything between BSU and ESU, then paints once — the erase-then-
	// rewrite inside a frame is never shown mid-flight. Terminals without
	// the mode parse and ignore both spellings (never print them), so the
	// pair degrades to 18 inert bytes per emitted frame.
	SyncBegin = "\033[?2026h"
	SyncEnd   = "\033[?2026l"
)

// Compose builds the in-place redraw byte sequence for lines. lines are clamped
// to maxRows (<= 0 means no clamp). It returns "" when there is nothing to draw
// so callers can cheaply skip a write.
//
// The trailing newline after the last line is intentionally omitted: writing it
// on the bottom row scrolls the buffer up by one, which is the root of the
// "frame creeps upward / footer ghosts" class of bug. eraseBelow then clears
// any rows a previous, taller frame left behind.
func Compose(lines []string, maxRows int) string {
	if len(lines) == 0 {
		return ""
	}
	if maxRows > 0 && len(lines) > maxRows {
		lines = lines[:maxRows]
	}
	var b strings.Builder
	b.WriteString(cursorHome)
	for i, ln := range lines {
		b.WriteString(clearLine)
		b.WriteString(ln)
		if i < len(lines)-1 {
			b.WriteByte('\n')
		}
	}
	b.WriteString(eraseBelow)
	return b.String()
}

// Emitter holds the line-diff state for ONE terminal screen: the clamped rows
// of the previous Emit plus the maxRows/width they were emitted under. The zero
// value is ready to use — it behaves as if the screen were empty, so the first
// Emit after alt-enter repaints everything.
//
// An Emitter is NOT safe for concurrent use: the owner must serialize Emit and
// Reset (in this repo, the frame structs' existing mutex, which already
// serializes draw against close and sfu's redrawOnResize).
type Emitter struct {
	prev    []string
	maxRows int
	width   int
	seen    bool
}

// Reset forgets the previous frame so the next Emit is a full repaint. Call it
// after anything that mutates the screen outside Emit — in this repo, sfu's
// redrawOnResize full-screen wipe (and, belt-and-braces, the alt-enter branch
// of each draw).
func (e *Emitter) Reset() {
	e.prev = nil
	e.seen = false
}

// Emit returns the bytes to write for this frame, or "" when nothing changed
// since the previous Emit — an unchanged tick then emits zero bytes, not even
// the synchronized-update pair.
//
// lines are clamped to maxRows exactly like Compose (<= 0 means no clamp). A
// FULL repaint — byte-identical to Compose's output — happens on the first
// call, after Reset, and whenever the row count, maxRows or width differs from
// the previous call. Otherwise a minimal fragment is emitted: unchanged rows
// contribute nothing (the screen already shows them) and each changed row is
// positioned by an explicit CUP followed by the same clearLine+content bytes a
// full frame writes for that row. Fragments never emit eraseBelow: only a full
// path ends with eraseBelow, so rows below the frame stay clean by induction —
// a fragment cursor can stop mid-frame, and eraseBelow from there would erase
// the tails of unchanged rows below it.
func (e *Emitter) Emit(lines []string, maxRows, width int) string {
	if len(lines) == 0 {
		// An empty frame emits nothing and clears nothing on screen — the
		// remembered rows stay the diff baseline (mirrors Compose's ""
		// without clobbering the state an empty call would otherwise
		// overwrite through the row-count trigger below).
		return ""
	}
	rows := lines
	if maxRows > 0 && len(rows) > maxRows {
		rows = rows[:maxRows]
	}
	full := !e.seen || width != e.width || maxRows != e.maxRows ||
		len(rows) != len(e.prev)
	if full {
		e.seen, e.maxRows, e.width = true, maxRows, width
		e.prev = append([]string(nil), rows...)
		return Compose(rows, maxRows)
	}
	changed := false
	for i := range rows {
		if rows[i] != e.prev[i] {
			changed = true
			break
		}
	}
	if !changed {
		return ""
	}
	var b strings.Builder
	b.WriteString(cursorHome)
	for i := range rows {
		if rows[i] != e.prev[i] {
			// The cursor walk starts at row 1 (cursorHome); deeper rows
			// are reached by CUP. clearLine's CR re-anchors column 1
			// under the CUP, so each changed row carries the same byte
			// shape a full frame writes for it.
			if i > 0 {
				b.WriteString(fmt.Sprintf(cupToRow, i+1))
			}
			b.WriteString(clearLine)
			b.WriteString(rows[i])
			e.prev[i] = rows[i]
		}
	}
	return b.String()
}
