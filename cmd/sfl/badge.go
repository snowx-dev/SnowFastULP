package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/badge"
	"github.com/snowx-dev/SnowFastULP/internal/plural"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
	"github.com/snowx-dev/SnowFastULP/internal/tuistat"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// writeBadge renders the end-of-run -badge (PNG by default; a .svg target
// keeps the SVG master) from the same numbers the
// recap box shows — Input archives/nested, Lines parsed, Unique, Secrets
// (env/key FILES copied plus whole tdata dirs, per the counters' sflog
// semantics: EnvCopied = flat files, EnvDirsCopied = directories), the
// Removed bullets, and the Library box only
// when ingest ran — and writes it to path, returning the resolved output
// path ("" on failure). An existing directory or trailing `/` writes
// <dir>/badge-sfl.png (a .svg target keeps the SVG master), any other path is used verbatim. Failure is
// non-fatal: one stderr line, exit code unchanged.
func writeBadge(path, runStamp string, uniq int64, ok bool, stats sflog.ExtractStats,
	ingestRes *ulpengine.Resolved, ingestMet *ulpengine.Metrics, results []sflog.SourceResult, diagnostics ...io.Writer) string {
	slug := runStamp
	cred := int64(stats.Credentials)
	archives, nested := recapInputCounts(stats, results)
	inSegs := []badge.Seg{
		{Text: formatInt(archives), Kind: "cnt"},
		{Text: " " + plural.Noun(archives, "archive", "archives"), Kind: "mut"},
	}
	if nested > 0 {
		inSegs = append(inSegs,
			badge.Seg{Text: " · ", Kind: "mut"},
			badge.Seg{Text: formatInt(nested), Kind: "cnt"},
			badge.Seg{Text: " nested", Kind: "mut"})
	}
	rows := []badge.Row{
		{Label: "Input", Segs: inSegs},
		{Label: "Lines", Segs: []badge.Seg{{Text: formatInt(int(cred)), Kind: "ice"}}},
		{Label: "Unique", Segs: append(
			[]badge.Seg{{Text: formatInt(int(uniq)), Kind: "uniq"}},
			uniquePctSeg(uniq, cred)...,
		)},
		{Label: "Secrets", Segs: []badge.Seg{
			{Text: formatInt(stats.EnvCopied), Kind: "cnt"},
			{Text: " " + plural.Noun(stats.EnvCopied, "file", "files"), Kind: "mut"},
			{Text: " · ", Kind: "mut"},
			{Text: formatInt(stats.EnvDirsCopied), Kind: "cnt"},
			// "tdata" is a proper noun (the Telegram folder): never pluralized.
			{Text: " tdata", Kind: "mut"},
		}},
	}
	var bullets []badge.Bullet
	if dup := int64(stats.Duplicates); dup > 0 {
		bullets = append(bullets, badge.Bullet{
			Num: formatInt(int(dup)), Pct: sharePct(dup, cred), Text: "run dupes"})
	}
	var inLib int64
	if ingestMet != nil {
		inLib = ingestMet.LinesSkippedByDest.Load()
	}
	if inLib > 0 {
		bullets = append(bullets, badge.Bullet{
			Num: formatInt(int(inLib)), Pct: sharePct(inLib, cred), Text: "in library"})
	}
	if len(bullets) > 0 {
		rows = append(rows, badge.Row{Label: "Removed", Bullets: bullets})
	}
	var lib *badge.Library
	if ingestMet != nil {
		lib = &badge.Library{
			Value: formatInt(int(ingestLibraryLines(ingestRes, ingestMet))), Mut: "lines"}
	}
	target := badge.ResolveWriteTarget(path, "sfl", runStamp)
	// QR payload files: the run's whole source names (results carry the
	// top-level input paths, archives included).
	qrFiles := make([]string, len(results))
	for i, res := range results {
		qrFiles[i] = res.Path
	}
	if err := badge.Write(target, badge.Data{
		Tool: "sfl", OK: ok, Slug: slug, Rows: rows, Library: lib,
		QR: &badge.QR{Files: qrFiles},
	}); err != nil {
		var w io.Writer = os.Stderr
		if len(diagnostics) > 0 && diagnostics[0] != nil {
			w = diagnostics[0]
		}
		fmt.Fprintln(w, "badge: "+err.Error())
		return ""
	}
	return target
}

// uniquePctSeg is the muted unique-share segment " (NN.N%)" — ShareApprox
// semantics since 2026-11-28 (user decision: the badge ALWAYS shows the
// percentage — exact walls display plainly, near-walls carry "~" where
// ShareParen, and the recap at tui.go, suppress). Same sanity guards as
// ShareParen; non-degenerate output byte-identical to the old ShareParen form.
func uniquePctSeg(uniq, of int64) []badge.Seg {
	pct := tuistat.ShareApprox(uniq, of)
	if pct == "" {
		return nil
	}
	return []badge.Seg{{Text: pct, Kind: "mut"}}
}

