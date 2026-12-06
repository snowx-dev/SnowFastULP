package pathdisp

import (
	"path/filepath"
	"strings"
)

// WrapSlash splits s into lines of at most width cells, preferring breaks
// after '/'. When no slash fits in the window, it hard-breaks at width.
// width < 1 returns s unchanged as a single line. Empty s yields nil.
func WrapSlash(s string, width int) []string {
	if s == "" {
		return nil
	}
	if width < 1 || len(s) <= width {
		return []string{s}
	}
	var out []string
	for len(s) > width {
		chunk := s[:width]
		idx := strings.LastIndexByte(chunk, '/')
		if idx <= 0 {
			out = append(out, chunk)
			s = s[width:]
			continue
		}
		out = append(out, s[:idx+1])
		s = s[idx+1:]
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

// Full returns a path suitable for a footer that must show the FULL path:
// the absolute form, never CWD-shortened. Parenthesized notes like
// "(nothing new)" pass through unchanged (ForDisplay parity).
func Full(path string) string {
	if path == "" || strings.HasPrefix(path, "(") {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}

// LeanPlain builds an unstyled lean footer: one label line, then each path
// run through ForDisplay and WrapSlash(pathWidth). Trailing spaces on label
// are trimmed (legacy "Output   " column padding).
func LeanPlain(label string, paths []string, pathWidth int) []string {
	out := []string{strings.TrimRight(label, " ")}
	for _, p := range paths {
		for _, line := range WrapSlash(ForDisplay(p), pathWidth) {
			out = append(out, line)
		}
	}
	return out
}

// LeanPlainFull is LeanPlain with each path rendered through Full (absolute,
// never CWD-shortened). The badge path footers use it: a bare/relative
// -badge target resolves under the CWD, and ForDisplay's CWD-relative
// shortening would collapse the summary's Badge row to the bare file name
// (owner ask, 2026-12-02 — the badge row always names the full path; the
// sibling Output/Issues/Envs footers keep the CWD-relative convention).
func LeanPlainFull(label string, paths []string, pathWidth int) []string {
	out := []string{strings.TrimRight(label, " ")}
	for _, p := range paths {
		for _, line := range WrapSlash(Full(p), pathWidth) {
			out = append(out, line)
		}
	}
	return out
}
