// Package monitortable renders the in-memory runs table for -monitor mode:
// one row per monitored session, newest first, plain frame lines that the
// caller prints on a ticker while a poll goroutine keeps live percentages
// moving. Rows live only for the process lifetime; nothing is persisted.
package monitortable

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// DefaultInterval is the -monitor polling default when no duration is given.
const DefaultInterval = 30 * time.Second

// Status is the lifecycle state of one monitored session row.
type Status uint8

const (
	// StatusRunning marks a session still watching for new files.
	StatusRunning Status = iota
	// StatusDone marks a session that completed normally.
	StatusDone
	// StatusStopped marks a session interrupted before completion.
	StatusStopped
	// StatusFailed marks a session whose batch ended in a non-signal error;
	// the monitor keeps looping, the issues log + exit record carry the detail.
	StatusFailed
)

// String returns the upper-case label shown in the table's status column.
func (s Status) String() string {
	switch s {
	case StatusRunning:
		return "RUNNING"
	case StatusDone:
		return "DONE"
	case StatusStopped:
		return "STOPPED"
	case StatusFailed:
		return "FAILED"
	default:
		return fmt.Sprintf("Status(%d)", uint8(s))
	}
}

// row is one monitored session. All fields are guarded by Table.mu.
type row struct {
	started time.Time
	elapsed time.Duration // batch wall time, frozen at Finish
	reason  string        // FAILED label (rendered); on a warn DONE row stored for Fingerprint/debug only — never rendered since issue #2
	warn    bool          // orange DONE: a top-level archive issue hit the batch
	files   int
	size    int64
	status  Status
	pct     float64 // 0..1, live for RUNNING rows only
	step    string  // live step label (e.g. "deduping"), RUNNING rows only
	u, d, r int64   // unique/duplicate/rejected line counts on DONE
	s       int64   // secrets captured (env/key files + tdata folders); optional S: line when > 0
	ck      int64   // cookie entries captured (-cookies); optional C: line when > 0
}

// Table is the per-process runs table for -monitor. It is safe for
// concurrent use: SetPct may be called from a poll goroutine while Render
// runs on the ticker goroutine.
type Table struct {
	mu   sync.Mutex
	rows []row
	// colW are grow-only column widths for unbounded snapshots. Positive
	// viewport widths use their own fixed geometry and never touch these.
	colW [6]int
}

// New returns an empty Table.
func New() *Table {
	// Floors for unbounded snapshots: #, time, files, size, status, data.
	return &Table{colW: [6]int{2, 8, 5, 6, 7, 14}}
}

// Count returns the table's total run-row count — every Start, including
// rows the current render clips off (render-time dropping operates on a
// copy, and the # column numbers rows absolutely, so a clipped table still
// displays its true ordinal range). The exit summary's Runs row and the
// session badge read this; it is one row per poll-batch, the session's real
// run count.
func (t *Table) Count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.rows)
}

// Start appends a RUNNING row for a newly triggered batch, carrying the file
// count and total size of what is about to be ingested (both known at batch
// start), and returns its 0-based index for the later Finish/Stop/Fail/SetPct
// calls. The row's run number shown in the table's # column is index+1: a
// 1-based counter of the batches in this monitor session. Panics on a nil
// Table.
func (t *Table) Start(files int, size int64) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.rows = append(t.rows, row{started: time.Now(), files: files, size: size, status: StatusRunning})
	return len(t.rows) - 1
}

// Drop removes row i entirely — the batch produced nothing the user may see
// (every unit was an invisible still-downloading skip, owner 2026-12-01), so
// no run row, summary run count or run number may show for it. Later rows
// renumber (the # column is index+1): a dropped batch leaves no hole. No-op
// out of range. Panics on a nil Table.
func (t *Table) Drop(i int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i < 0 || i >= len(t.rows) {
		return
	}
	t.rows = append(t.rows[:i], t.rows[i+1:]...)
}

