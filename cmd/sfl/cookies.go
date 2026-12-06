package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// cookieDestDir returns the directory the cookie sidecars land in: the
// classic output dir, else the library root under -od (durable — never the
// -od staging workDir that sink.cleanup() removes), else the CWD. Same dest
// chain as resolveEnvDir.
// tsvEsc escapes the TSV sidecars path-derived fields: literal backslashes
// FIRST, then tab/LF/CR (item 6, 2026-11-30 owner). Order is what keeps a
// literal backslash-t text and a real tab distinct and the field invertible.
var tsvEsc = strings.NewReplacer("\\", "\\\\", "\t", "\\t", "\n", "\\n", "\r", "\\r")

func cookieDestDir(cfg runConfig) string {
	switch {
	case cfg.OutputDir != "":
		return cfg.OutputDir
	case cfg.LibraryDir != "":
		return cfg.LibraryDir
	default:
		return "."
	}
}

// cookieOutputPath predicts a sidecar path in CreateArtifactFile's base
// spelling, computed without creating anything — collision guards (badge,
// -json) compare against it before the sink opens, like classicOutputPath.
// CreateArtifactFile's `_2` O_EXCL fallback can shift the final name; the
// actual paths ride historyOutputs/protected after the write.
func cookieOutputPath(cfg runConfig, kind string) string {
	return filepath.Join(cookieDestDir(cfg), "sfl_"+cfg.RunStamp+"_"+kind+".txt")
}

// cookieDomainLines reads the -cookies domain list (one domain per line;
// blank and '#' lines are ignored by the filter). A read failure after the
// argv validation is a run-level fatal.
func cookieDomainLines(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("cookies: %w", err)
	}
	// A UTF-8 BOM on the first line must not make the first domain inert
	// (the filter's suffix match can never match a BOM-prefixed token).
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))
	return strings.Split(string(b), "\n"), nil
}

// cookieCoverage splits the filter's entries into those hit by ≥1 kept row
// and the silent rest, re-matching each kept row's host through the filter
// (first-entry semantics, same predicate as the match itself) — a pure read,
// no engine state. Order follows the list.
func cookieCoverage(filter *sflog.CookieDomainFilter, rows []sflog.CookieRow) (hit, silent []string) {
	hits := make(map[string]struct{}, len(rows))
	for _, r := range rows {
		if d, ok := filter.MatchEntry(r.Domain); ok {
			hits[d] = struct{}{}
		}
	}
	for _, d := range filter.Domains() {
		if _, ok := hits[d]; ok {
			hit = append(hit, d)
		} else {
			silent = append(silent, d)
		}
	}
	return hit, silent
}

