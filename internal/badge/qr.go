package badge

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/snowx-dev/SnowFastULP/internal/badge/qrcode"
)

// QR supplies the badge's QR payload source (nil → no QR block).
// Files: sfu/sfl mode — the whole input names, rendered as BASE NAMES only
// (2026-11-25 round 4, user opsec decision). Lines: sfs results mode (round
// 10, 2026-11-26 — supersedes basenames-only for sfs): the run's first
// RESULT LINES as written to -o/-stats output; Total is the count of lines
// the run wrote this run, the "+N more" marker source when more were
// written than the payload carries.
type QR struct {
	Files []string
	Lines []string
	Total int
}

// Layout (700x920 design space, round 14 2026-11-26: doubled QR bottom
// margin): ONE FIXED QR box for
// every badge, BOTTOM-ANCHORED at a constant slot — round 8 supersedes the
// round-6 content-anchored placement ("QR position keeps changing depending
// on the upper boxes"). The box is 300 design px square (420 output px at the
// round-18 980x1288 output), and its Y = qrBottomAnchor − qrBox where
// qrBottomAnchor = the
// inner card bottom (canvas height minus the 6px border ring) −
// qrEdgeMargin. The content height no longer moves the QR: same
// (X, Y, Pad) on every badge. The canvas is 700x910 since round 13 (round 14
// grew it to 920 for the doubled margin; output 980x1288 since round 18 —
// 2× the round-14 490x644, so the module
// floor math is unchanged in design px), and the stress
// shapes (round-12 wrap stress, worst content bottom 576) still clear the
// fixed QR slot a ≥ 9px clearance — the QR renders on EVERY realistic and
// stress card shape (the round-12 omit entries flip to renders; only
// pathological shapes like 7+ rows + library omit). Collision rule: content
// bottom must clear the QR top by ≥ qrMarginMin → else OMIT (never move or
// resize the box). The VERSION varies with the payload — the box does not:
// the encoder picks the smallest version for the payload and mod =
// box/(m+8) centers it. Max version at the module floor is v11 (251-byte
// payload — ~6 full 40-char names + `+N more`; heavier lists truncate,
// never resize). The module floor is 30/7 design px (≈ 3 output px at 630
// — round 5 raised round 4's 20/7 ≈ 2px after the decode gate: 2px modules
// failed native/full-card decoding, the phone-scan failure mode).
//
// Round 7 (2026-11-25, user decision: "go for fix"): DARK-ON-LIGHT. The box
// gains a LIGHT pad — the rounded rect (rx 12, the card language) IS the
// 4-module quiet zone, uniform light on every side — and the modules flip
// to dark. Round 7 supersedes the round-4 padless inverted render AND the
// round-5b module-size style split: every source on the 2026-11-25 phone
// scan-failure research (qr.technology, smallqrcode, minily, qrbug, scankit,
// cuttly, NN Group) flags INVERTED QRs (light modules on dark bg) as the
// root cause of scan failures on a significant share of phones, so the
// stylised/plain threshold is gone — plain flat squares EVERYWHERE (100%
// coverage, sharp corners, square finder/alignment rings + centers, no
// glow), the round-4 "rounded dots + glow" look with them. Contrast
// #050506 modules on #f3f5f2 pad ≈ 18:1, far above the ~7:1 floor. The
// SVG template hardcodes the same values.
const (
	qrBox       = 300 // fixed outer QR box, square, design px (420 output px at 1288)
	qrMarginMin = 9   // collision floor: content bottom → QR top clearance
	// qrEdgeMargin raises the QR pad's bottom edge off the inner card bottom
	// (canvas 920 − the 6px border ring = 914); the slot is Y = 914 − 26 −
	// 300 = 588 (round 14 recomputed on the taller canvas). Round 14
	// (2026-11-26, user: "safely double the space between the bottom of the
	// QR and the border") DOUBLED the margin 13 → 26; canvasH grew 910 → 920
	// with it (the stress worst bottom 576 needs canvasH ≥ 576+9+300+26+6 =
	// 917 — 920 kept the round-13 omit set; the round-18 output bump is pixels
	// only, geometry untouched). The
	// stress shapes' worst content bottom is 576 (sfl secrets-stress +
	// wrapped bullet + lib — the round-12 stress set), leaving clearance
	// 12 ≥ 9; the binder (490) clears by 98.
	// Still-omitted pathological shapes: ≥ 7 rows + library (bottom 588),
	// 8 rows + library (637), the secrets-stress + monster bullet composite
	// (619). Pinned by TestFitTableRound14 / TestQRTightLibRenders.
	qrEdgeMargin = 26
	// canvasHMax caps the round-19 adaptive height: shapes whose unfolded
	// content bottom needs more than this fold against the grown budget
	// (round-13 clamp) instead of growing forever. The round height: the
	// densest realistic shape (bottom 656) needs 656+9+300+26+6 = 997 → 1000.
	canvasHMax  = 1000
	qrModFloorN = 30 // module ≥ 30/7 design px (≈ 3 output px at 630)
	qrModFloorD = 7
	qrMaxVer    = 25        // safety cap on the version search; the box binds first
	qrPadFill   = "#f3f5f2" // the light pad IS the 4-module quiet zone
	qrPadRadius = 12        // matches the status/library frame radius language
	qrModFill   = "#050506" // dark modules (the card ground color)
	// Round-7 probe: pad fill as a subtle vertical LIGHT gradient tinted per
	// tool (accent at ≤ 8% over the base light stops). Darkest pad pixel vs
	// module #050506 must stay ≥ 10:1 (pinned from luminance in
	// TestQRPadContrast). If the tint moves native/JPEG-75 decode AT ALL,
	// drop to flat #f3f5f2.
	qrPadGradTop    = "#f8f7f2"
	qrPadGradBottom = "#eef0ee"
	qrPadGradAlpha  = 0.08
)