// Finish marks row i DONE with the session's file count, total ingested size
// in bytes, and the U/D/R line counters; an optional final secrets count
// (copied env/key files + tdata folders) renders an extra S: line. No-op if
// i is out of range; the row keeps whatever it already recorded. Panics on a
// nil Table.
func (t *Table) Finish(i int, files int, size int64, u, d, r int64, secrets ...int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i < 0 || i >= len(t.rows) {
		return
	}
	rw := &t.rows[i]
	if rw.status != StatusDone {
		rw.elapsed = time.Since(rw.started)
	}
	rw.status = StatusDone
	rw.files = files
	rw.size = size
	rw.u, rw.d, rw.r = u, d, r
	rw.s = 0
	if len(secrets) > 0 {
		rw.s = secrets[0]
	}
}

// SetCookies stores a DONE row's captured cookie-entry count (-cookies), the
// C: counterpart of Finish's optional secrets count. Additive so sfu's
// Finish call sites stay byte-identical: rows without it never render C:.
// No-op if i is out of range. Panics on a nil Table.
func (t *Table) SetCookies(i int, n int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i < 0 || i >= len(t.rows) {
		return
	}
	t.rows[i].ck = n
}

// SetWarn tints an already-DONE row orange: a top-level archive issue hit
// the batch even though its data rendered (2026-11-30 monitor run-status
// UX). The reason is stored (Fingerprint/debug contract) but since the
// 2026-12-05 issue-#2 ask it never renders: the data column keeps the
// green-DONE shape. No-op if i is out of range or the row is no
// longer DONE. Panics on a nil Table.
func (t *Table) SetWarn(i int, reason string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i < 0 || i >= len(t.rows) {
		return
	}
	rw := &t.rows[i]
	if rw.status != StatusDone {
		return
	}
	rw.warn = true
	rw.reason = reason
}

// Stop marks row i STOPPED (interrupted; no U/D/R counters are shown). No-op
// if i is out of range. Panics on a nil Table.
func (t *Table) Stop(i int, files int, size int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i < 0 || i >= len(t.rows) {
		return
	}
	rw := &t.rows[i]
	rw.status = StatusStopped
	rw.files = files
	rw.size = size
}

// Fail marks row i FAILED (the batch ended in a non-signal error). An
// optional short ASCII reason replaces the dash. u/d/r carry the batch's
// salvage counts: a FAILED row WITH data renders its U/D/R cells like DONE
// (glass-half-full, 2026-11-30 owner: "if something did get ingested its a
// win") while the FAILED status cell + reason stay; a zero-data FAILED row
// keeps the bare reason shape. No-op if i is out of range. Panics on a nil
// Table.
func (t *Table) Fail(i int, files int, size, u, d, r int64, reason ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i < 0 || i >= len(t.rows) {
		return
	}
	rw := &t.rows[i]
	rw.elapsed = time.Since(rw.started)
	rw.status = StatusFailed
	rw.files = files
	rw.size = size
	rw.u, rw.d, rw.r = u, d, r
	rw.reason = ""
	if len(reason) > 0 {
		rw.reason = reason[0]
	}
}