// writeCookieOutputs ships the run's cookie sidecars on the committed path.
// Dry-run and zero-match runs write nothing (lazy — no dir, no file), and
// victims.txt only when at least one matched victim exists. The actual
// paths join the sink's protected set (-del) and are returned for the
// recorded-outputs set (historyOutputs → -monitor exclude). Must run only
// after finalize/ingest committed and the post-ingest signal check.
//
// Sidecars: the raw 7-column cookies TSV, the matched victims TSV (with the
// matched-domain set as a 6th column), and the ADDITIVE fold-up summary
// (cookie_domains) that groups the kept rows under the -cookies list entry
// that matched — the raw file stays untouched for existing grep workflows.
func writeCookieOutputs(cfg runConfig, eng *sflog.Engine, snk *sink) ([]string, error) {
	if cfg.Cookies == "" || cfg.DryRun || cfg.RunStamp == "" {
		return nil, nil
	}
	rows := eng.CookieRows()
	if len(rows) == 0 {
		return nil, nil
	}
	dir := cookieDestDir(cfg)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create cookie output dir: %w", err)
	}
	cookiesFile, cookiesPath, err := ulpengine.CreateArtifactFile(dir, "sfl_"+cfg.RunStamp+"_cookies", ".txt", 0o644)
	if err != nil {
		return nil, fmt.Errorf("create cookie output: %w", err)
	}
	written := []string{cookiesPath}
	cleanup := func() {
		for _, p := range written {
			_ = os.Remove(p)
		}
	}
	// Path-derived fields (victim folder, browser/profile attribution)
	// may carry tabs/newlines/backslashes legal inside archive member
	// names; escape them so they cannot break the TSV schema of
	// a whole row (verdict round rec 3; item 6 follow-up 2026-11-30).
	// tsvEsc escapes literal backslashes FIRST, then tab/LF/CR — the other
	// order makes a literal "	" text and a real tab collapse to the same
	// field and the sidecar stops being invertible.
	//
	// 12-column schema (item 92): the first 7 columns are byte-identical to
	// the pre-item-92 shape (prefix compatibility — 7-col consumers and the
	// pinned tests keep working); path/secure/httpOnly/host_only/capture
	// append after expiry, one migration, documented in README and the
	// -cookie-jar sidecar's header. Booleans render lowercase true/false.
	// The raw source fields (path, secure) cannot contain tabs (parse
	// required exactly 7 tab columns) and stay unescaped, like name/value.
	esc := tsvEsc
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%s	%s	%s	%s	%s	%s	%s	%s	%s	%s	%s	%s\n",
			esc.Replace(r.Victim), r.Domain, esc.Replace(r.Browser), esc.Replace(r.Profile),
			r.Name, r.Value, r.Expiry, r.Path, r.Secure,
			boolTF(r.HTTPOnly), boolTF(r.HostOnly), r.Capture)
	}
	if _, err := cookiesFile.WriteString(b.String()); err != nil {
		_ = cookiesFile.Close()
		cleanup()
		return nil, fmt.Errorf("write cookie output: %w", err)
	}
	if err := cookiesFile.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("write cookie output: %w", err)
	}
	// Fold each kept row's host to the -cookies list entry that claimed it
	// (MatchEntry's first-entry semantics): the per-victim matched-domain
	// set (victims.txt column) and the per-entry fold-up both read from it.
	entryByVictim := map[string]map[string]struct{}{}
	entryRows := map[string]int{}
	entryVictims := map[string]map[string]struct{}{}
	filter := eng.CookieFilter
	for _, r := range rows {
		d, ok := filter.MatchEntry(r.Domain)
		if !ok {
			continue // unreachable: kept rows matched the filter
		}
		set, ok := entryByVictim[r.Victim]
		if !ok {
			set = map[string]struct{}{}
			entryByVictim[r.Victim] = set
		}
		set[d] = struct{}{}
		entryRows[d]++
		vs, ok := entryVictims[d]
		if !ok {
			vs = map[string]struct{}{}
			entryVictims[d] = vs
		}
		vs[r.Victim] = struct{}{}
	}
	// victims.txt renders off the same unit the recap's victims count uses
	// (item-56 D1, 2026-12-01): one row per MATCHED victim BASE with its
	// deterministic per-base sysinfo winner (eng.MatchedVictimRows), so
	// recap count and sidecar rows always agree — two archives of one
	// machine are one row, and two machines sharing a folder base across
	// archives render one row too (the recap already counts bases).
	baseVictims := eng.MatchedVictimRows()
	matchedVictims := make([]sflog.CookieVictim, 0, len(baseVictims))
	for _, v := range baseVictims {
		matchedVictims = append(matchedVictims, v)
	}
	// Deterministic row order: the map iterates in Go's randomized order
	// (R2-F2).
	sort.Slice(matchedVictims, func(i, j int) bool {
		return matchedVictims[i].Name < matchedVictims[j].Name
	})
	if len(matchedVictims) > 0 {
		victimsFile, victimsPath, err := ulpengine.CreateArtifactFile(dir, "sfl_"+cfg.RunStamp+"_victims", ".txt", 0o644)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("create cookie victims output: %w", err)
		}
		written = append(written, victimsPath)
		// v.Name is the same path-derived victim label the cookies
		// sidecar escapes — escape it identically so the two sidecars
		// stay joinable (verdict round rec 3). The 6th column is the
		// victim's matched-domain set (folded to the list entry,
		// derivable from the kept rows; item-56 fix 2026-12-01) — the
		// joined field goes through tsvEsc too, so no control character
		// inside a list entry can break the row.
		var vb strings.Builder
		for _, v := range matchedVictims {
			// D1: the victims row is one per base, so its matched-domain
			// set unions every rendered label of that base (the
			// renderedNames `base#N` collision suffixes ride separate
			// labels in the rows).
			domSet := map[string]struct{}{}
			for label, set := range entryByVictim {
				if label == v.Name || strings.HasPrefix(label, v.Name+"#") {
					for d := range set {
						domSet[d] = struct{}{}
					}
				}
			}
			domains := make([]string, 0, len(domSet))
			for d := range domSet {
				domains = append(domains, d)
			}
			sort.Strings(domains)
			fmt.Fprintf(&vb, "%s\t%s\t%s\t%s\t%s\t%s\n",
				esc.Replace(v.Name), v.IP, v.Country, v.HWID, v.Date,
				esc.Replace(strings.Join(domains, ",")))
		}
		if _, err := victimsFile.WriteString(vb.String()); err != nil {
			_ = victimsFile.Close()
			cleanup()
			return nil, fmt.Errorf("write cookie victims output: %w", err)
		}
		if err := victimsFile.Close(); err != nil {
			cleanup()
			return nil, fmt.Errorf("write cookie victims output: %w", err)
		}
	}
	// Fold-up summary (item-56 fix 2): one row per matched list entry —
	// every subdomain spelling folds under the listed registrable domain
	// (google.com, leading-dot hosts included). ADDITIVE grouping only:
	// the raw 7-column section above stays byte-identical to the pre-fold
	// shape, so existing grep/cut workflows on it keep working; the
	// summary lives in its own file instead of a header block because a
	// header listing domain names would pollute `grep <domain>` counts.
	entries := make([]string, 0, len(entryRows))
	for d := range entryRows {
		entries = append(entries, d)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entryRows[entries[i]] != entryRows[entries[j]] {
			return entryRows[entries[i]] > entryRows[entries[j]] // busier first
		}
		return entries[i] < entries[j]
	})
	domFile, domPath, err := ulpengine.CreateArtifactFile(dir, "sfl_"+cfg.RunStamp+"_cookie_domains", ".txt", 0o644)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("create cookie domains output: %w", err)
	}
	written = append(written, domPath)
	var db strings.Builder
	db.WriteString("# kept cookie rows folded to the -cookies list entry (subdomains and leading-dot hosts fold in)\n")
	db.WriteString("# domain\trows\tvictims\n")
	for _, d := range entries {
		fmt.Fprintf(&db, "%s\t%d\t%d\n", esc.Replace(d), entryRows[d], len(entryVictims[d]))
	}
	if _, err := domFile.WriteString(db.String()); err != nil {
		_ = domFile.Close()
		cleanup()
		return nil, fmt.Errorf("write cookie domains output: %w", err)
	}
	if err := domFile.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("write cookie domains output: %w", err)
	}
	// Opt-in one-cookie-jar-per-machine fold (item 92 ask 4): latest-capture-
	// wins per (victim, browser, profile, domain, name) over the SAME kept
	// rows the raw sidecar rendered. The raw TSV above is untouched either
	// way (invariance gate); the jar is an ADDITIONAL output. Without the
	// -cookie-jar flag nothing is written.
	if cfg.CookiesJar {
		jarFile, jarPath, err := ulpengine.CreateArtifactFile(dir, "sfl_"+cfg.RunStamp+"_cookie_jar", ".txt", 0o644)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("create cookie jar output: %w", err)
		}
		written = append(written, jarPath)
		if _, err := jarFile.WriteString(foldCookieJar(rows)); err != nil {
			_ = jarFile.Close()
			cleanup()
			return nil, fmt.Errorf("write cookie jar output: %w", err)
		}
		if err := jarFile.Close(); err != nil {
			cleanup()
			return nil, fmt.Errorf("write cookie jar output: %w", err)
		}
	}
	snk.protected = append(snk.protected, written...)
	return written, nil
}

