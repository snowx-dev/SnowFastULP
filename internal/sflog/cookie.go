package sflog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwaples/rardecode/v2"
	zipenc "github.com/yeka/zip"
)

// CookieRow is one extracted cookie session row (a BROWSER COOKIE TSV line
// whose domain matched the -cookies filter). Lane 2 renders these to
// sfl_<stamp>_cookies.txt. The first seven fields are the pinned 7-col
// prefix; Path/Secure/HTTPOnly/HostOnly/Capture APPEND after it (item 92,
// one-column-migration contract: first 7 columns stay byte-identical on a
// re-run of the same input). Ordinal/ArchivePath/MemberPath are fold-only
// provenance: they feed the -cookie-jar latest-wins ladder and are never
// rendered in any sidecar.
type CookieRow struct {
	Victim, Browser, Profile, Domain, Name, Value, Expiry string
	Path, Secure, Capture                                 string
	HTTPOnly, HostOnly                                    bool
	Ordinal                                               int
	ArchivePath, MemberPath                               string
}

// CookieVictim carries the sysinfo metadata collected for one victim dir.
// Lane 2 renders it to sfl_<stamp>_victims.txt.
type CookieVictim struct {
	Name, IP, Country, HWID, Date string
}

// CookieDomainFilter matches hosts against the user's domain-of-interest
// list with suffix semantics: a line matches when host equals the domain or
// ends in "."+domain. Lines are case-insensitive and a leading or trailing
// dot is tolerated (FQDN hosts); blank lines and '#' comments are ignored;
// exact duplicate entries are collapsed.
type CookieDomainFilter struct {
	domains []string
}

// NewCookieDomainFilter builds the filter from the raw file lines. nil is
// never returned: an empty list simply matches nothing (feature inert).
func NewCookieDomainFilter(lines []string) *CookieDomainFilter {
	f := &CookieDomainFilter{}
	seen := map[string]struct{}{}
	for _, line := range lines {
		d := strings.ToLower(strings.TrimSpace(line))
		if d == "" || strings.HasPrefix(d, "#") {
			continue
		}
		d = strings.TrimPrefix(d, ".")
		if d == "" {
			continue
		}
		if _, dup := seen[d]; dup {
			continue
		}
		seen[d] = struct{}{}
		f.domains = append(f.domains, d)
	}
	return f
}

// MatchEntry reports whether host (a cookie domain column value) is the
// domain or a subdomain of one of the filter's entries and returns the FIRST
// list entry that matched (the predicate's short-circuit arm), so report
// surfaces can fold a host's rows under the list entry that claimed them.
// Case-insensitive both ways; a single trailing dot (FQDN form) is trimmed
// from the host.
func (f *CookieDomainFilter) MatchEntry(host string) (string, bool) {
	if f == nil || len(f.domains) == 0 {
		return "", false
	}
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(h, ".")
	h = strings.TrimSuffix(h, ".")
	if h == "" {
		return "", false
	}
	for _, d := range f.domains {
		if h == d || strings.HasSuffix(h, "."+d) {
			return d, true
		}
	}
	return "", false
}

// Match reports whether host matches any filter entry (see MatchEntry).
func (f *CookieDomainFilter) Match(host string) bool {
	_, ok := f.MatchEntry(host)
	return ok
}

// Domains returns the filter's normalized entry list (leading dots trimmed,
// duplicates collapsed — see NewCookieDomainFilter).
func (f *CookieDomainFilter) Domains() []string {
	if f == nil {
		return nil
	}
	return f.domains
}

// isCookieFile is the two-arm cookie classifier: a member qualifies when its
// extension is .txt/.log AND (any path component equals "cookies"
// case-insensitively OR the lowercased base ends with "cookies.txt" — the
// corpus ships prefixed spellings like "(2 Ebay) Cookies.txt").
// Substring matches are forbidden (url_uniq_cookies.log must not match) and
// memory-scrape dumps (_memory basename suffix) are excluded per decision 10.
// The walkers check isPasswordFile/isArchiveFile BEFORE this, so password and
// archive classes keep first-order precedence.
func isCookieFile(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	switch filepath.Ext(name) {
	case ".txt", ".log":
	default:
		return false
	}
	if strings.Contains(name, "_memory") {
		return false
	}
	if strings.HasSuffix(name, "cookies.txt") {
		return true
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if strings.EqualFold(part, "cookies") {
			return true
		}
	}
	return false
}

