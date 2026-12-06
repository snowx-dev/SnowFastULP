//go:build unix

package main

// ptyScreenModel is the sfl twin of cmd/sfu's miniTerm, scoped to what the
// frame-diff round's re-pinned pty pins need: replay the binary's alt-screen
// output into a line grid and snapshot the screen after every emitted frame.
// The binary emits full frames and — since the frame-diff round — minimal
// diff fragments (unchanged rows untouched, changed rows positioned by an
// explicit CUP), each bracketed by the synchronized-update pair; both shapes
// replay identically because the model implements the escapes the binary
// writes, not one frame's byte shape.

import (
	"strconv"
	"strings"
	"sync"
)

type ptyScreenModel struct {
	mu                 sync.Mutex
	w, h               int
	primary            [][]rune
	alt                [][]rune
	rows               [][]rune
	inAlt              bool
	row, col           int
	savedRow, savedCol int
	saved              bool
}

func newPtyScreenModel(w, h int) *ptyScreenModel {
	m := &ptyScreenModel{w: w, h: h}
	m.primary = m.blank()
	m.alt = m.blank()
	m.rows = m.primary
	return m
}

func (m *ptyScreenModel) blank() [][]rune {
	rows := make([][]rune, m.h)
	for i := range rows {
		rows[i] = []rune(strings.Repeat(" ", m.w))
	}
	return rows
}

func (m *ptyScreenModel) put(r rune) {
	if m.col >= m.w {
		m.col = 0
		m.lf()
	}
	if m.row >= m.h {
		m.row = m.h - 1
	}
	m.rows[m.row][m.col] = r
	m.col++
}

func (m *ptyScreenModel) lf() {
	m.row++
	if m.row >= m.h {
		m.row = m.h - 1
		copy(m.rows, m.rows[1:])
		m.rows[m.h-1] = []rune(strings.Repeat(" ", m.w))
	}
}

func (m *ptyScreenModel) eraseBelow() {
	for c := m.col; c < m.w; c++ {
		m.rows[m.row][c] = ' '
	}
	for i := m.row + 1; i < m.h; i++ {
		m.rows[i] = []rune(strings.Repeat(" ", m.w))
	}
}

// screen renders the active buffer, trailing spaces trimmed per row.
func (m *ptyScreenModel) screen() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	for _, r := range m.rows {
		b.WriteString(strings.TrimRight(string(r), " "))
		b.WriteByte('\n')
	}
	return b.String()
}

// feed renders one chunk of the terminal's output stream. Only the sequences
// the binary actually writes are modeled; SGR and the DEC 2026 pair are
// styling/presentation-only. The ?1049 arm is the defective class (buffers
// switch, cursor does not restore) exactly like cmd/sfu's miniTerm.
func (m *ptyScreenModel) feed(s string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if r != '\x1b' {
			switch r {
			case '\r':
				m.col = 0
			case '\n':
				m.lf()
			default:
				if r >= ' ' {
					m.put(r)
				}
			}
			continue
		}
		if i+1 >= len(rs) {
			return
		}
		switch rs[i+1] {
		case '[': // CSI: params + final byte
			j := i + 2
			for j < len(rs) && (rs[j] < 0x40 || rs[j] > 0x7e) {
				j++
			}
			if j >= len(rs) {
				return
			}
			params, final := string(rs[i+2:j]), rs[j]
			i = j
			switch final {
			case 'H':
				rowN, colN := 1, 1
				if ps := strings.Split(params, ";"); params != "" {
					if len(ps) > 0 && ps[0] != "" {
						if n, err := strconv.Atoi(ps[0]); err == nil && n > 0 {
							rowN = n
						}
					}
					if len(ps) > 1 && ps[1] != "" {
						if n, err := strconv.Atoi(ps[1]); err == nil && n > 0 {
							colN = n
						}
					}
				}
				if rowN > m.h {
					rowN = m.h
				}
				if colN > m.w {
					colN = m.w
				}
				m.row, m.col = rowN-1, colN-1
			case 'J':
				m.eraseBelow()
			case 'K':
				for c := range m.rows[m.row] {
					m.rows[m.row][c] = ' '
				}
			case 'h':
				if params == "?1049" {
					m.inAlt = true
					m.alt = m.blank()
					m.rows = m.alt
				}
			case 'l':
				if params == "?1049" {
					m.inAlt = false
					m.rows = m.primary
				}
			}
		case '7': // DECSC
			m.savedRow, m.savedCol, m.saved = m.row, m.col, true
			i++
		case '8': // DECRC
			if m.saved {
				m.row, m.col = m.savedRow, m.savedCol
			}
			i++
		case ']': // OSC: skip to BEL or ST
			j := i + 2
			for j < len(rs) {
				if rs[j] == '\x07' {
					j++
					break
				}
				if rs[j] == '\x1b' && j+1 < len(rs) && rs[j+1] == '\\' {
					j += 2
					break
				}
				j++
			}
			i = j - 1
		}
	}
}

// chunkScreens replays the raw pty stream and returns the screen state after
// every emitted frame. Every emission — full frame or diff fragment — begins
// with cursorHome (ESC[H), so the stream is split there; the teardown bytes
// after the alt screen is left (?1049l: the exit prose and final table) are
// excluded so the snapshots cover only the live frame's lifetime.
func chunkScreens(raw string, w, h int) []string {
	if i := strings.Index(raw, "\x1b[?1049l"); i >= 0 {
		raw = raw[:i]
	}
	m := newPtyScreenModel(w, h)
	chunks := strings.Split(raw, "\x1b[H")
	var screens []string
	for i, chunk := range chunks {
		if i == 0 {
			m.feed(chunk) // the alt-enter prefix
			continue
		}
		m.feed("\x1b[H" + chunk)
		screens = append(screens, m.screen())
	}
	return screens
}