// boolTF renders the sidecar's boolean convention: lowercase true/false
// (item 92 consensus pick, matching the TSV's plain style).
func boolTF(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// jarHeader is the -cookie-jar sidecar's header comment block (the raw
// cookies TSV stays header-less — grep-pollution ruling, cookies.go — but
// the jar file is new with no compat constraint, so the item-92 docs live
// here and in README).
const jarHeader = `# sfl cookie jar — one row per (victim, browser, profile, domain, name), latest capture wins.
# columns: victim, domain, browser, profile, name, value, expiry, path, secure, httpOnly, host_only, capture
#   (tab-separated; path-derived fields use the same backslash escaping as the raw cookies sidecar).
# booleans render lowercase true/false. httpOnly = the source row carried the #HttpOnly_ prefix (name kept verbatim).
#   host_only is best-effort: the source domain column had no leading dot; a bare domain MAY be a dot-dropping family — treat host_only as advisory.
#   capture is the archive member's declared mtime as unix seconds ("" when the archive header omitted it); archive-declared, never validated.
# capture ordinal / tie ladder (deterministic total order; same input always yields this file byte-identical):
#   1) greater capture mtime wins, present beats absent;
#   2) tie or both absent: greater per-archive member ordinal (later member in the same archive wins);
#   3) cross-archive: greater (archive display path, member path) byte-lex wins;
#   4) remaining full tie: greater value byte-lex.
# expiry semantics: "0" = session cookie; absurd values pass verbatim (no clamping — consumers clamp,
#   e.g. the browser 400-day cap); expired cookies are KEPT by design; sfl never validates expiry.
`

// foldCookieJar renders the opt-in jar fold: one full 12-column row per
// (victim, browser, profile, domain, name) key, the winner chosen by the
// header's tie ladder, rows sorted ascending byte-lex on the key (explicit
// sort — never map order). Determinism does not depend on arrival order:
// the engine's worker pool processes archives in parallel, so the ladder's
// cross-archive arm compares the archive display path byte-lex instead of
// arrival order.
func foldCookieJar(rows []sflog.CookieRow) string {
	type jarKey struct{ victim, browser, profile, domain, name string }
	best := make(map[jarKey]sflog.CookieRow, len(rows))
	for _, r := range rows {
		k := jarKey{r.Victim, r.Browser, r.Profile, r.Domain, r.Name}
		prev, ok := best[k]
		if !ok || jarWinner(r, prev) {
			best[k] = r
		}
	}
	keys := make([]jarKey, 0, len(best))
	for k := range best {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		return a.victim < b.victim || (a.victim == b.victim &&
			(a.browser < b.browser || (a.browser == b.browser &&
				(a.profile < b.profile || (a.profile == b.profile &&
					(a.domain < b.domain || (a.domain == b.domain && a.name < b.name)))))))
	})
	var b strings.Builder
	b.WriteString(jarHeader)
	for _, k := range keys {
		r := best[k]
		fmt.Fprintf(&b, "%s	%s	%s	%s	%s	%s	%s	%s	%s	%s	%s	%s\n",
			tsvEsc.Replace(r.Victim), r.Domain, tsvEsc.Replace(r.Browser), tsvEsc.Replace(r.Profile),
			r.Name, r.Value, r.Expiry, r.Path, r.Secure,
			boolTF(r.HTTPOnly), boolTF(r.HostOnly), r.Capture)
	}
	return b.String()
}

// jarWinner reports whether cand beats prev under the ladder: (1) greater
// capture mtime wins, present beats absent (numeric when both parse; ""
// sorts lowest); (2) tie or both absent: greater member ordinal, same
// archive only (ordinals are per-archive read order); (3) cross-archive:
// greater (archive display path, member path) byte-lex; (4) remaining full
// tie: greater value byte-lex.
func jarWinner(cand, prev sflog.CookieRow) bool {
	if cand.Capture != prev.Capture {
		ci, cerr := strconv.Atoi(cand.Capture)
		pi, perr := strconv.Atoi(prev.Capture)
		if cerr == nil && perr == nil {
			return ci > pi
		}
		return cand.Capture > prev.Capture
	}
	if cand.ArchivePath == prev.ArchivePath && cand.Ordinal != prev.Ordinal {
		return cand.Ordinal > prev.Ordinal
	}
	if cand.ArchivePath != prev.ArchivePath {
		return cand.ArchivePath > prev.ArchivePath
	}
	if cand.MemberPath != prev.MemberPath {
		return cand.MemberPath > prev.MemberPath
	}
	return cand.Value > prev.Value
}
