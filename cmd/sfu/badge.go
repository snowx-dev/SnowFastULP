package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/badge"
	"github.com/snowx-dev/SnowFastULP/internal/plural"
	"github.com/snowx-dev/SnowFastULP/internal/tuistat"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// writeRunBadge renders the -badge target for the finished run and returns
// the resolved PNG path and optional shiny GIF ("" on failure / ineligible).
// Non-fatal per the badge contract: one warning on the run's diagnostic
// writer, exit code unchanged — the in-scope writer (os.Stderr one-shot; the
// monitor's diagnostic channel otherwise) so a badge failure can never paint
// prose onto the live frame (round-13 review lane C). dir-hint order matches
// -o: trailing '/' or existing directory → <dir>/badge-sfu-<runStamp>.png
// (a .svg target keeps the SVG master). runStamp is the run's one shared
// stamp, the same one the usage-time guard resolves with.
func writeRunBadge(diag io.Writer, target, runStamp string, ok bool, m *ulpengine.Metrics, r *ulpengine.Resolved) (pngPath, shinyPath string) {
	path := badge.ResolveWriteTarget(target, "sfu", runStamp)
	if err := badge.Write(path, buildBadgeData(runStamp, ok, m, r)); err != nil {
		fmt.Fprintf(diag, "badge: %v\n", err)
		return "", ""
	}
	return path, badge.MaybeWriteShiny(diag, path, m.LinesUnique.Load(), m.LinesAccepted.Load())
}

// writeMonitorBadge renders the cumulative session badge at monitor exit and
// returns the resolved PNG path and optional shiny GIF ("" on failure /
// ineligible). Non-fatal per the badge contract: one stderr warning, exit
// code unchanged.
func writeMonitorBadge(target string, tot *monTotals) (pngPath, shinyPath string) {
	runID, err := ulpengine.NewRunID()
	if err != nil {
		fmt.Fprintf(os.Stderr, "badge: %v\n", err)
		return "", ""
	}
	stamp := ulpengine.RunStamp(time.Now(), runID)
	path := badge.ResolveWriteTarget(target, "sfu", stamp)
	if err := badge.Write(path, buildMonitorBadgeData(stamp, tot)); err != nil {
		fmt.Fprintf(os.Stderr, "badge: %v\n", err)
		return "", ""
	}
	_, _, u, d, _, _ := tot.get()
	return path, badge.MaybeWriteShiny(os.Stderr, path, u, u+d)
}

// buildMonitorBadgeData maps the monitor session summary's values onto the
// session badge rows, mirroring monitorExitSummaryLines. Status is always OK:
// true (✓ COMPLETE) per the session badge contract.
func buildMonitorBadgeData(slug string, tot *monTotals) badge.Data {
	batches, runs, u, d, r, skipped := tot.get()
	runSegs := []badge.Seg{
		{Text: formatCount(batches), Kind: "cnt"},
		{Text: plural.Noun(int(batches), " run", " runs") + " · ", Kind: "mut"},
		{Text: formatCount(runs), Kind: "cnt"},
		{Text: plural.Noun(int(runs), " file ingested", " files ingested"), Kind: "mut"},
	}
	if skipped > 0 {
		runSegs = append(runSegs,
			badge.Seg{Text: " · ", Kind: "mut"},
			badge.Seg{Text: formatCount(skipped), Kind: "cnt"},
			badge.Seg{Text: " " + plural.Noun(int(skipped), "file", "files") + " skipped", Kind: "mut"},
		)
	}

	accepted := u + d
	uniqSegs := []badge.Seg{
		{Text: formatCount(u), Kind: "uniq"},
	}
	if pct := tuistat.ShareParen(u, accepted); pct != "" {
		uniqSegs = append(uniqSegs, badge.Seg{Text: pct, Kind: "mut"})
	}
	uniqSegs = append(uniqSegs, badge.Seg{Text: " " + plural.Noun(int(u), "entry", "entries"), Kind: "mut"})

	rows := []badge.Row{
		{Label: "Runs", Segs: runSegs},
		{Label: "Unique", Segs: uniqSegs},
	}

	var bullets []badge.Bullet
	if r > 0 {
		bullets = append(bullets, badge.Bullet{
			Num:  formatCount(r),
			Pct:  sharePct(r, accepted+r),
			Text: "rejected",
		})
	}
	if d > 0 {
		// same read-equivalent (accepted+r) as the rejected bullet —
		// recap-parity with monitorExitSummaryLines (2026-12-01).
		bullets = append(bullets, badge.Bullet{
			Num:  formatCount(d),
			Pct:  sharePct(d, accepted+r),
			Text: "duplicates",
		})
	}
	if len(bullets) > 0 {
		rows = append(rows, badge.Row{Label: "Removed", Bullets: bullets})
	}

	data := badge.Data{
		Tool: "sfu",
		OK:   true,
		Slug: slug,
		Rows: rows,
		QR:   &badge.QR{Files: tot.unitPaths()},
	}
	if libTotal, libOD := tot.library(); libOD {
		data.Library = &badge.Library{Value: formatCount(libTotal), Mut: "lines"}
	}
	return data
}