// SetPct stores the live completion fraction (0..1, clamped) for a RUNNING
// row. No-op for out-of-range indexes or rows that are no longer RUNNING,
// so a late poll tick after Finish/Stop cannot resurrect a percentage.
// Panics on a nil Table.
func (t *Table) SetPct(i int, pct float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i < 0 || i >= len(t.rows) {
		return
	}
	if t.rows[i].status != StatusRunning {
		return
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 1 {
		pct = 1
	}
	t.rows[i].pct = pct
}

// SetStep stores the live step label (e.g. "deduping") shown beside the
// percentage of a RUNNING row. Same guards as SetPct: no-op for
// out-of-range indexes or rows no longer RUNNING. Empty clears the label.
// Panics on a nil Table.
func (t *Table) SetStep(i int, step string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i < 0 || i >= len(t.rows) {
		return
	}
	if t.rows[i].status != StatusRunning {
		return
	}
	t.rows[i].step = step
}

// Styles carries the styled-grid look for RenderStyled. The zero value
// renders the plain grid byte-identical to the unstyled Render output: a
// zero lipgloss.Style adds no escape bytes. See DefaultStyles for the
// palette-matched set.
type Styles struct {
	Header        lipgloss.Style // header row cells
	Sep           lipgloss.Style // muted horizontal rules and DONE suffix
	StatusRunning lipgloss.Style // RUNNING status cell
	StatusDone    lipgloss.Style // DONE status cell
	StatusFailed  lipgloss.Style // FAILED status cell (failure reads as a warning)
	StatusStopped lipgloss.Style // STOPPED status cell
	StatusWarn    lipgloss.Style // orange DONE status cell (a top-level archive issue hit a batch that carried data)
	DataU         lipgloss.Style // U letter in a DONE data cell
	DataD         lipgloss.Style // D letter in a DONE data cell
	DataR         lipgloss.Style // R letter in a DONE data cell
	DataS         lipgloss.Style // S letter in a DONE data cell (secrets)
	DataC         lipgloss.Style // C letter in a DONE data cell (cookies)
}

// DefaultStyles returns the palette-matched styles (semantic colors mirroring
// the cmd/ TUI styles: ok green, warn amber, count cyan, muted gray). Callers
// may tweak any field.
func DefaultStyles() Styles {
	green := lipgloss.AdaptiveColor{Light: "29", Dark: "82"}
	amber := lipgloss.AdaptiveColor{Light: "130", Dark: "214"}
	cyan := lipgloss.AdaptiveColor{Light: "33", Dark: "51"}
	muted := lipgloss.AdaptiveColor{Light: "245", Dark: "240"}
	return Styles{
		Header:        lipgloss.NewStyle().Bold(true).Foreground(lipgloss.AdaptiveColor{Light: "240", Dark: "245"}),
		Sep:           lipgloss.NewStyle().Foreground(muted),
		StatusRunning: lipgloss.NewStyle().Foreground(cyan),
		StatusDone:    lipgloss.NewStyle().Foreground(green),
		StatusFailed:  lipgloss.NewStyle().Foreground(amber),
		StatusStopped: lipgloss.NewStyle().Foreground(muted),
		StatusWarn:    lipgloss.NewStyle().Foreground(amber),
		DataU:         lipgloss.NewStyle().Foreground(green),
		DataD:         lipgloss.NewStyle().Foreground(cyan),
		DataR:         lipgloss.NewStyle().Foreground(amber),
		DataS:         lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "97", Dark: "140"}),
		DataC:         lipgloss.NewStyle().Foreground(cyan),
	}
}

// Render returns the plain frame lines for the table: a header line, a
// ─ rule under it, then at most maxRows data rows, newest session first so
// truncation clips the oldest rows. A DONE row renders one physical line
// per counter (U/D/R, plus S/C when secrets/cookies were captured); every other row
// stays single-line. Each line is sized to width when width > 0. Returns
// nil for a nil Table or maxRows < 1.
// Pipes always take this path — it never emits ANSI.
func (t *Table) Render(maxRows, width int) []string {
	return t.RenderStyled(maxRows, width, Styles{})
}

// RenderStyled renders the same grid through st. Widths and truncation are
// computed from unstyled cell text; styles are applied after the width math,
// so ANSI bytes never count toward column width.
func (t *Table) RenderStyled(maxRows, width int, st Styles) []string {
	return t.render(maxRows, 0, width, st)
}

// RenderStyledMaxLines renders at most maxRows rows AND at most maxLines
// physical lines (header + rule included): the newest rows win, whole oldest
// rows drop when the line budget is tighter than the row cap, and a single
// oversized row (e.g. DONE U/D/R+S+C, 3-5 physical lines) clips its oldest
// continuation lines — the identity line always survives, so the box can
// never push the footer off a tiny terminal. maxLines <= 0 means no line
// cap (RenderStyled semantics); a framed caller must never pass it.
func (t *Table) RenderStyledMaxLines(maxRows, maxLines, width int, st Styles) []string {
	return t.render(maxRows, maxLines, width, st)
}