// isSysinfoFile is the second member class predicate: the family A/B system
// information dumps (and the pc_info.json variant) whose Key: value grammar
// feeds victims.txt. Basenames carry no password/env collision tokens; the
// exact-base set covers the corpus census (audit2-owner): information.txt,
// System Information.txt, system_info.txt, userinformation.txt, userinfo.txt,
// sysinfo.txt, info.txt (YAML), plus the sysinfo2.txt spec name.
func isSysinfoFile(path string) bool {
	name := strings.ToLower(filepath.Base(path))
	switch name {
	case "information.txt", "system information.txt", "sysinfo2.txt", "pc_info.json",
		"system_info.txt", "userinformation.txt", "userinfo.txt", "sysinfo.txt", "info.txt":
		return true
	}
	return false
}

// cookieTSVLine is one parsed Netscape cookie TSV row. Netscape column
// indices (0-based): 0 domain, 1 includeSubdomains flag (ignored), 2 path,
// 3 secure, 4 verbatim expiry, 5 name, 6 value. HTTPOnly is set when the row
// hid behind a #HttpOnly_ prefix; HostOnly is the best-effort projection of
// the verbatim domain column having no leading dot (a bare domain MAY be a
// dot-dropping family — treat as advisory). Secure is normalized
// case-insensitively to the sidecar's boolean convention (TRUE/true/1 →
// true; FALSE/false/0/empty → false); any other value passes through
// verbatim and is counted in parseCookieTSV's secureRaw return.
type cookieTSVLine struct {
	Domain, Expiry, Name, Value string
	Path, Secure                string
	HTTPOnly, HostOnly          bool
}

// parseCookieTSV parses a Netscape cookies.txt dump: BOM, CR-only and CRLF
// tolerant, '#' comment lines skipped except the defensive #HttpOnly_ prefix,
// exactly seven tab columns per row. Rows with a different column count are
// dropped and counted in the second return (surfaced per member as an
// issue); an empty value column is a real row and is kept; an empty path
// column stays empty (never fabricated to "/"). Expiry is carried verbatim
// and is never used for validity. A #HttpOnly_ prefixed row sets HTTPOnly
// and keeps the name verbatim (the text after the prefix); the prefix
// itself is never kept. The third return counts rows whose secure column
// was neither boolean nor empty — those rows' Secure field passes the raw
// value through verbatim (OSINT-preserving contract: project, never fix).
func parseCookieTSV(data []byte) (rows []cookieTSVLine, malformed, secureRaw int) {
	// CR-only files split like LF/CRLF ones: fold every \r onto \n first
	// (a bare \r never appears inside a Netscape field).
	text := strings.ReplaceAll(strings.ReplaceAll(
		strings.TrimPrefix(string(data), "\xEF\xBB\xBF"), "\r\n", "\n"), "\r", "\n")
	for _, line := range strings.Split(text, "\n") {
		// Strip a leading BOM BEFORE the comment check, so a BOM-prefixed
		// comment line cannot slip past as data (verdict round rec 4).
		line = strings.TrimPrefix(line, "\ufeff")
		if line == "" {
			continue
		}
		httpOnly := false
		if strings.HasPrefix(line, "#") {
			// Defensive: real HttpOnly rows hide behind a #HttpOnly_ prefix.
			if rest, ok := strings.CutPrefix(line, "#HttpOnly_"); ok {
				line, httpOnly = rest, true
			} else {
				continue
			}
		}
		cols := strings.Split(line, "	")
		if len(cols) != 7 {
			malformed++
			continue
		}
		sec := normalizeSecure(cols[3])
		rows = append(rows, cookieTSVLine{
			Domain: cols[0], Expiry: cols[4], Name: cols[5], Value: cols[6],
			Path: cols[2], Secure: sec,
			HTTPOnly: httpOnly, HostOnly: !strings.HasPrefix(cols[0], "."),
		})
		// "Anything else" secure values pass verbatim and are counted —
		// TRUE/true/1 and FALSE/false/0/empty are recognized (not raw).
		if sec != "true" && sec != "false" {
			secureRaw++
		}
	}
	return rows, malformed, secureRaw
}

// normalizeSecure projects the Netscape secure column (index 3) onto the
// sidecar's boolean convention, case-insensitively: TRUE/true/1 → "true";
// FALSE/false/0/empty → "false"; anything else passes back verbatim.
func normalizeSecure(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1":
		return "true"
	case "false", "0", "":
		return "false"
	default:
		return v
	}
}

