package ulpengine

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Fallback-lane pins (plan-best-effort-parser.md §5.3, amended per review
// deleg_d894cc45). Byte-0 fixture values were pinned against
// plan_attack_results.json (amended_pipeline column); fallback values against
// the bakeoff harness zz_final_test.go (vFinal), which the real-corpus
// bake-off numbers come from.

const (
	// real corpus glue shape (mix 23.11): the REAL password sits before the
	// `:🎯🎯 DAILY PRIVATE LINES https://https://t.me/…` ad tail.
	glueLine = "https://example.com/path:mino1974:Oldor:🎯🎯 DAILY PRIVATE LINES https://https://t.me/+Ab3CdEfGh5Jk9Lm🎯🎯"
	// tagged t.me credential + t.me ad tail (G04): anchor runs on the
	// STRIPPED line, never the original.
	g04Line = "GB https://t.me/bot:alice:hunter2 https://t.me/promo"
	// tagged credential with a legit spaced t.me tail (G08).
	g08Line = "GB https://example.com/a:alice:hunter2 t.me/x"
)

func beLaneName(l fallbackLane) string {
	switch l {
	case fallbackTmStrip:
		return "tmStrip"
	case fallbackAnchor:
		return "anchor"
	}
	return "reject"
}

func TestBestEffortFixtureMatrix(t *testing.T) {
	cases := []struct {
		id                     string
		line                   string
		byte0OK                bool // byte-0 chain admits (fallback never fires)
		wantOK, wantTm, wantAn bool // fallback outcome when byte-0 rejects
		host, url, login, pw   string
	}{
		{"G01", glueLine, false, true, true, false,
			"example.com", "https://example.com/path", "mino1974", "Oldor"},
		{"G04", g04Line, false, true, false, true,
			"t.me", "https://t.me/bot", "alice", "hunter2"},
		{"G08", g08Line, false, true, false, true,
			"example.com", "https://example.com/a", "alice", "hunter2"},
		{"R01", "GB https://example.com/a:john doe:S3cret!", false, true, false, true,
			"example.com", "https://example.com/a", "john doe", "S3cret!"},
		{"R02", "DE https://shop.example.com:8443/admin:root:s3cret", false, true, false, true,
			"shop.example.com:8443", "https://shop.example.com:8443/admin", "root", "s3cret"},
		{"R03", "GB https://example.com/login:email@example.com:password1", false, true, false, true,
			"example.com", "https://example.com/login", "email@example.com", "password1"},
		// amended §3.3 ordering: the anchor runs on the STRIPPED remainder
		// ("x"), never the original — the plan-as-written G06 anchor-save is
		// superseded and the line stays rejected.
		{"G06", "x https://t.me/bot:alice:hunter2", false, false, false, false, "", "", "", ""},
		// gates: multi-token log prefix (R04), password-whitespace glue (R05)
		{"R04", "2026-11-24 10:00:00 ERROR https://x.com:login:pass", false, false, false, false, "", "", "", ""},
		{"R05", "See https://example.com/reset:admin:hunter2 for details", false, false, false, false, "", "", "", ""},
		// header-only glue: no credential behind the bracket header
		{"HDR", "[https://t.me/channel] - MAIN CHANNEL", false, false, false, false, "", "", "", ""},
		// schemeless tagged line stays rejected (known-not-recovered, plan §7)
		{"SCH", "GB example.com:login:pass", false, false, false, false, "", "", "", ""},
		// URL-with-userinfo stays rejected
		{"UIF", "GB https://alice:secret@example.com/path:admin:password1", false, false, false, false, "", "", "", ""},
		// reviewer repro (deleg_44ad2536, .invalid hosts): the all-caps
		// credential fields are cut as ad prose; the scheme gate rejects the
		// scheme-less strip-lane remainder instead of storing url=EXAMPLE.INVALID.
		{"MANG", "EXAMPLE.INVALID:HTTPS://X.EXAMPLE.INVALID/a:PATH:B:C:PW DAILY PRIVATE LINES https://t.me/+abc123",
			false, false, false, false, "", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			_, _, _, _, ok := parse(tc.line)
			if ok != tc.byte0OK {
				t.Fatalf("byte-0 ok=%v, want %v", ok, tc.byte0OK)
			}
			fh, fu, fl, fp, lane, fok := parseBestEffort(tc.line)
			if fok != tc.wantOK {
				t.Fatalf("fallback ok=%v (lane=%s), want %v", fok, beLaneName(lane), tc.wantOK)
			}
			if fok {
				if lane == fallbackTmStrip != tc.wantTm {
					t.Fatalf("lane=%s, want tmStrip=%v anchor=%v", beLaneName(lane), tc.wantTm, tc.wantAn)
				}
				if lane == fallbackAnchor != tc.wantAn {
					t.Fatalf("lane=%s, want tmStrip=%v anchor=%v", beLaneName(lane), tc.wantTm, tc.wantAn)
				}
				if fh != tc.host || fu != tc.url || fl != tc.login || fp != tc.pw {
					t.Fatalf("fields host=%q url=%q login=%q pw=%q, want %q/%q/%q/%q",
						fh, fu, fl, fp, tc.host, tc.url, tc.login, tc.pw)
				}
			}
		})
	}
}