func (t *Table) render(maxRows, maxLines, width int, st Styles) []string {
	if t == nil || maxRows < 1 {
		return nil
	}

	t.mu.Lock()
	rows := make([]row, len(t.rows))
	copy(rows, t.rows)
	t.mu.Unlock()

	total := len(rows)
	if n := total - maxRows; n > 0 {
		rows = rows[n:] // clip oldest, keep newest
	}
	// first is the 1-based run number of rows[0]: rows stay in Start order,
	// so clipping the front must not renumber what remains visible.
	first := total - len(rows) + 1

	// Grid starts with the absolute run number.
	// ponytail: snapshot copying is O(session rows); copy only the
	// newest capped rows if long-running sessions make that expensive.
	type gridRow [6]string
	hdr := gridRow{"#", "time", "files", "size", "status", "data"}
	// vis holds the physical lines of the visible rows, newest first: a
	// DONE row is 3-5 lines (U/D/R one per counter, plus the optional S
	// secrets and C cookies lines) whose identity cells (#/time/files/size/status) are
	// blank; the row's identity renders only on its first line. visStatus
	// carries each line's row status and rowStart each row's start index
	// in vis (whole-row line clips).
	vis := make([]gridRow, 0, len(rows))
	visStatus := make([]Status, 0, len(rows))
	visWarn := make([]bool, 0, len(rows))
	var rowStart []int
	for i := len(rows) - 1; i >= 0; i-- { // newest first
		rowStart = append(rowStart, len(vis))
		rw := rows[i]
		data := "-"
		var cont []string // D/R/S continuation data lines of a DONE row
		switch rw.status {
		case StatusFailed:
			if rw.reason != "" {
				data = rw.reason
			}
			// Glass-half-full (2026-11-30 owner): a FAILED batch that
			// published data shows its U/D/R cells like DONE (reason
			// stays in the first line's data cell; one counter per
			// continuation line below). Zero-data FAILED keeps the bare
			// reason shape.
			if tot := rw.u + rw.d + rw.r; rw.files > 0 && tot > 0 {
				pct := func(v int64) int {
					if tot == 0 {
						return 0
					}
					return int(math.Round(float64(v) / float64(tot) * 100))
				}
				cont = []string{
					fmt.Sprintf("U:%s (%d%%)", FormatCount(rw.u), pct(rw.u)),
					fmt.Sprintf("D:%s (%d%%)", FormatCount(rw.d), pct(rw.d)),
					fmt.Sprintf("R:%s (%d%%)", FormatCount(rw.r), pct(rw.r)),
				}
			}
		case StatusRunning:
			if rw.step != "" {
				data = fmt.Sprintf("%.1f%% (%s)", rw.pct*100, rw.step)
			} else {
				data = fmt.Sprintf("%.1f%%", rw.pct*100)
			}
		case StatusDone:
			// One physical line per counter with a space before the
			// paren; each count is a percent of the ROW's own U+D+R
			// total (S excluded; 0% on a zero total). The rounded pcts
			// may not sum to exactly 100 — acceptable. S renders only
			// when > 0, and carries no percentage. A warn (orange) DONE
			// row renders the SAME data shape as a green DONE row: the
			// typed reason never takes the data column (2026-12-05 owner
			// ask, upstream issue #2 — the amber token already carries the
			// verdict; the reason lives in the issue log + debug).
			tot := rw.u + rw.d + rw.r
			pct := func(v int64) int {
				if tot == 0 {
					return 0
				}
				return int(math.Round(float64(v) / float64(tot) * 100))
			}
			data = fmt.Sprintf("U:%s (%d%%)", FormatCount(rw.u), pct(rw.u))
			cont = []string{
				fmt.Sprintf("D:%s (%d%%)", FormatCount(rw.d), pct(rw.d)),
				fmt.Sprintf("R:%s (%d%%)", FormatCount(rw.r), pct(rw.r)),
			}
			if rw.s > 0 {
				cont = append(cont, fmt.Sprintf("S:%s", FormatCount(rw.s)))
			}
			// C: mirrors S: — same DONE-cell budget rules (only when > 0,
			// no percentage, plain continuation line).
			if rw.ck > 0 {
				cont = append(cont, fmt.Sprintf("C:%s", FormatCount(rw.ck)))
			}
		}
		line := gridRow{
			fmt.Sprintf("%d", first+i), // absolute run number
			rw.started.Format("15:04:05"),
			fmt.Sprintf("%d", rw.files),
			humanBytes(rw.size),
			rw.status.String(),
			data,
		}
		switch rw.status {
		case StatusDone, StatusFailed:
			// FAILED rows show elapsed like DONE (2026-11-30 owner feedback):
			// how long the batch ran before it failed, beside the typed
			// reason that stays in the data cell.
			line[4] += " " + formatRunTime(rw.elapsed)
		case StatusRunning:
			line[4] += " " + formatRunTime(time.Since(rw.started))
		}
		vis = append(vis, line)
		visStatus = append(visStatus, rw.status)
		visWarn = append(visWarn, rw.warn && rw.status == StatusDone)
		if len(cont) > 0 {
			for _, c := range cont {
				blank := gridRow{}
				blank[5] = c
				vis = append(vis, blank)
				visStatus = append(visStatus, rw.status)
				visWarn = append(visWarn, rw.warn && rw.status == StatusDone)
			}
		}
	}
	// Whole-row line clip: drop the tail (the oldest rows) while over the
	// line budget, always keeping at least one row. maxLines <= 0 = no cap.
	physicalLines := func() int { return 2 + len(vis) + max(0, len(rowStart)-1) }
	if maxLines > 0 {
		for physicalLines() > maxLines && len(rowStart) > 1 {
			vis = vis[:rowStart[len(rowStart)-1]] // drop the last (oldest) row
			rowStart = rowStart[:len(rowStart)-1]
			visStatus = visStatus[:len(vis)]
		}
		// A single oversized row (e.g. DONE U/D/R+S+C) can't be dropped
		// whole — one row always renders — so clip its oldest
		// continuation lines instead: the box must never push the
		// footer off a tiny terminal (N2, 2026-11-29).
		for physicalLines() > maxLines && len(vis) > rowStart[0]+1 {
			vis = vis[:len(vis)-1]
			visStatus = visStatus[:len(vis)]
		}
	}
	const gaps = len(hdr) - 1
	var colW [6]int
	if width > 0 {
		// At 66 cells: 25 for the first four columns, 13 for status,
		// 18 for data, and 10 for gutters. On squeeze reserve a short
		// status and enough data for ordinary counters before the right
		// clip; on wide viewports reserve more status for longer clocks.
		const fixed = 4 + 8 + 5 + 8 + 2*gaps
		status := min(13, max(7, width-fixed-12)) + min(8, max(0, width-66)/2)
		colW = [6]int{4, 8, 5, 8, status, max(12, min(18, width-fixed-status)) + max(0, width-82)/3}
	} else {
		// Only unbounded snapshots grow with content. Merge and copy
		// together under t.mu, including overlapping renders.
		t.mu.Lock()
		for _, r := range append([]gridRow{hdr}, vis...) {
			for c, cell := range r {
				t.colW[c] = max(t.colW[c], ansi.StringWidth(cell))
			}
		}
		colW = t.colW
		t.mu.Unlock()
	}
	bodyW := 2 * gaps
	for _, w := range colW {
		bodyW += w
	}
	// Give spare space to gutters, leftmost first for the remainder.
	spare := max(0, width-bodyW)
	gap, extra := 2+spare/gaps, spare%gaps
	render := func(cells gridRow, status Status, warn bool, header bool) string {
		var b strings.Builder
		start := 0
		for c, raw := range cells {
			if c > 0 {
				g := gap
				if c <= extra {
					g++
				}
				b.WriteString(strings.Repeat(" ", g))
				start += g
			}
			if width > 0 && !header {
				visible := min(colW[c], max(0, width-start))
				switch {
				case c == 4 && (status == StatusDone || status == StatusRunning) && len(raw) > visible:
					raw = status.String()
				case (c == 0 || c == 2 || c == 3) && len(raw) > colW[c]:
					raw = "…" // an oversized number must not look like a smaller one
				case c == 5 && ansi.StringWidth(raw) > visible:
					// Count-preservation (item 32) applies to every DONE
					// data cell now that warn rows carry the green shape:
					// the warn caveat is gone (issue #2) — the identity
					// cell is a U count like any green DONE row.
					if status == StatusDone {
						count, share, _ := strings.Cut(raw, " ")
						raw = count // preserve the exact count if only the share cannot fit
						if len(count) > visible {
							if bare := strings.ReplaceAll(count, ",", ""); ansi.StringWidth(bare) <= visible {
								// Squeezed column: drop the COMMAS
								// before the value. Every width that
								// showed the full bare count must keep
								// showing it (item 32) — only widths
								// that already ellipsized the bare
								// count degrade to the marker below.
								raw = bare
							} else {
								raw = count[:2] + "…"
								if ansi.StringWidth(raw)+1+len(share) <= visible {
									raw += " " + share
								}
							}
						}
						raw = ansi.Truncate(raw, visible, "")
					} else {
						raw = ansi.Truncate(raw, visible, "…")
					}
				}
			}
			pad := max(0, colW[c]-ansi.StringWidth(raw))
			left := 0
			switch c {
			case 0, 3: // # and size right-aligned
				left = pad
			case 2: // files centered, extra odd space on the right
				left = pad / 2
			}
			cell := strings.Repeat(" ", left) + raw + strings.Repeat(" ", pad-left)
			switch {
			case header:
				cell = st.Header.Render(cell)
			case c == 4 && status == StatusDone && raw != "":
				const done = "DONE"
				style := st.StatusDone
				if warn {
					style = st.StatusWarn
				}
				cell = style.Render(done) + st.Sep.Render(raw[len(done):]) + strings.Repeat(" ", pad)
			case c == 4 && status == StatusRunning && raw != "":
				const run = "RUNNING"
				cell = st.StatusRunning.Render(run) + st.Sep.Render(raw[len(run):]) + strings.Repeat(" ", pad)
			case c == 4 && raw != "":
				cell = statusStyle(st, status).Render(cell)
			case c == 5 && status == StatusDone:
				// Every DONE data cell (green or warn, identity or
				// continuation) gets the per-letter styles: the warn
				// row's identity cell is a U count now (issue #2), and
				// the amber stays on the status cell alone.
				cell = styledDataCell(cell, st)
			}
			b.WriteString(cell)
			start += colW[c]
		}
		return truncateStyled(b.String(), width)
	}
	rule := st.Sep.Render(strings.Repeat("─", bodyW+spare))
	rule = truncateStyled(rule, width)
	out := make([]string, 0, physicalLines())
	out = append(out, render(hdr, StatusRunning, false, true), rule)
	block := 1 // the header rule already precedes block 0
	for i, r := range vis {
		if block < len(rowStart) && i == rowStart[block] {
			out = append(out, rule)
			block++
		}
		out = append(out, render(r, visStatus[i], visWarn[i], false))
	}
	return out
}