// qrPadGradient flips the round-7 tinted-pad probe on. FALSE is the locked
// default (flat #f3f5f2); throwaway probes/tests set it, nothing user-facing
// does.
var qrPadGradient = false

// qrAccent is the per-tool accent for the tinted-pad probe (the header
// toolGrad lead color: sfu violet, sfl red, sfs orange).
var qrAccent = map[string]string{
	"sfu": "#5A56E0",
	"sfl": "#DD2E44",
	"sfs": "#E8703A",
}

// qrBlend mixes the accent hex over the base hex at alpha a (0..1),
// per-channel linear blend, returning a lowercase #rrggbb hex.
func qrBlend(base, accent string, a float64) string {
	ch := func(h string, i int) int {
		v, _ := strconv.ParseInt(h[i:i+2], 16, 32)
		return int(v)
	}
	mix := func(b, ac int) string {
		return fmt.Sprintf("%02x", int(float64(b)*(1-a)+float64(ac)*a+0.5))
	}
	return "#" + mix(ch(base, 1), ch(accent, 1)) + mix(ch(base, 3), ch(accent, 3)) + mix(ch(base, 5), ch(accent, 5))
}

// qrText renders the payload as BASE NAMES only (2026-11-25 round 4, user:
// opsec — no paths, no tool/slug/status/numbers lines, no "files" header),
// one per line; truncation keeps the FIRST names in card order, drops
// trailing and appends the +N more marker last. One entry per input file as
// the card counted it (no dedupe). Each name passes sanitizeQLine: a
// filename is arbitrary directory-entry bytes, and a raw newline or control
// run would forge QR line structure (round-13 lane B).
func qrText(d Data, keep int) string {
	var sb strings.Builder
	for _, f := range d.QR.Files[:keep] {
		sb.WriteString(sanitizeQLine(filepath.Base(f)))
		sb.WriteByte('\n')
	}
	if more := len(d.QR.Files) - keep; more > 0 {
		fmt.Fprintf(&sb, "+%d more\n", more)
	}
	return sb.String()
}

// qrPayloadBytes builds the QR payload within the byte budget of the layout's
// max version (qrcode.MaxPayload — the encoder's own byte-mode acceptance
// limit). Filenames only, so one truncation stage remains: full list →
// truncate trailing names with the +N more marker. ok=false (no inputs, or
// even the bare marker cannot fit) → the caller omits the QR block; the run
// never fails.
func qrPayloadBytes(d Data, budget int) ([]byte, bool) {
	total := len(d.QR.Files)
	if total == 0 {
		return nil, false // no inputs → no QR block
	}
	for keep := total; keep >= 0; keep-- {
		if t := qrText(d, keep); len(t) <= budget {
			return []byte(t), true
		}
	}
	return nil, false
}