// Attribution arm ranks: lower wins a byte-identical copy's attribution.
const (
	cookieArmBrowsers   = 0 // Browsers/<browser>/<profile>/Cookies.txt path components
	cookieArmBracket    = 1 // Cookies/<browser> [<profile>].txt stem
	cookieArmUnderscore = 2 // Cookies/<browser>_<profile>.txt stem
	cookieArmNone       = 3 // unknown shape: empty browser/profile, row kept
)

// cookieAttribution derives browser/profile from the member path. It anchors
// on a "cookies" path component at any depth, or the Cookies.txt basename;
// Browsers/<b>/<p>/ components win, then a bracket split of the stem, then a
// rightmost-underscore split. Unknown shapes keep the row with empty
// browser/profile.
func cookieAttribution(path string) (browser, profile string, arm int) {
	parts := strings.Split(filepath.ToSlash(path), "/")
	base := strings.ToLower(parts[len(parts)-1])
	// Browsers/<browser>/<profile>/ arm (Cookies.txt under the tree).
	for i := 0; i+3 < len(parts); i++ {
		if strings.EqualFold(parts[i], "browsers") && strings.EqualFold(parts[i+3], "cookies.txt") {
			return parts[i+1], parts[i+2], cookieArmBrowsers
		}
	}
	// Cookie-component arm: anchor on the deepest "cookies" component.
	anchor := -1
	for i, part := range parts[:len(parts)-1] {
		if strings.EqualFold(part, "cookies") {
			anchor = i
		}
	}
	if anchor < 0 && base != "cookies.txt" {
		return "", "", cookieArmNone
	}
	if base != "cookies.txt" {
		stem := strings.TrimSuffix(parts[len(parts)-1], filepath.Ext(parts[len(parts)-1]))
		if open, close := strings.LastIndex(stem, "["), strings.LastIndex(stem, "]"); open >= 0 && close > open {
			return strings.TrimSpace(stem[:open]), stem[open+1 : close], cookieArmBracket
		}
		if u := strings.LastIndex(stem, "_"); u > 0 {
			return stem[:u], stem[u+1:], cookieArmUnderscore
		}
		return "", "", cookieArmNone
	}
	// Cookies.txt without a Browsers/ tree: try bracket/underscore on the
	// parent directory name, else leave empty.
	if anchor > 0 {
		stem := parts[anchor-1]
		if open, close := strings.LastIndex(stem, "["), strings.LastIndex(stem, "]"); open >= 0 && close > open {
			return strings.TrimSpace(stem[:open]), stem[open+1 : close], cookieArmBracket
		}
		if u := strings.LastIndex(stem, "_"); u > 0 {
			return stem[:u], stem[u+1:], cookieArmUnderscore
		}
	}
	return "", "", cookieArmNone
}

// cookieStructuralDirs are the member path components that are never a
// victim: the data-layout dirs the stealer families ship plus the
// browser/profile folder names from the corpus census (lane C1) — the set
// audit2-victims lists. Matched case-insensitively; Default and `Profile N`
// are checked separately below.
var cookieStructuralDirs = map[string]struct{}{
	"cookies": {}, "browsers": {}, "browser": {}, "accounttokens": {},
	"applications": {}, "passwords": {}, "logins": {}, "history": {},
	"autofill": {}, "soft": {},
	"chrome": {}, "google chrome": {}, "edge": {}, "microsoft edge": {},
	"opera": {}, "opera stable": {}, "opera gx": {}, "opera gx stable": {}, "brave": {},
	"brave-browser": {}, "firefox": {}, "mozilla firefox": {}, "coccoc": {},
	"copilot": {}, "avast software": {}, "webcache": {}, "webcache2": {},
	"htmlcache": {}, "ebwebview": {}, "mcafee® webadvisor": {},
}

// cookieStructuralDir reports whether one member path component is
// structural (a layout/browser dir, never a victim).
func cookieStructuralDir(part string) bool {
	p := strings.ToLower(part)
	if _, ok := cookieStructuralDirs[p]; ok {
		return true
	}
	if p == "default" {
		return true
	}
	if rest, ok := strings.CutPrefix(p, "profile"); ok && rest != "" {
		if _, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
			return true
		}
	}
	return false
}