// formatRunTime displays elapsed wall time in whole seconds without rolling days over.
func formatRunTime(d time.Duration) string {
	s := int(max(0, d) / time.Second)
	h, m, s := s/3600, s/60%60, s%60
	switch {
	case h >= 24:
		return fmt.Sprintf("%02d:%02d:%02d:%02d", h/24, h%24, m, s)
	case h > 0:
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	default:
		return fmt.Sprintf("%02d:%02d", m, s)
	}
}

func statusStyle(st Styles, s Status) lipgloss.Style {
	switch s {
	case StatusRunning:
		return st.StatusRunning
	case StatusDone:
		return st.StatusDone
	case StatusStopped:
		return st.StatusStopped
	default:
		return st.StatusFailed
	}
}

// styledDataCell colors the U/D/R/S letter of one DONE data cell. All other
// bytes, including an overflow marker, render unchanged.
func styledDataCell(data string, st Styles) string {
	var b strings.Builder
	for i := 0; i < len(data); i++ {
		switch data[i] {
		case 'U':
			b.WriteString(st.DataU.Render("U"))
		case 'D':
			b.WriteString(st.DataD.Render("D"))
		case 'R':
			b.WriteString(st.DataR.Render("R"))
		case 'S':
			b.WriteString(st.DataS.Render("S"))
		case 'C':
			b.WriteString(st.DataC.Render("C"))
		default:
			b.WriteByte(data[i])
		}
	}
	return b.String()
}

