package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/badge"
	"github.com/snowx-dev/SnowFastULP/internal/search"
)

// writeBadgeIfWanted fires the end-of-run -badge (PNG by default; a .svg
// target keeps the SVG master) when the flag is set and
// returns the resolved output path ("" when off or on failure). stamp is the
// run's one shared stamp (minted once in main next to started): it names the
// badge file AND is the card slug — same run identity everywhere.
// ring carries the run's captured result lines (the QR payload source, round
// 10). The
// badge itself always renders ✓ COMPLETE — a search's hits-so-far are
// valid output and sfs has no partial state worth a badge (2026-11-23 user
// decision; the partial exit code stays in the terminal/json streams).
// debugBasePath is the -debug log's predictable CWD path (the file itself
// creates exclusively, but a -badge or -json target spelling its name would
// race it for the path — both guards protect it).
func debugBasePath(started time.Time, cwd string) string {
	return filepath.Join(cwd, "sfs-debug-"+debugStamp(started)+".log")
}

// sfsBadgeProtected is the badge guard's protected set: the search root,
// the loaded config, the -f patterns file, the -o output, the -json
// target, the predictable -debug log, and every reserved output path.
// ONE helper feeds both guard sites so the two lists cannot drift (the
// conventions rule sfu's badge lists taught twice); the -json guard's
// refusals must all be covered (TestBadgeProtectedCoversJSONGuard).
func sfsBadgeProtected(root, cfgPath, patternsFile, outFile, jsonTarget, debugLog string, reserved ...string) []string {
	protected := make([]string, 0, 6+len(reserved))
	for _, p := range []string{root, cfgPath, patternsFile, outFile, jsonTarget, debugLog} {
		if p != "" && p != "-" {
			protected = append(protected, p)
		}
	}
	return append(protected, reserved...)
}

func writeBadgeIfWanted(target, pattern string, m *search.Metrics, stamp string, ring *resultRing) string {
	if strings.TrimSpace(target) == "" {
		return ""
	}
	return writeRunBadge(stamp, pattern, m, target, ring)
}

// writeRunBadge renders the end-of-run badge from the same numbers the
// summary shows — Search (the pattern text), Hits, Scanned (total LINES,
// not bytes: explicit design decision overriding the TUI's bytes row) — and
// writes it to path,
// returning the resolved output path ("" on failure). An existing directory
// or trailing `/` writes <dir>/badge-sfs-<stamp>.png, any other path is used
// verbatim (a .svg path keeps the SVG master). Failure is non-fatal: one
// stderr line, exit code unchanged.
func writeRunBadge(slug, pattern string, m *search.Metrics, target string, ring *resultRing) string {
	path := badge.ResolveWriteTarget(target, "sfs", slug)
	rows := []badge.Row{
		{Label: "Search", Segs: []badge.Seg{{Text: pattern, Kind: "plain"}}},
		{Label: "Hits", Segs: []badge.Seg{{Text: formatCount(m.Hits.Load()), Kind: "cnt"}}},
		{Label: "Scanned", Segs: []badge.Seg{
			{Text: formatCompactCount(m.LinesScanned.Load()), Kind: "byt"},
			{Text: " lines", Kind: "mut"},
		}},
	}
	// OK is always true: sfs has no partial state (2026-11-23 user decision)
	// — the partial exit code is terminal/json-stream only, never the badge.
	// QR payload (round 10, 2026-11-26): the run's RESULT LINES (the lines
	// written to -o/-stats output), NOT the input archive names — supersedes
	// the round-4 basenames-only payload for sfs (sfu/sfl keep basenames).
	// Zero hits → no lines → no QR block.
	var qr *badge.QR
	if ring != nil && ring.total > 0 {
		qr = &badge.QR{Lines: ring.lines, Total: ring.total}
	}
	if err := badge.Write(path, badge.Data{
		Tool: "sfs", OK: true, Slug: slug, Rows: rows, QR: qr,
	}); err != nil {
		// badge.Write errors already carry the "badge: " prefix.
		fmt.Fprintln(os.Stderr, err.Error())
		return ""
	}
	return path
}

// resultRing holds the run's captured result lines for the badge QR payload
// (2026-11-26 round 10): the first badgeQRLineCap lines AS WRITTEN (the
// exact output text, post -clean/-combo) plus the total written count for
// the "+N more" marker. Attached as an observer on the run's hit writers, so
// it captures every mode (stream/tee/-o file/-stats/-f per-term). Only the
// drain goroutine calls add; main reads after run() returns.
const badgeQRLineCap = 8

type resultRing struct {
	lines []string
	total int
}

func (r *resultRing) add(line string) {
	r.total++
	if len(r.lines) < badgeQRLineCap {
		r.lines = append(r.lines, line)
	}
}

// compact K/M/B/T for badge Scanned at billion scale; sub-million values keep
// formatCount commas for precision. Mirrors cmd/sfu's helper (cmd packages
// cannot import each other).
const compactCountThreshold = 1_000_000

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
