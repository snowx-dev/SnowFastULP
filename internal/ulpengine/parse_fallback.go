package ulpengine

import "strings"

// Best-effort fallback lanes for the SFU ingest builtin parser (silent, no
// knobs — plan-best-effort-parser.md §3.0-3.3). They run ONLY on lines the
// byte-0 chain (parse: android → strict ULP → colon fallback → matchLPU)
// rejected; every line accepted today stays accepted byte-identically because
// the lanes never see it. Wired at Resolved.lineParser (the ingest
// LineParser construction), never inside parse/parseFor/ParseLine, and never
// when a custom -parse-rules/-parse-delims parser is active (Cfg.Parser nil
// check precedes it). sfl's ParseLine seam, DedupKeyForLine, parseStored and
// sfs's combo reader keep plain parseFor semantics.

// fallbackLane names the lane that recovered a record the byte-0 chain
// rejected; the ingest path ticks Metrics.TmStrip / Metrics.Anchor from it.
type fallbackLane uint8

const (
	fallbackNone fallbackLane = iota
	fallbackTmStrip
	fallbackAnchor
)

// parseBestEffort runs the two fallback lanes on a byte-0 reject, in order.
//
//  1. t.me ad-strip (glue-aware walk-back cut): on a line carrying a t.me/
//     token, cut from the start of the ad tail backward over the ad-tail
//     profile (whitespace, colons, brackets, non-ASCII/emoji bytes, ALL-CAPS
//     ASCII prose tokens) and re-run the byte-0 chain on the remainder. Gates:
//     isLikelyJunk on the ORIGINAL line must not reject, and the recovered
//     url (scheme-ful — see the gate below) AND password must be
//     whitespace-free (login keeps its space extension). The original
//     rejection is kept when the cut rejects too.
//
//  2. Gated anchor fallback: runs on the STRIPPED remainder when a t.me token
//     was found (never on the original — the original reading silently loses
//     the tag+glue class), else on the original. Gates: exactly one "://";
//     the scheme starts a whitespace-delimited token with a ≤1-token prefix;
//     isLikelyJunk rejects; the byte-0 chain must accept the suffix; and the
//     recovered url AND password must be whitespace-free.
//
// Both lanes re-run the strict byte-0 chain on the candidate, so loose mode
// admits the same fallback records with identical output bytes (parity), and
// storage is always the stripped/suffix form, never the noisy original.
func parseBestEffort(line string) (host, url, login, password string, lane fallbackLane, ok bool) {
	var stripped string
	if strings.Contains(line, "t.me/") {
		// strip lane. the junk gate only blocks the strip ADMISSION; the
		// cut remainder still feeds the anchor lane below.
		cand := tmStripCut(line)
		if cand != "" && !isLikelyJunk(line) {
			// the recovered record must keep its scheme: the strip lane
			// exists for trailing t.me ad-tails on scheme-ful credential
			// lines, and the ALL-CAPS-fields mangle class walks back into
			// the credential leaving a scheme-less url behind.
			if h, u, l, p, ok2 := parse(cand); ok2 &&
				strings.Contains(u, "://") &&
				!strings.ContainsAny(p, " 	") && !strings.ContainsAny(u, " 	") {
				return h, u, l, p, fallbackTmStrip, true
			}
		}
		stripped = cand
		if stripped == "" {
			return "", "", "", "", fallbackNone, false
		}
	} else {
		stripped = line
	}
	if h, u, l, p, ok2 := anchorParse(stripped); ok2 {
		return h, u, l, p, fallbackAnchor, true
	}
	return "", "", "", "", fallbackNone, false
}