// truncateStyled cuts s to at most width display cells, never counting ANSI
// SGR escape bytes toward the width and never splitting a grapheme.
// Plain text contains no escapes; lipgloss only emits SGR sequences here.
// When the cut lands inside a colored fragment, the trailing \x1b[0m that
// closed it is dropped along with the rest of the line — a reset is
// appended whenever an SGR sequence would otherwise stay open, so no color
// leaks past the cut.
func truncateStyled(s string, width int) string {
	if width <= 0 {
		return s
	}
	var b strings.Builder
	w := 0
	open := false // an SGR sequence is in effect (opened, not yet reset)
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			j := i + 1
			for j < len(s) && s[j] != 'm' {
				j++
			}
			if j < len(s) {
				j++
				seq := s[i:j]
				b.WriteString(seq)
				open = seq != "\x1b[0m"
				i = j
				continue
			}
			j = i + 1 // malformed: copy the ESC alone
			b.WriteString(s[i:j])
			i = j
			continue
		}
		if w >= width {
			if open {
				b.WriteString("\x1b[0m")
			}
			break
		}
		cluster, cells := s[i:i+1], 1
		if s[i] >= utf8.RuneSelf {
			cluster, cells = ansi.FirstGraphemeCluster(s[i:], ansi.GraphemeWidth)
		}
		if w+cells > width {
			if open {
				b.WriteString("\x1b[0m")
			}
			b.WriteString(strings.Repeat(" ", width-w))
			break
		}
		b.WriteString(cluster)
		w += cells
		i += len(cluster)
	}
	return b.String()
}