// Byte-0 classes the fallback never sees: every line the chain accepts is
// accepted byte-identically (§3.1 hot path untouched), including the
// pre-existing spaced-tail and dual-URL holes.
func TestBestEffortByte0Unchanged(t *testing.T) {
	cases := []struct {
		name, line           string
		host, url, login, pw string
	}{
		{"G02 double t.me tail", "https://example.com/path:alice:hunter2 https://t.me/chan https://t.me/+Ab3CdEf",
			"example.com", "https://example.com/path:alice", "hunter2 https", "//t.me/chan https://t.me/+Ab3CdEf"},
		{"G03 t.me credential", "https://t.me/bot:alice:hunter2 https://t.me/promo",
			"t.me", "https://t.me/bot:alice", "hunter2 https", "//t.me/promo"},
		{"G07 spaced t.me tail", "https://example.com/a:alice:hunter2 t.me/x",
			"example.com", "https://example.com/a", "alice", "hunter2 t.me/x"},
		{"G09 byte-0 junk glue", "https://junk.example/p:a:b:🎯🎯 SPAM WORDS https://t.me/x",
			"junk.example", "https://junk.example/p:a", "b", "🎯🎯 SPAM WORDS https://t.me/x"},
		{"G10 dual-URL t.me", "https://url1.com/a https://t.me/x:login:pass",
			"url1.com", "https://url1.com/a https://t.me/x", "login", "pass"},
		{"G11 ad head no tail", "https://t.me/promo https://example.com/a:login:pass",
			"t.me", "https://t.me/promo https://example.com/a", "login", "pass"},
		{"R06 dual-URL", "https://url1.com/a https://url2.com:login:pass",
			"url1.com", "https://url1.com/a https://url2.com", "login", "pass"},
		{"BR bracket-head glue", "https://host.invalid/path:mino1974:Oldor [https://t.me/channel] - MAIN CHANNEL",
			"host.invalid", "https://host.invalid/path", "mino1974", "Oldor [https://t.me/channel] - MAIN CHANNEL"},
		{"GLUE2 no-ws glue tail", "https://host.invalid/path:mino1974:Oldor:🎯🎯https://https://t.me/+AbCdEf12🎯🎯",
			"host.invalid", "https://host.invalid/path:mino1974", "Oldor", "🎯🎯https://https://t.me/+AbCdEf12🎯🎯"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, u, l, p, ok := parse(tc.line)
			if !ok {
				t.Fatalf("byte-0 unexpectedly rejects %q", tc.line)
			}
			if h != tc.host || u != tc.url || l != tc.login || p != tc.pw {
				t.Fatalf("fields host=%q url=%q login=%q pw=%q, want %q/%q/%q/%q",
					h, u, l, p, tc.host, tc.url, tc.login, tc.pw)
			}
		})
	}
}