// cookieVictimID derives the victim key base: the DEEPEST non-structural
// ancestor of the member path (fix round 2). Wrapped packs nest the machine
// dir one level under the pack folder, so the wrapper's first component must
// never swallow it; the member's own file name never qualifies. When every
// path component is structural (root `Cookies/…`), the rule falls back to
// the previous behavior: the first path component for a top-level archive,
// the outer archive's base name for a nested chain.
func cookieVictimID(display, name string, depth int) string {
	rel := name
	if i := strings.IndexByte(rel, '!'); i >= 0 {
		rel = rel[:i]
	}
	rel = strings.ReplaceAll(rel, "\\", "/")
	dirs := strings.Split(rel, "/")
	dirs = dirs[:len(dirs)-1] // the member file name itself never qualifies
	for i := len(dirs) - 1; i >= 0; i-- {
		if dirs[i] != "" && !cookieStructuralDir(dirs[i]) {
			return dirs[i]
		}
	}
	if depth > 0 {
		top := display
		if i := strings.IndexByte(display, '!'); i >= 0 {
			top = display[:i]
		}
		return filepath.Base(top)
	}
	if i := strings.IndexByte(rel, '/'); i >= 0 {
		return rel[:i]
	}
	return rel
}

// cookieVictimKey derives the sink's internal victim key: the rendered base
// (cookieVictimID) qualified by the source-archive provenance (display — the
// run item path, or the nested archive chain), so distinct machines with the
// same folder name in different archives of one run do not merge (R1-1).
// Rendered names are assigned at snapshot time: a base occurring once renders
// bare; collisions get deterministic `base#N` suffixes in stable key order.
func cookieVictimKey(display, name string, depth int) (qual, base string) {
	base = cookieVictimID(display, name, depth)
	return base + "\x00" + display, base
}

// parseSysinfo extracts victim metadata from a family A/B sysinfo dump (or
// the pc_info.json variant). The grammar is banner-tolerant: every line is
// scanned for the IP/Country/HWID/Date keys, so ad art before the data never
// blocks the parse. Bullet-style keys ("	- IP:") parse like plain keys, and
// a YAML-ish info.txt (first line is a bare "parent:" block) maps the
// ip-address/local-date spellings while the nested build.date never wins
// Date. Returns ok=false for a dump with none of the keys — no victim row,
// and never an issue.
func parseSysinfo(data []byte) (CookieVictim, bool) {
	text := strings.TrimPrefix(string(data), "\xEF\xBB\xBF")
	var v CookieVictim
	if s := strings.TrimLeft(text, " 	\r\n"); strings.HasPrefix(s, "{") {
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			return v, false
		}
		get := func(keys ...string) string {
			for _, k := range keys {
				for mk, mv := range m {
					if strings.EqualFold(mk, k) {
						if str, ok := mv.(string); ok {
							return strings.TrimSpace(str)
						}
						if n, ok := mv.(float64); ok {
							return strconv.FormatFloat(n, 'f', -1, 64)
						}
					}
				}
			}
			return ""
		}
		v.IP, v.Country, v.HWID, v.Date = get("ip"), get("country"), get("hwid"), get("localtime", "date")
	} else {
		// YAML-ish info.txt: the first non-blank line is a bare "parent:"
		// block header, so the corpus YAML shape (keys indented under
		// build:/os:) gets the dotted-key mappings and build.date stays
		// excluded; every other dump parses by the plain Key: grammar.
		yaml := false
		for _, raw := range strings.Split(text, "\n") {
			t := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
			if t == "" {
				continue
			}
			if _, val, ok := strings.Cut(t, ":"); ok && val == "" && !strings.Contains(t, " ") {
				yaml = true
			}
			break
		}
		for _, raw := range strings.Split(text, "\n") {
			indented := strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "	")
			line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
			key, val, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			val = strings.TrimSpace(val)
			// Bullet keys ("	- IP:") drop the dash marker.
			key = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(key), "-"))
			switch strings.ToLower(key) {
			case "ip":
				if v.IP == "" {
					v.IP = val
				}
			case "ip-address":
				if yaml && v.IP == "" {
					v.IP = val
				}
			case "country":
				if v.Country == "" {
					v.Country = val
				}
			case "hwid":
				if v.HWID == "" {
					v.HWID = val
				}
			case "local-date":
				if yaml && v.Date == "" {
					v.Date = val
				}
			case "date":
				// Exact date key only (never build.date): in the YAML
				// shape the bare "date:" line sits indented under
				// build:, so only a column-0 date wins there.
				if !yaml || !indented {
					if v.Date == "" {
						v.Date = val
					}
				}
			}
		}
	}
	if v.IP == "" && v.Country == "" && v.HWID == "" && v.Date == "" {
		return CookieVictim{}, false
	}
	return v, true
}