// sharePct reduces tuistat.ShareApprox's " (62.0%)" (and its "~" near-wall
// variants, 2026-11-28) to the bare percent the badge Bullet template wraps
// in its own parentheses.
func sharePct(n, of int64) string {
	return strings.TrimSuffix(strings.TrimPrefix(tuistat.ShareApprox(n, of), " ("), ")")
}

// writeMonitorBadge renders the cumulative session badge for a -monitor
// session and writes it to path, returning the resolved PNG path and optional
// shiny GIF ("" on failure / ineligible). The session badge mirrors the
// session exit summary: Runs (the table's run-row count — one per
// poll-batch, FAILED and STOPPED rows included), Unique (no share paren),
// Envs (only when secrets > 0), Dupes, Removed, and Skipped (only when > 0).
// No Library box. Status is always OK: true. QR payload carries the basenames
// of all ingested units in completion order (an empty list — a row-only
// session with nothing ingested — renders no QR block, the internal/badge
// empty-Files omit).
func writeMonitorBadge(path string, totals *monitorTotals, runs int, runStamp string, diagnostics ...io.Writer) (pngPath, shinyPath string) {
	if strings.TrimSpace(path) == "" || totals == nil {
		return "", ""
	}
	u, d, r, skipped, env, _ := totals.snapshot()
	if runs <= 0 {
		return "", ""
	}
	if runStamp == "" {
		id, err := ulpengine.NewRunID()
		if err != nil {
			var w io.Writer = os.Stderr
			if len(diagnostics) > 0 && diagnostics[0] != nil {
				w = diagnostics[0]
			}
			fmt.Fprintln(w, "badge: "+err.Error())
			return "", ""
		}
		runStamp = ulpengine.RunStamp(time.Now(), id)
	}

	rows := []badge.Row{
		{Label: "Runs", Segs: []badge.Seg{{Text: formatInt(int(runs)), Kind: "cnt"}}},
		{Label: "Unique", Segs: []badge.Seg{{Text: formatInt(int(u)), Kind: "uniq"}}},
	}
	if env.secrets() > 0 {
		envSegs := []badge.Seg{
			{Text: formatInt(int(env.copied)), Kind: "cnt"},
			{Text: " copied", Kind: "mut"},
		}
		if env.deduped > 0 {
			envSegs = append(envSegs,
				badge.Seg{Text: " · ", Kind: "mut"},
				badge.Seg{Text: formatInt(int(env.deduped)), Kind: "cnt"},
				badge.Seg{Text: " dupes", Kind: "mut"},
			)
		}
		if env.dirs > 0 {
			envSegs = append(envSegs,
				badge.Seg{Text: " · ", Kind: "mut"},
				badge.Seg{Text: formatInt(int(env.dirs)), Kind: "cnt"},
				// "tdata" is a proper noun (the Telegram folder): never pluralized.
				badge.Seg{Text: " tdata", Kind: "mut"},
			)
		}
		rows = append(rows, badge.Row{Label: "Envs", Segs: envSegs})
	}
	remSegs := []badge.Seg{
		{Text: formatInt(int(d + r)), Kind: "cnt"},
		{Text: " " + plural.Noun(int(d+r), "line", "lines"), Kind: "mut"},
	}
	if r > 0 {
		remSegs = append(remSegs,
			badge.Seg{Text: " · ", Kind: "mut"},
			badge.Seg{Text: formatInt(int(r)), Kind: "cnt"},
			badge.Seg{Text: " rejected", Kind: "mut"},
		)
	}
	rows = append(rows,
		badge.Row{Label: "Dupes", Segs: []badge.Seg{{Text: formatInt(int(d)), Kind: "cnt"}}},
		badge.Row{Label: "Removed", Segs: remSegs},
	)
	if skipped > 0 {
		rows = append(rows, badge.Row{Label: "Skipped", Segs: []badge.Seg{{Text: formatInt(int(skipped)), Kind: "cnt"}}})
	}

	target := badge.ResolveWriteTarget(path, "sfl", runStamp)
	qrFiles := totals.namesSnapshot()
	if err := badge.Write(target, badge.Data{
		Tool: "sfl", OK: true, Slug: runStamp, Rows: rows, Library: nil,
		QR: &badge.QR{Files: qrFiles},
	}); err != nil {
		var w io.Writer = os.Stderr
		if len(diagnostics) > 0 && diagnostics[0] != nil {
			w = diagnostics[0]
		}
		fmt.Fprintln(w, "badge: "+err.Error())
		return "", ""
	}
	var diag io.Writer
	if len(diagnostics) > 0 {
		diag = diagnostics[0]
	}
	return target, badge.MaybeWriteShiny(diag, target, u, u+d)
}