// FormatCount renders a count with thousands separators ("1234567" ->
// "1,234,567"): the shared recap formatter, moved here from cmd/sfu's TUI
// (item 32, 2026-12-03) so the multiline monitor table and the command-side
// TUI/badge/exit-summary surfaces group identically. Sub-1000 values are
// returned unchanged.
func FormatCount(n int64) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	sign := ""
	if s[0] == '-' {
		sign = "-"
		s = s[1:]
	}
	first := len(s) % 3
	if first == 0 {
		first = 3
	}
	var b strings.Builder
	b.WriteString(sign)
	b.WriteString(s[:first])
	for i := first; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// humanBytes formats a byte count for the table's size column. Mirrors the
// identical helpers in internal/ulpengine and cmd/sfu's TUI; kept local so
// the table never depends on the engine's or the command's display code.
func humanBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	v := float64(n)
	u := 0
	// roll to next unit at 1000 (not 1024) so display never exceeds 8 chars
	for v >= 1000 && u < len(units)-1 {
		v /= 1024
		u++
	}
	return fmt.Sprintf("%.1f %s", v, units[u])
}

// Fingerprint summarizes the table's stable state — every row field except
// the live pct and step label — so a -monitor session on a PIPE (no
// alt-screen TUI) can print one plain snapshot per actual state change
// instead of one per tick: a RUNNING row's moving percentage or step label
// never changes the fingerprint, a new row or a status transition always
// does.
func (t *Table) Fingerprint() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var b strings.Builder
	for _, rw := range t.rows {
		fmt.Fprintf(&b, "%d/%d/%d/%s/%d/%d/%d/%d/%d/%d/%q|",
			rw.started.UnixNano(), rw.files, rw.size, rw.status, rw.u, rw.d, rw.r, rw.s, rw.ck, rw.elapsed, rw.reason)
	}
	return b.String()
}

// StabilityGate is the shared "file stopped changing" guard for -monitor
// ingestion: a file is only ingested once its (size, mtime) has been seen
// unchanged for at least the window, so a file mid-write is not grabbed.
type StabilityGate struct {
	mu     sync.Mutex
	window time.Duration
	pend   map[string]observation
}

// observation is the last seen (size, mtime) of a pending file and when
// that pair was first observed unchanged.
type observation struct {
	size   int64
	mtime  time.Time
	seenAt time.Time
}

// NewStabilityGate returns a gate requiring observations to be stable for
// the given window (3s at the -monitor call site).
func NewStabilityGate(window time.Duration) *StabilityGate {
	return &StabilityGate{window: window, pend: map[string]observation{}}
}

// Ready reports whether path may be ingested: true iff its current
// (size, mtime) matches the previous observation AND that observation is
// at least window old. Otherwise the observation is recorded (or reset,
// when the stat changed) and false is returned. The first sighting of any
// file is always false. Stable state is kept until Forget so repeated Ready
// calls for an un-ingested file stay true.
func (g *StabilityGate) Ready(path string, size int64, mtime time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now()
	prev, ok := g.pend[path]
	if !ok {
		g.pend[path] = observation{size: size, mtime: mtime, seenAt: now}
		return false
	}
	if prev.size != size || !prev.mtime.Equal(mtime) {
		// stat changed: reset the stability window around the new pair
		g.pend[path] = observation{size: size, mtime: mtime, seenAt: now}
		return false
	}
	return now.Sub(prev.seenAt) >= g.window
}

// Forget drops the pending state for path after the file has been ingested
// (or skipped), so a future reappearance is treated as a fresh sighting.
func (g *StabilityGate) Forget(path string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.pend, path)
}
