//go:build unix

package main

// chunkScreens replays the raw pty stream through the miniTerm screen model
// and returns the screen state after every emitted frame. Every emission —
// full frame or diff fragment — begins with cursorHome (ESC[H), so the stream
// is split there; the teardown bytes after the alt screen is left (?1049l:
// the exit prose and final table) are excluded so the snapshots cover only
// the live frame's lifetime.

import "strings"

func chunkScreens(raw string, w, h int) []string {
	if i := strings.Index(raw, "\x1b[?1049l"); i >= 0 {
		raw = raw[:i]
	}
	// Item-64 (d): the teardown's in-alt-buffer clear now lands BEFORE
	// ?1049l, inside the previously retained span — the close stream opens
	// with the reset-scroll + show-cursor pair, so cut there too, or the
	// ED2 rides the last real frame's chunk and the model erases the
	// state that frame just rendered (blank trailing states).
	if i := strings.LastIndex(raw, "\x1b[r\x1b[?25h"); i >= 0 {
		raw = raw[:i]
	}
	m := newMiniTerm(w, h)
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