// maxCookieFileBytes caps one cookie/sysinfo member read so a named-member
// zip bomb cannot spill the heap. Corpus maxima are a few hundred KB.
const maxCookieFileBytes = 32 << 20

// cookieRowRec is the sink's internal row: the pinned CookieRow plus the
// attribution arm and copy identity dedup needs (CookieRow itself stays a
// plain data struct for Lane 2).
type cookieRowRec struct {
	row CookieRow
	arm int
	key string // victim + NUL + content hash of the member copy
	vk  string // internal victim key; row.Victim is rendered at snapshot
}

// cookieVictimRec is one stored victim's sysinfo plus the determinism inputs
// of the dual-dump winner (fix round 2): preference rank of the sysinfo
// class and the member path tie-break.
type cookieVictimRec struct {
	v    CookieVictim
	rank int
	path string
}

// sysinfoRank orders the sysinfo classes for the deterministic winner: family
// A information.txt beats family B System Information.txt beats the added
// census names beats pc_info.json. A lower-rank (better) dump replaces a
// stored one; equal ranks keep the lexicographically smaller member path —
// never last-writer-wins.
func sysinfoRank(path string) int {
	switch strings.ToLower(filepath.Base(path)) {
	case "information.txt":
		return 0
	case "system information.txt":
		return 1
	case "pc_info.json":
		return 3
	default:
		return 2
	}
}

// cookieSink is the run-shared, mutex-protected cookie accumulator (the
// runWinner pattern): cookie members at any nesting level write through the
// shared pointer that rides extractCtx, so nested aggregation and
// cross-level dedup work under the parallel member pools. prog (nil-safe)
// carries the live -cookies counters; its bumps sit at exactly the sites
// that define snapshot()'s counts, so the end-of-run parity with
// ExtractStats.Cookie* is structural.
type cookieSink struct {
	filter *CookieDomainFilter
	prog   *Progress

	mu      sync.Mutex
	rows    []cookieRowRec
	victims map[string]cookieVictimRec
	files   int // cookie TSV members read (pre-dedup)
	// matched tracks victims with ≥1 KEPT (filter-matched, post-dedup) row,
	// keyed on the victim BASE name so the same machine shipped in two
	// archives of one run counts once. Recap victims and victims.txt
	// laziness key on this, not on the victims map: sysinfo dumps parse
	// regardless of the domain filter, so a victim with metadata but zero
	// matched rows must count neither (2026-11-28 user decision:
	// victims.txt = matched victims only).
	matched map[string]struct{}
	// seen dedups byte-identical member copies per victim: (victim, hash) ->
	// winning attribution arm, so the same dump shipped in both the
	// Cookies/… and Browsers/… shapes keeps the strongest attribution.
	seen map[string]int
}

func newCookieSink(filter *CookieDomainFilter, prog *Progress) *cookieSink {
	return &cookieSink{filter: filter, prog: prog, victims: map[string]cookieVictimRec{}, matched: map[string]struct{}{}, seen: map[string]int{}}
}