// isAllCapsToken reports whether s is an ALL-CAPS ASCII prose token (letters
// plus '-'/'_'), the walk-back skip class for ad-tail words like "DAILY
// PRIVATE LINES".
func isAllCapsToken(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// tmStripCut is the glue-aware walk-back cut for the t.me ad-tail shape:
// `...:url:login:pw:<emoji> ALL-CAPS PROSE https://t.me/+hash<emoji>`. It
// finds the start of the LAST whitespace-delimited token containing "t.me/"
// (the whole line when no whitespace precedes one), then walks the strip
// point BACKWARD over whitespace, colons, brackets, non-ASCII/emoji bytes and
// ALL-CAPS ASCII prose tokens (with '-'/'_'), stopping at the first
// mixed-case word byte or line start. The remainder ("" when the cut reaches
// byte 0) is re-parsed by the caller. Byte-oriented, no tables — the
// ad-tail profile is a fixed byte class. A glued t.me token with no leading
// whitespace cuts nothing ("" → no strip).
func tmStripCut(line string) string {
	lastTok := -1
	end := len(line)
	for i := len(line) - 1; i >= 0; i-- {
		c := line[i]
		if c == ' ' || c == '\t' {
			tok := line[i+1 : end]
			if strings.Contains(tok, "t.me/") {
				lastTok = i + 1
				break
			}
			end = i
		}
	}
	if lastTok < 0 {
		if strings.Contains(line, "t.me/") { // glued, no whitespace before it
			lastTok = 0
			end = len(line)
		} else {
			return ""
		}
	}
	s := lastTok
	for s > 0 {
		r := line[s-1]
		switch {
		case r == ' ' || r == '\t' || r == ':' || r == '[' || r == ']':
			s--
			continue
		case r >= 0x80: // emoji / non-ASCII byte
			s--
			continue
		}
		// ASCII byte: if it belongs to an ALL-CAPS/-/_ prose token, skip the
		// whole token; otherwise stop — this is the real credential's end.
		tokStart := s
		for tokStart > 0 {
			c := line[tokStart-1]
			if (c >= 'A' && c <= 'Z') || c == '-' || c == '_' {
				tokStart--
			} else {
				break
			}
		}
		if tok := line[tokStart:s]; tok != "" && isAllCapsToken(tok) {
			s = tokStart
			if s > 0 && (line[s-1] == ' ' || line[s-1] == '\t') {
				s-- // skip the one whitespace between prose tokens
			}
			continue
		}
		break
	}
	if s <= 0 {
		return ""
	}
	return line[:s]
}

// anchorParse applies the gated anchor fallback to line: re-anchor the byte-0
// chain at the first "://" that starts a whitespace-delimited token with at
// most one prefix token. The prefix is dropped, never stored.
func anchorParse(line string) (host, url, login, password string, ok bool) {
	// (a) exactly one "://" — kills dual-URL / ad-spam lines
	if strings.Count(line, "://") != 1 {
		return "", "", "", "", false
	}
	idx := strings.Index(line, "://")
	start := idx
	for start > 0 && isWordByte(line[start-1]) {
		start--
	}
	// no scheme word, or the scheme sits at byte 0 (the byte-0 chain's case)
	if start == idx || start == 0 {
		return "", "", "", "", false
	}
	// (b) the scheme must start a whitespace-delimited token
	if c := line[start-1]; c != ' ' && c != '\t' {
		return "", "", "", "", false
	}
	// (c) the prefix is at most one whitespace-delimited token — kills
	// sentence/log-line prefixes
	if len(strings.Fields(strings.TrimSpace(line[:start-1]))) > 1 {
		return "", "", "", "", false
	}
	// (d) the junk gate runs on the anchor target, unchanged
	if isLikelyJunk(line) {
		return "", "", "", "", false
	}
	// (e) re-run the byte-0 chain on the suffix — it inherits every hygiene
	// gate (junk fields, dotted host, password cap)
	h, u, l, p, ok2 := parse(line[start:])
	if !ok2 {
		return "", "", "", "", false
	}
	// (f) recovered url AND password whitespace-free
	if strings.ContainsAny(p, " \t") || strings.ContainsAny(u, " \t") {
		return "", "", "", "", false
	}
	return h, u, l, p, true
}

// bestEffortParser is the ingest builtin parser with the silent fallback
// lanes behind the byte-0 chain (strict AND loose; loose inherits by calling
// parse first). Metrics-carrying wrapper following the diagnosticParser
// pattern; immutable and safe for concurrent shard workers.
type bestEffortParser struct {
	loose   bool
	metrics *Metrics
}

func (p bestEffortParser) Parse(line string) (host, url, login, password string, ok bool) {
	if h, u, l, pw, ok2 := parseFor(line, p.loose); ok2 {
		return h, u, l, pw, true
	}
	h, u, l, pw, lane, ok2 := parseBestEffort(line)
	if ok2 {
		tickFallbackLane(p.metrics, lane)
		return h, u, l, pw, true
	}
	return "", "", "", "", false
}

// tickFallbackLane adds one admission to the lane's counter (no-op on nil
// metrics).
func tickFallbackLane(m *Metrics, lane fallbackLane) {
	if m == nil {
		return
	}
	switch lane {
	case fallbackTmStrip:
		m.TmStrip.Add(1)
	case fallbackAnchor:
		m.Anchor.Add(1)
	}
}