// sanitizeQLine makes one payload line safe: result lines are arbitrary
// archive bytes and input FILENAMES are arbitrary directory entries, so
// force valid UTF-8 (invalid sequences → U+FFFD), strip newline/control
// bytes (they would break the one-line-per-entry shape or forge entries),
// and consume ANSI escape sequences whole — the ESC byte drops and the
// parameters run to the sequence's final byte, so no "[31m" residue leaks
// to the phone display (round-13 lane B). Printable UTF-8 passes verbatim.
func sanitizeQLine(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	var b strings.Builder
	b.Grow(len(s))
	inEsc := false
	for _, r := range s {
		if inEsc {
			// '[' introduces a CSI sequence — keep consuming to its final
			// byte; otherwise 0x40–0x7E terminates the sequence and
			// everything between is parameters/intermediates.
			if r != '[' && r >= 0x40 && r <= 0x7e {
				inEsc = false
			}
			continue
		}
		if r == 0x1b {
			inEsc = true
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// qrLinesPayload builds the sfs results payload (2026-11-26 round 10): the
// FIRST result lines up to the byte budget (head), one per line, with the
// "+N more" marker when the run wrote more lines than the payload carries
// (Total counts every line written). An over-budget single line truncates
// the line itself (no marker) — never fail the run. ok=false only with no
// lines at all (Total == 0) → the caller omits the QR block.
func qrLinesPayload(lines []string, total, budget int) (string, bool) {
	if total == 0 || len(lines) == 0 {
		return "", false
	}
	san := make([]string, len(lines))
	for i, ln := range lines {
		san[i] = sanitizeQLine(ln)
	}
	for keep := len(san); keep >= 1; keep-- {
		t := strings.Join(san[:keep], "\n")
		if more := total - keep; more > 0 {
			t += "\n+" + strconv.Itoa(more) + " more"
		}
		if len(t) <= budget {
			return t, true
		}
	}
	return truncateUTF8(san[0], budget), true
}

// qrHasSource reports whether d.QR carries a payload source: Lines results
// mode (sfs, non-nil with a positive written total) or Files names mode
// (sfu/sfl).
func qrHasSource(d Data) bool {
	if d.QR.Lines != nil {
		return d.QR.Total > 0 && len(d.QR.Lines) > 0
	}
	return len(d.QR.Files) > 0
}

// outHFor maps a canvas height to output pixels (the round-18 1.4 scale:
// 700→980, 920→1288, 1000→1400). fitCanvasH rounds to a multiple of 10 so
// the result stays integral.
func outHFor(h int) int { return h * 14 / 10 }

// qrBottomAnchorAt is the QR pad's bottom edge on a canvas of height h: the
// inner card bottom (h minus the border ring) raised by qrEdgeMargin. The
// pad stays bottom-anchored on EVERY canvas; with the round-19 adaptive
// height the Y moves with the canvas for grown shapes (supersedes the
// round-8/9 "same (X, Y, Pad) on every badge" lock, which the adaptive
// growth intentionally re-opens — light shapes keep the old slot verbatim).
func qrBottomAnchorAt(h int) int { return h - borderInset - qrEdgeMargin }

// qrTopAt is the QR pad's top edge on a canvas of height h.
func qrTopAt(h int) int { return qrBottomAnchorAt(h) - qrBox }

// fitCanvasH grows the canvas height ONLY when the unfolded content bottom
// would collide with the base canvas's QR slot (round 19, user pick of the
// rejected-bullet round's option 1: "grow only if required"): shapes that
// fit stay byte-identical at canvasH; dense shapes grow just past the
// collision floor (bottom + qrMarginMin + the QR reserve), rounded UP to a
// multiple of 10 (keeps the 1.4 output scale integral), capped at
// canvasHMax — beyond the cap the round-13 fold clamp takes over.
func fitCanvasH(bottomUnfolded int) int {
	if bottomUnfolded+qrMarginMin <= qrTopAt(canvasH) {
		return canvasH
	}
	h := bottomUnfolded + qrMarginMin + qrBox + qrEdgeMargin + borderInset
	h = ((h + 9) / 10) * 10
	if h > canvasHMax {
		h = canvasHMax
	}
	return h
}

// qrBlock lays out and encodes the QR at the bottom-anchored slot on the
// canvas of height h (bottom = the content's bottom edge — frame or library
// box — in design space, used only for the collision check); nil when the
// payload cannot fit or the content collides. The FIXED 300px box centers
// horizontally and anchors at Y = qrBottomAnchorAt(h) − qrBox; a content
// bottom that does not clear the QR top by ≥ qrMarginMin omits the block —
// never move or resize the box (Render grows the canvas first, round 19; the
// omit survives only beyond the canvasHMax cap). The payload truncates (+N
// more) into the largest version the box supports at the module floor (v11);
// the encoder then picks the smallest version for the payload and mod =
// box/(m+8) centers it, keeping the 4-module quiet zone inside the box at
// every version. The box IS the light pad (round 7): the rounded rect drawn
// at X/Y/Pad is the quiet zone, uniform light on every side. An empty input
// list renders no block.
func qrBlock(d Data, bottom, h int) *qrV {
	if !qrHasSource(d) {
		return nil
	}
	y := qrBottomAnchorAt(h) - qrBox
	if y-bottom < qrMarginMin {
		return nil // collision: content must clear the QR top; omit, never move/resize
	}
	maxVer := 0
	for ver := 1; ver <= qrMaxVer && qrPadMin(ver) <= qrBox; ver++ {
		maxVer = ver
	}
	if maxVer == 0 {
		return nil
	}
	var payload []byte
	if d.QR.Lines != nil {
		t, ok := qrLinesPayload(d.QR.Lines, d.QR.Total, qrcode.MaxPayload(maxVer))
		if !ok {
			return nil // no result lines despite the source check; omit
		}
		payload = []byte(t)
	} else {
		p, ok := qrPayloadBytes(d, qrcode.MaxPayload(maxVer))
		if !ok {
			return nil // payload oversized despite full truncation; omit the block
		}
		payload = p
	}
	code, err := qrcode.Encode(payload, maxVer)
	if err != nil {
		return nil // payload oversized despite the cap logic; omit the block
	}
	m := code.Size()
	mod := float64(qrBox) / float64(m+8)
	x := (canvasW - qrBox) / 2
	v := &qrV{
		X: x, Y: y, Pad: qrBox, PadFill: qrPadFill,
		Path: qrGeometry(code, float64(x)+4*mod, float64(y)+4*mod, mod),
	}
	if qrPadGradient { // round-7 probe: per-tool tinted light gradient
		acc := qrAccent[d.Tool]
		v.PadFill = "url(#qrPadGrad)"
		v.GradA = qrBlend(qrPadGradTop, acc, qrPadGradAlpha)
		v.GradB = qrBlend(qrPadGradBottom, acc, qrPadGradAlpha)
	}
	return v
}

// qrGeometry builds the module geometry as PLAIN flat squares everywhere
// (round 7: dark-on-light, squares at every module size — the round-4/5b
// stylised look is superseded). Data cells skip the finder and alignment
// cells, which render as explicit square rings + square centers; all in one
// path (fill-rule evenodd punches the ring holes).
func qrGeometry(code *qrcode.Code, ox, oy, mod float64) string {
	m := code.Size()
	finders := [][2]int{{3, 3}, {m - 4, 3}, {3, m - 4}}
	aligns := code.AlignmentCenters()
	skip := func(mx, my int) bool {
		for _, c := range finders {
			if mx >= c[0]-3 && mx <= c[0]+3 && my >= c[1]-3 && my <= c[1]+3 {
				return true
			}
		}
		for _, c := range aligns {
			if mx >= c[0]-2 && mx <= c[0]+2 && my >= c[1]-2 && my <= c[1]+2 {
				return true
			}
		}
		return false
	}
	var sb strings.Builder
	rect := func(x, y, w, h float64) {
		fmt.Fprintf(&sb, "M%.2f %.2fH%.2fV%.2fH%.2fZ", x, y, x+w, y+h, x)
	}
	for my := 0; my < m; my++ {
		for mx := 0; mx < m; mx++ {
			if code.Module(mx, my) && !skip(mx, my) {
				rect(ox+float64(mx)*mod, oy+float64(my)*mod, mod, mod)
			}
		}
	}
	// Finders/alignments: square rings with square centers — the 1:1:1:1:1
	// ring/hole/center structure cv2 and phones need.
	for _, c := range finders {
		fx, fy := float64(c[0]-3)*mod, float64(c[1]-3)*mod
		rect(ox+fx, oy+fy, 7*mod, 7*mod)
		rect(ox+fx+mod, oy+fy+mod, 5*mod, 5*mod)
		rect(ox+fx+2*mod, oy+fy+2*mod, 3*mod, 3*mod)
	}
	for _, c := range aligns {
		ax, ay := float64(c[0]-2)*mod, float64(c[1]-2)*mod
		rect(ox+ax, oy+ay, 5*mod, 5*mod)
		rect(ox+ax+mod, oy+ay+mod, 3*mod, 3*mod)
		rect(ox+ax+2*mod, oy+ay+2*mod, mod, mod)
	}
	return sb.String()
}

// qrPadMin is the smallest box (design px) that keeps version ver's modules
// at the 30/7 design-px floor (≈ 3 output px at the 630 scale): the symbol
// plus its 4-module quiet zone on each side.
func qrPadMin(ver int) int {
	m := ver*4 + 17
	return ((m+8)*qrModFloorN + qrModFloorD - 1) / qrModFloorD
}

// qrV is the SVG view of the QR block: the FIXED placement box (square,
// centered in the dead band; drawn as the LIGHT pad rect, rx 12 — the pad
// is the 4-module quiet zone), the dark module geometry, and the pad fill
// (flat #f3f5f2; the round-7 probe variant fills via url(#qrPadGrad) with
// per-tool tinted stops).
type qrV struct {
	X, Y, Pad    int
	Path         string
	PadFill      string
	GradA, GradB string
}