// addCookieFile records one cookie member's parsed rows: filters by domain,
// dedups byte-identical copies per victim (preferring the stronger
// attribution arm), and keeps same-domain/name/value rows across profiles.
// memberIndex is the member's ordinal within its archive (the caller's
// deterministic read order: the zip cookie pass's loop index, the 7z member
// index, the rar stream counter) and capture is the member's declared mtime
// as unix seconds ("" when the archive header omitted it) — both feed the
// -cookie-jar latest-wins ladder, never the rendered TSV. It returns
// (rowsParsed, matched, malformed): the rows the TSV parse produced
// (pre-filter; 0 for a byte-identical duplicate, which is never re-parsed),
// the rows KEPT for this member, and the rows the parse DROPPED (surfaced
// per member as an issue by the caller — silent drops are data loss,
// verdict round rec 2). A byte-identical duplicate keeps the FIRST copy's
// capture + memberIndex (no re-parse; the arm-upgrade rewrite touches only
// browser/profile/arm).
func (s *cookieSink) addCookieFile(fullPath, display string, depth int, data []byte, memberIndex int, capture, archivePath string) (rowsParsed, matched, malformed, secureRaw int) {
	if s == nil || len(data) == 0 {
		return 0, 0, 0, 0
	}
	victim, base := cookieVictimKey(display, fullPath, depth)
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	browser, profile, arm := cookieAttribution(fullPath)

	s.mu.Lock()
	defer s.mu.Unlock()
	key := victim + "\x00" + hash
	s.files++
	s.prog.addCookieFiles(1)
	if prev, ok := s.seen[key]; ok {
		if arm < prev {
			// Byte-identical copy with stronger attribution: rewrite it.
			for i := range s.rows {
				if r := &s.rows[i]; r.key == key && r.arm > arm {
					r.row.Browser, r.row.Profile, r.arm = browser, profile, arm
				}
			}
			s.seen[key] = arm
		}
		return 0, 0, 0, 0
	}
	s.seen[key] = arm
	rows, bad, secureRaw := parseCookieTSV(data)
	for _, l := range rows {
		rowsParsed++
		if !s.filter.Match(l.Domain) {
			continue
		}
		s.rows = append(s.rows, cookieRowRec{
			row: CookieRow{
				Victim: victim, Browser: browser, Profile: profile,
				Domain: l.Domain, Name: l.Name, Value: l.Value, Expiry: l.Expiry,
				Path: l.Path, Secure: l.Secure,
				HTTPOnly: l.HTTPOnly, HostOnly: l.HostOnly,
				Capture: capture, Ordinal: memberIndex,
				ArchivePath: archivePath, MemberPath: fullPath,
			},
			arm: arm,
			key: key,
			vk:  victim,
		})
		matched++
		s.prog.addCookieEntries(1)
		// matched keys on the victim BASE name, not the source-qualified
		// key: the same machine shipped in two archives of one run (same
		// folder base, different display provenance) is ONE victim for the
		// recap/summary count, not two (item-56 victims fix, 2026-12-01).
		if _, dup := s.matched[base]; !dup {
			s.matched[base] = struct{}{}
			s.prog.addCookieVictims(1)
		}
	}
	return rowsParsed, matched, bad, secureRaw
}

// addSysinfo records a parsed sysinfo dump for its victim. Unparseable dumps
// write nothing (no row, no issue). A lower-rank dump replaces a stored one;
// equal ranks keep the lexicographically smaller member path — never
// last-writer-wins. Returns the parse success, for the member-bounded debug
// line (no further detail — sysinfo values never reach the log).
func (s *cookieSink) addSysinfo(fullPath, display string, depth int, data []byte) (ok bool) {
	if s == nil {
		return false
	}
	victim, base := cookieVictimKey(display, fullPath, depth)
	if v, ok := parseSysinfo(data); ok {
		rank := sysinfoRank(fullPath)
		v.Name = base
		s.mu.Lock()
		if prev, ok := s.victims[victim]; !ok || rank < prev.rank || (rank == prev.rank && fullPath < prev.path) {
			s.victims[victim] = cookieVictimRec{v: v, rank: rank, path: fullPath}
		}
		s.mu.Unlock()
		return true
	}
	return false
}