// G01 RED/GREEN: the literal last-whitespace-token strip (the plan-as-written
// rule) stores the ad prose as the password on 100% of the target glue class;
// the glue-aware walk-back cut recovers the real credential verbatim.
func TestBestEffortStripLiteralRedVsWalkbackGreen(t *testing.T) {
	// RED: literal rule — cut from the LAST whitespace token containing t.me/
	idx := -1
	for i := len(glueLine) - 1; i >= 0; i-- {
		if glueLine[i] == ' ' {
			if strings.Contains(glueLine[i+1:], "t.me/") {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		t.Fatal("fixture lost its t.me token")
	}
	_, _, _, _, ok := parse(glueLine[:idx])
	if !ok {
		t.Fatal("RED precondition: literal strip must parse (it mangles, not rejects)")
	}
	_, u, _, p, _ := parse(glueLine[:idx])
	if p != "🎯🎯 DAILY PRIVATE LINES" || u != "https://example.com/path:mino1974" {
		t.Fatalf("RED shape changed: url=%q pw=%q", u, p)
	}
	t.Logf("RED (literal strip): login=%q password=%q (ad prose stored as password)", "Oldor", p)
	// GREEN: the walk-back cut recovers the real password
	_, _, _, _, lane, fok := parseBestEffort(glueLine)
	if !fok || lane != fallbackTmStrip {
		t.Fatalf("GREEN: ok=%v lane=%s, want tmStrip", fok, beLaneName(lane))
	}
}

// Reviewer repro (deleg_44ad2536, sanitized .invalid hosts): the ALL-CAPS
// credential fields PATH/B/C/PW are walked back as ad prose together with
// "DAILY PRIVATE LINES", leaving a scheme-less remainder the byte-0 chain
// admits with mangled fields — the strip lane's scheme gate rejects it.
func TestBestEffortStripSchemeGateRedGreen(t *testing.T) {
	line := "EXAMPLE.INVALID:HTTPS://X.EXAMPLE.INVALID/a:PATH:B:C:PW DAILY PRIVATE LINES https://t.me/+abc123"
	if _, _, _, _, ok := parse(line); ok {
		t.Fatal("byte-0 must reject the full mangle line")
	}
	h, u, l, p, lane, fok := parseBestEffort(line)
	if fok {
		t.Fatalf("scheme gate RED: strip lane admitted the mangle record (lane=%s) host=%q url=%q login=%q pw=%q",
			beLaneName(lane), h, u, l, p)
	}
}

// Scope guards (§3.0): the shared seams keep plain semantics — the fallback
// lanes admit nothing through ParseLine, DedupKeyForLine or parseStored.
func TestBestEffortScopeGuards(t *testing.T) {
	for _, line := range []string{glueLine, g04Line, g08Line,
		"GB https://example.com/a:john doe:S3cret!"} {
		if _, _, _, _, ok := ParseLine(line, false); ok {
			t.Fatalf("ParseLine(strict) admitted fallback-only line %q", line)
		}
		if _, _, _, _, ok := ParseLine(line, true); ok {
			t.Fatalf("ParseLine(loose) admitted fallback-only line %q", line)
		}
		if _, ok := DedupKeyForLine(line, false); ok {
			t.Fatalf("DedupKeyForLine admitted fallback-only line %q", line)
		}
		if _, _, _, _, ok := parseStored(line); ok {
			t.Fatalf("parseStored admitted fallback-only line %q", line)
		}
	}
}

// Round-trip (§3.5): every admitted record stores the stripped/suffix form
// and FormatRecordStable re-parses (parseStored) to identical fields.
func TestBestEffortRoundTrip(t *testing.T) {
	lf := newLineFormatter()
	for _, line := range []string{glueLine, g04Line, g08Line,
		"GB https://example.com/a:john doe:S3cret!",
		"DE https://shop.example.com:8443/admin:root:s3cret",
		"GB https://example.com/login:email@example.com:password1"} {
		h, u, l, p, lane, ok := parseBestEffort(line)
		if !ok {
			t.Fatalf("fixture lost: %q", line)
		}
		out, ok := lf.FormatRecordStable(h, u, l, p, false)
		if !ok {
			t.Fatalf("lane %s: no stable form for %q", beLaneName(lane), line)
		}
		sh, _, sl, sp, ok := parseStored(string(out))
		if !ok || sh != h || sl != l || sp != p {
			t.Fatalf("lane %s: round-trip host=%q login=%q pw=%q, want %q/%q/%q (stored %q)",
				beLaneName(lane), sh, sl, sp, h, l, p, out)
		}
		// the stored form is the stripped/suffix record — the ad tail and
		// tag must be gone (the credential's own t.me URL, when it IS one,
		// legitimately survives)
		if strings.Contains(string(out), "🎯") || strings.Contains(string(out), "DAILY") ||
			strings.Contains(string(out), "promo") || strings.Contains(string(out), "GB ") {
			t.Fatalf("lane %s: stored form %q leaked original noise", beLaneName(lane), out)
		}
	}
}

// Parity pins: loose==strict output bytes for any line both agree on, and the
// fallback lanes admit identically in both modes (both re-run the strict
// byte-0 chain on the candidate). Debug (diagnosticParser) and non-debug
// (bestEffortParser) wrappers produce the same tuples.
func TestBestEffortLaneParity(t *testing.T) {
	lines := []string{glueLine, g04Line, g08Line,
		"GB https://example.com/a:john doe:S3cret!",
		"https://a.example.com/p1:user1:pass1", // byte-0 control
		"2026-11-24 10:00:00 ERROR https://x.com:login:pass"}
	for _, line := range lines {
		sH, sU, sL, sP, sOK := bestEffortParser{loose: false}.Parse(line)
		lH, lU, lL, lP, lOK := bestEffortParser{loose: true}.Parse(line)
		if sOK != lOK || sH != lH || sU != lU || sL != lL || sP != lP {
			t.Fatalf("strict/loose diverged on %q: %v/%v vs %v/%v", line, sOK, sH, lOK, lH)
		}
		dH, dU, dL, dP, dOK := diagnosticParser{loose: false, bestEffort: true}.Parse(line)
		if dOK != sOK || dH != sH || dU != sU || dL != sL || dP != sP {
			t.Fatalf("debug wrapper diverged on %q", line)
		}
	}
}

// Ambiguity counters are untouched by the fallback lanes: a fallback
// admission carries AmbiguityNone (diagnostics only analyze strict-ULP
// accepts).
func TestBestEffortAmbiguityUnchanged(t *testing.T) {
	m := &Metrics{}
	p := diagnosticParser{loose: false, metrics: m, bestEffort: true}
	for _, line := range []string{glueLine, g04Line, g08Line} {
		if _, _, _, _, ok := p.Parse(line); !ok {
			t.Fatalf("fixture lost: %q", line)
		}
	}
	if m.AmbiguityTotal.Load() != 0 {
		t.Fatalf("ambiguity total = %d, want 0", m.AmbiguityTotal.Load())
	}
	if m.TmStrip.Load() != 1 || m.Anchor.Load() != 2 {
		t.Fatalf("lane counters tmStrip=%d anchor=%d, want 1/2",
			m.TmStrip.Load(), m.Anchor.Load())
	}
}

// engine counters: the ingest path ticks TmStrip/Anchor on the resolved
// builtin parser, on the fast path AND the bucketed shard path.
func TestBestEffortEngineCounters(t *testing.T) {
	for _, fastPathOff := range []bool{false, true} {
		t.Run("fastPathOff="+map[bool]string{false: "false", true: "true"}[fastPathOff], func(t *testing.T) {
			d := t.TempDir()
			in := filepath.Join(d, "in.txt")
			writeFile(t, in, glueLine+"\n"+g04Line+"\n"+g08Line+"\n"+
				"2026-11-24 10:00:00 ERROR https://x.com:login:pass\n")
			r, err := Resolve(Config{
				Inputs:      []string{in},
				Output:      filepath.Join(d, "out.txt"),
				TempDir:     filepath.Join(d, "shards"),
				Workers:     2,
				Buckets:     4,
				FastPathOff: fastPathOff,
				BestEffort:  true,
			})
			if err != nil {
				t.Fatal(err)
			}
			m := &Metrics{}
			if err := Run(context.Background(), r, m); err != nil {
				t.Fatal(err)
			}
			if got := m.TmStrip.Load(); got != 1 {
				t.Fatalf("tmStrip = %d, want 1", got)
			}
			if got := m.Anchor.Load(); got != 2 {
				t.Fatalf("anchor = %d, want 2", got)
			}
		})
	}
}

// custom-parser short-circuit: with a -parse-rules style parser the lanes
// never run and the counters stay zero.
func TestBestEffortCustomParserShortCircuit(t *testing.T) {
	d := t.TempDir()
	in := filepath.Join(d, "in.txt")
	writeFile(t, in, glueLine+"\n"+g04Line+"\n")
	dp, err := NewDelimParser("|")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Resolve(Config{
		Inputs:     []string{in},
		Output:     filepath.Join(d, "out.txt"),
		TempDir:    filepath.Join(d, "shards"),
		Workers:    2,
		Buckets:    4,
		BestEffort: true,
		Parser:     dp,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := &Metrics{}
	if err := Run(context.Background(), r, m); err != nil {
		t.Fatal(err)
	}
	if m.TmStrip.Load() != 0 || m.Anchor.Load() != 0 {
		t.Fatalf("custom parser ran the lanes: tmStrip=%d anchor=%d",
			m.TmStrip.Load(), m.Anchor.Load())
	}
}