// buildBadgeData maps the final summary's values onto the badge rows. Same
// sources as renderDoneLines: dup = accepted - unique - library hits. Every
// Removed bullet mirrors the recap's own denominator: LinesRead (2026-12-01
// owner decision, all three; before that only rejected did, 2026-11-27 —
// dupes/in-library used accepted). LinesRead equals accepted+rejected at the
// increment sites, reused not re-derived. The Unique row keeps its accepted
// share (2026-11-27 mirror decision, pinned below). Order matches the
// monitor badge: rejected → run dupes → in library.
func buildBadgeData(slug string, ok bool, m *ulpengine.Metrics, r *ulpengine.Resolved) badge.Data {
	accepted := m.LinesAccepted.Load()
	uniq := m.LinesUnique.Load()
	skippedByDest := m.LinesSkippedByDest.Load()
	rejected := m.LinesRejected.Load()
	read := m.LinesRead.Load()
	dup := accepted - uniq - skippedByDest
	if dup < 0 {
		dup = 0
	}

	rows := []badge.Row{
		{Label: "Input", Segs: []badge.Seg{
			{Text: humanBytes(r.TotalInputs), Kind: "byt"},
			{Text: fmt.Sprintf(" · %d %s", r.InputFileCount, plural.Noun(r.InputFileCount, "file", "files")), Kind: "mut"},
		}},
		{Label: "Lines", Segs: []badge.Seg{{Text: formatCount(m.LinesRead.Load()), Kind: "cntm"}}}, // round 16: light grey, was cyan ice
		{Label: "Unique", Segs: append(
			[]badge.Seg{{Text: formatCount(uniq), Kind: "uniq"}},
			// Unique share mirrors the recap's own denominator (accepted —
			// tui.go ShareParen(uniq, accepted)), the mirror rule. 2026-11-27:
			// was LinesRead, which diverged from the recap on the same run
			// (badge 12.5% vs recap 16.7%). Always shows via ShareApprox
			// (2026-11-28, user decision): degenerate walls carry "~" where
			// the recap suppresses.
			uniqueApproxSeg(uniq, accepted)...,
		)},
	}

	var bullets []badge.Bullet
	if rejected > 0 {
		bullets = append(bullets, badge.Bullet{
			Num: formatCount(rejected), Pct: sharePctApprox(rejected, read), Text: "rejected",
		})
	}
	if dup > 0 {
		// run dupes / in library mirror the recap's 2026-12-01 shape: both
		// share LinesRead with rejected (was accepted — the mixed trio that
		// summed to 119.7% on the owner's QA run).
		bullets = append(bullets, badge.Bullet{
			Num: formatCount(dup), Pct: sharePctApprox(dup, read), Text: "run dupes",
		})
	}
	if skippedByDest > 0 {
		bullets = append(bullets, badge.Bullet{
			Num: formatCount(skippedByDest), Pct: sharePctApprox(skippedByDest, read), Text: "in library",
		})
	}
	if len(bullets) > 0 {
		rows = append(rows, badge.Row{Label: "Removed", Bullets: bullets})
	}

	d := badge.Data{Tool: "sfu", OK: ok, Slug: slug, Rows: rows,
		QR: &badge.QR{Files: r.Cfg.Inputs}}
	// Library box only when library ingest ran (-od / -odr); a plain -o run
	// has no library behind it.
	if r.OdResult != nil {
		d.Library = &badge.Library{Value: formatCount(libraryLineCountTotal(r, m)), Mut: "lines"}
	}
	return d
}

// uniquePctSeg is the muted unique-share segment " (NN.N%)" (ShareParen
// semantics, same as the Removed bullets: omitted for a zero denominator and
// for the degenerate 0%/100% shares) — 2026-11-24 round 2. SESSION-badge only:
// recap-parity. The end-of-run badge uses uniqueApproxSeg (2026-11-28).
func uniquePctSeg(uniq, of int64) []badge.Seg {
	pct := tuistat.ShareParen(uniq, of)
	if pct == "" {
		return nil
	}
	return []badge.Seg{{Text: pct, Kind: "mut"}}
}

// sharePct strips ShareParen's " (n%)" wrapper down to the bare share the
// badge Bullet renders inside its own parens; empty stays empty (no parens).
// SESSION-badge only: recap-parity. The end-of-run badge uses sharePctApprox.
func sharePct(n, of int64) string {
	s := tuistat.ShareParen(n, of)
	if s == "" {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(s, " ("), ")")
}

// sharePctApprox/uniqueApproxSeg are the END-OF-RUN badge's always-show share
// variants (2026-11-28, user decision: the badge always shows the percentage):
// tuistat.ShareApprox — exact walls display plainly, near-walls carry "~"
// where ShareParen (and the recap) suppress. Same strip logic as sharePct.
func sharePctApprox(n, of int64) string {
	s := tuistat.ShareApprox(n, of)
	if s == "" {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(s, " ("), ")")
}

func uniqueApproxSeg(uniq, of int64) []badge.Seg {
	pct := tuistat.ShareApprox(uniq, of)
	if pct == "" {
		return nil
	}
	return []badge.Seg{{Text: pct, Kind: "mut"}}
}