// snapshot returns the accumulated rows and victims, the cookie files read,
// and the count of DISTINCT victim folder names (base names) holding ≥1
// kept (matched) row.
func (s *cookieSink) snapshot() ([]CookieRow, map[string]CookieVictim, int, int) {
	if s == nil {
		return nil, map[string]CookieVictim{}, 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	names := s.renderedNamesLocked()
	rows := make([]CookieRow, len(s.rows))
	for i, r := range s.rows {
		rows[i] = r.row
		rows[i].Victim = names[r.vk]
	}
	victims := make(map[string]CookieVictim, len(s.victims))
	for k, rec := range s.victims {
		rec.v.Name = names[k]
		victims[names[k]] = rec.v
	}
	return rows, victims, s.files, len(s.matched)
}

// counts returns the sink's scalar stats — cookie files read, accumulated
// rows, distinct victim folder names (base names) holding ≥1 kept (matched)
// row — under the sink lock,
// without rendering victim names or copying rows/victims (06.1: the engine's
// stats path reads only counts; sensitive row values never leave the sink).
func (s *cookieSink) counts() (files, rows, matchedVictims int) {
	if s == nil {
		return 0, 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.files, len(s.rows), len(s.matched)
}

// renderedNamesLocked maps internal victim keys to their rendered names: the
// folder base when it occurs once across the run, else `base#2`, `base#3`… in
// stable (sorted) key order, so identical input renders identically run to
// run (R1-1). Callers hold s.mu.
func (s *cookieSink) renderedNamesLocked() map[string]string {
	set := make(map[string]struct{}, len(s.victims)+len(s.matched))
	for k := range s.victims {
		set[k] = struct{}{}
	}
	for i := range s.rows {
		set[s.rows[i].vk] = struct{}{}
	}
	quals := make([]string, 0, len(set))
	for k := range set {
		quals = append(quals, k)
	}
	sort.Strings(quals)
	names := make(map[string]string, len(quals))
	lastBase, n := "", 0
	for _, q := range quals {
		base, _, _ := strings.Cut(q, "\x00")
		if base != lastBase {
			lastBase, n = base, 0
		}
		if n == 0 {
			names[q] = base
		} else {
			names[q] = fmt.Sprintf("%s#%d", base, n+1)
		}
		n++
	}
	return names
}

// matchedVictimBases collapses the sysinfo victims to ONE deterministic
// winner per MATCHED victim base name — the same unit the recap's victims
// count uses — so the recap count and the victims.txt rows agree (item-56
// D1, 2026-12-01). A base carried by several source-qualified victims (two
// DIFFERENT machines sharing a folder base across two archives of one run)
// renders one row under the bare base name: the best sysinfo rank wins,
// then the smallest member path (addSysinfo's determinism rule). Two
// archives of ONE machine are one base. A base with no sysinfo-parsed
// victim gets no row (matched ∩ sysinfo-parsed laziness, 2026-11-28).
func (s *cookieSink) matchedVictimBases() map[string]CookieVictim {
	if s == nil {
		return map[string]CookieVictim{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	best := make(map[string]cookieVictimRec, len(s.matched))
	bestQual := make(map[string]string, len(s.matched))
	for q, rec := range s.victims {
		base, _, _ := strings.Cut(q, "\x00")
		if _, matched := s.matched[base]; !matched {
			continue
		}
		prev, ok := best[base]
		// Deterministic total order: best sysinfo rank, then smallest
		// member path, then the smallest source-qualified key. The qual
		// tie-break matters when two archives carry IDENTICAL member
		// paths (same victim folder, same sysinfo name — the member name
		// is not display-qualified), where a map-order pick would flake
		// run to run.
		if !ok || rec.rank < prev.rank ||
			(rec.rank == prev.rank && rec.path < prev.path) ||
			(rec.rank == prev.rank && rec.path == prev.path && q < bestQual[base]) {
			best[base] = rec
			bestQual[base] = q
		}
	}
	out := make(map[string]CookieVictim, len(best))
	for base, rec := range best {
		v := rec.v
		v.Name = base
		out[base] = v
	}
	return out
}

// errCookieFileOverCap marks a cookie/sysinfo member that exceeds
// maxCookieFileBytes (a named-member zip bomb), isolated like a read error.
var errCookieFileOverCap = errors.New("cookie file exceeds read limit")

// readMemberCapped reads one cookie/sysinfo member fully, bounded by
// maxCookieFileBytes so a named-member bomb cannot spill the heap.
func readMemberCapped(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxCookieFileBytes+1))
	if err == nil && len(data) > maxCookieFileBytes {
		return nil, errCookieFileOverCap
	}
	return data, err
}

// recordCookieMember routes one member's bytes to the sink's cookie or
// sysinfo recorder and logs the member-bounded debug line (one per member,
// never per-row; paths only — cookie/sysinfo values never reach the log).
// memberIndex is the member's ordinal within its archive and modTime the
// member's declared mtime (capture = unix seconds, "" when absent).
// ec.ck is checked by the caller.
func recordCookieMember(ec extractCtx, name string, data []byte, memberIndex int, modTime time.Time) {
	capture := ""
	if !modTime.IsZero() {
		capture = strconv.FormatInt(modTime.Unix(), 10)
	}
	if isCookieFile(name) {
		rowsParsed, matched, malformed, secureRaw := ec.ck.addCookieFile(name, ec.display, ec.depth, data, memberIndex, capture, ec.display)
		ec.debugf("cookie %s: %d row(s), %d matched", name, rowsParsed, matched)
		if secureRaw > 0 {
			ec.debugf("cookie %s: %d non-boolean secure value(s) passed verbatim", name, secureRaw)
		}
		if malformed > 0 && ec.onIssue != nil {
			ec.onIssue(name, IssueCookieParse,
				fmt.Errorf("%d malformed cookie row(s) dropped", malformed))
		}
	} else if ok := ec.ck.addSysinfo(name, ec.display, ec.depth, data); ok {
		ec.debugf("sysinfo %s: parsed", name)
	} else {
		ec.debugf("sysinfo %s: unparseable", name)
	}
}

// readZipCookieMember reads one cookie/sysinfo zip member into the shared
// sink, mirroring readZipCredMember's password handling: the probe's winner
// first, then the member's own password over the candidate list (zip permits
// per-entry passwords). A still-unresolvable member is an isolated
// IssueCookieCopy — the archive-level probe already failed the attempt for
// archive-wide wrong passwords, so this only guards odd per-entry keys.
func readZipCookieMember(ctx context.Context, f *zipenc.File, ec extractCtx, pw string, cr *creditor, memberIndex int) (o memberOutcome) {
	name := ec.display + "!" + f.Name
	defer recoverAsIssue(&o, ec, name)
	if f.IsEncrypted() {
		f.SetPassword(pw)
	}
	rc, err := f.Open()
	if err != nil && f.IsEncrypted() && !zipContextErr(err) {
		if resolved, ok, rerr := maybeResolveZipMemberPassword(ctx, f, pw, ec.passwords); rerr != nil {
			o.ctxErr = rerr
			return o
		} else if ok {
			f.SetPassword(resolved)
			rc, err = f.Open()
		}
	}
	if err != nil {
		// Cookie failures are isolated IssueCookieCopy; sysinfo failures
		// stay silent (the rar/7z paths carry the same guard).
		if !isSysinfoFile(f.Name) {
			o.issues = append(o.issues, pendingIssue{name, IssueCookieCopy, err})
		}
		return o
	}
	data, rerr := readMemberCapped(countingReader{r: rc, c: cr})
	closeErr := rc.Close()
	if rerr != nil || closeErr != nil {
		if ctx.Err() != nil {
			o.ctxErr = ctx.Err()
			return o
		}
		if rerr == nil {
			rerr = closeErr
		}
		if !isSysinfoFile(f.Name) {
			o.issues = append(o.issues, pendingIssue{name, IssueCookieCopy, rerr})
		}
		return o
	}
	recordCookieMember(ec, f.Name, data, memberIndex, f.ModTime())
	return o
}

// readZipCookieMembers reads a zip's cookie/sysinfo members sequentially after
// the cred/nested pass. Cookie files are small (a few hundred KB tops), so
// they stay off the parallel member pool and write the shared sink directly.
func readZipCookieMembers(ctx context.Context, cookieFiles []*zipenc.File, ec extractCtx, pw string, cr *creditor) {
	if ec.ck == nil || len(cookieFiles) == 0 {
		return
	}
	for i, f := range cookieFiles {
		if ctx.Err() != nil {
			return
		}
		ec.heartbeat(i + 1)
		o := readZipCookieMember(ctx, f, ec, pw, cr, i)
		for _, is := range o.issues {
			ec.onIssue(is.path, is.kind, is.err)
		}
	}
}

// readRarCookieMember records one RAR cookie/sysinfo member from the stream.
// The stream is read to the member boundary; a wrong password routes through
// classifyRarMemberError so the attempt fails and the sweep retries, and a
// solid-window alignment is preserved because the member is read in full.
// Sysinfo failures stay silent; cookie failures are isolated IssueCookieCopy.
func readRarCookieMember(ctx context.Context, ec extractCtx, rr io.Reader, h *rardecode.FileHeader, memberIndex int) error {
	name := ec.display + "!" + h.Name
	data, rerr := readMemberCapped(rr)
	if rerr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if fatal := classifyRarMemberError(ctx, rerr, h.Encrypted); fatal != nil {
			return fatal
		}
		if !isSysinfoFile(h.Name) {
			ec.onIssue(name, IssueCookieCopy, rerr)
		}
		// Solid window: the member read stopped early (e.g. the 32 MiB cap
		// fired mid-member) — drain the remainder so the next member decodes
		// aligned, like the cred path's h.Solid drain. A drain error on an
		// already-failed member read classifies like any rar read error.
		if h.Solid {
			if _, derr := io.Copy(io.Discard, rr); derr != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return classifyRarReadError(derr, h.Encrypted)
			}
		}
		return nil
	}
	recordCookieMember(ec, h.Name, data, memberIndex, h.ModificationTime)
	return nil
}
