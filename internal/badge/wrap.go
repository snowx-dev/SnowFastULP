package badge

// Round 11 counter-overflow → multiline (2026-11-26, user: "Focus on
// identifying when counters are too high and we need to go multiline").
// Detection mirrors the TUI's own rule (cmd/sfu/tui.go renderRemovedRows:
// measure the rendered value against the available inner width, wrap what
// doesn't fit) with the badge's font metrics substituted for terminal
// cells: per-char advance of the monospace stack (the same math the
// round-10 ink-extent probe measured) vs the value column's budget. When a
// row overflows, ONLY the grey muted tail wraps to the next line(s) — the
// colored counter (number + parens share) stays on line 1 with the number.
// Truncation is the last resort: a row wraps at most maxExtraLines extra
// lines, then the last kept line ends with an ellipsis. Never overlap,
// never overflow, never fail.

import "strings"

const (
	// monoAdv: per-char advance of the badge's monospace stack as a
	// fraction of the font size. rsvg resolves ui-monospace → DejaVu Sans
	// Mono (0.602 em); the round-10 ink-extent probe measured ≈ 0.600 on
	// the sample rows. ponytail: fixed constant, no per-machine font
	// detection — a machine resolving a different mono font (Consolas
	// 0.55) only shifts the wrap threshold a few px; the maxExtraLines +
	// ellipsis clamp still bounds the layout everywhere.
	monoAdv = 0.602
	// wrapPad: breathing room kept between a line's end and the content
	// box's inner right edge. The value column may already reach into the
	// box pad (round-10 probe: the worst row keeps a 20.6px margin at 700),
	// so the budget runs to the box edge minus this pad — not to boxPadX.
	wrapPad = 6
	// wrapIndent: variant B's wrapped-line indent (~1 tab ≈ 2ch at
	// rowFont).
	wrapIndent = 32
	// maxExtraLines: hard clamp on wrapped lines per row; beyond it the
	// last kept line ends with an ellipsis and the rest is dropped.
	maxExtraLines = 2
)

// wrapMode selects the wrapped lines' alignment. Round 13 LOCKS variant C
// (user, 2026-11-26: "I prefer C but am worried about even bigger numbers.
// If implemented clean for that, go C") — wrapped lines align under the
// grey tail's line-1 start column, HARDENED for big counters (wrapX's
// cAnchorX clamp + wrapChunks' counter-integrity floor, which degrade the
// anchor left toward A when a counter would otherwise break or the wrap
// column would get gappy). "A"/"B" stay as probe geometry only;
// "single" = detection off (the legacy single-line render; probes only,
// nothing user-facing sets it).
var wrapMode = "C"

// cAnchorX caps variant C's wrapped-line anchor: the wrap column keeps at
// least ~8 muted-font chars of width (~111 design px). A realistic
// billions counter (13ch, tail start ≈ 471) stays unclamped and reads as
// C; monsters (16+ digits pushing the tail start past ~535) clamp the
// anchor left — degrading gracefully toward A instead of wrapping into a
// gappy sliver or past the frame edge.
func cAnchorX() int { return valueX + availW() - monoW("12345678", mutFont) }

// availW is the value column's width budget: valueX to the content box's
// inner right edge, minus the breathing pad.
func availW() int { return boxX + boxW - valueX - wrapPad }

// monoW estimates a string's rendered width in design px at font size.
func monoW(s string, size int) int {
	return int(float64(len([]rune(s)))*float64(size)*monoAdv + 0.5)
}

// wrapX: the wrapped lines' x under the active variant. startX is where
// the first wrapped chunk would have sat on line 1 (variant C's column —
// for bullets the grey tail's start right after the counter, for segs
// rows the first mut seg's line-1 x). C clamps to cAnchorX.
func wrapX(startX int) int {
	switch wrapMode {
	case "B":
		return valueX + wrapIndent
	case "C":
		if x := startX; x > cAnchorX() {
			return cAnchorX()
		} else if x >= valueX {
			return x
		}
	}
	return valueX // A and the locked default's floor
}

// lineV is one rendered value line of a row: explicit x/baseline + styled
// segs (the template's "segs" helper emits each).
type lineV struct {
	X, Y int
	Segs []segV
}

// chunk is one wrap unit: a string at a font size with its seg style.
// noBreak marks a colored counter's chunk (splitClamp) — it never splits
// across lines.
type chunk struct {
	text    string
	st      segStyle
	size    int
	noBreak bool
}

func (c chunk) w() int { return monoW(c.text, c.size) }

// bulletNumSt/mutSt: the Removed bullet's hardcoded colors (round 15: the
// template's muted #7a9992 num — no bold, the demotion — and grey #8f8f97
// tail).
var (
	bulletNumSt = segStyle{color: "#7a9992"}
	mutSt       = segStyle{color: "#8f8f97", mut: true}
)

// bulletLines lays out one Removed bullet as lines: line 1 = the muted num +
// the counter (num + share NEVER wrap — the counter stays with the number)
// + as many grey words as fit; lines 2+ = the remaining grey words at the
// variant's wrap x. len==1 → no wrap; the caller renders the legacy single
// <text>, so a fitting bullet stays byte-stable.
func bulletLines(b Bullet) []lineV {
	avail := availW()
	num := b.Num
	if w := monoW(num, rowFont); w > avail { // degenerate: clamp the number
		return []lineV{{X: valueX, Segs: []segV{
			{bulletNumSt.color, bulletNumSt.bold, rowFont, esc(clampToW(num, rowFont, avail))}}}}
	}
	cum := monoW(num, rowFont)
	line1 := lineV{X: valueX, Segs: []segV{{bulletNumSt.color, bulletNumSt.bold, rowFont, esc(num)}}}
	if b.Pct != "" { // the share stays with the counter, never wraps
		share := " (" + b.Pct + ")"
		if w := monoW(share, mutFont); cum+w > avail { // big-number guard: a
			// counter so wide the share no longer fits clamps the share
			// (a percentage, not the number) so line 1 never pastes ink
			// past the value budget.
			share = clampToW(share, mutFont, avail-cum)
		}
		line1.Segs = append(line1.Segs, segV{mutSt.color, false, mutFont, esc(share)})
		cum += monoW(share, mutFont)
	}
	words := strings.Fields(b.Text)
	rest := words[:0:0]
	for i, w := range words {
		need := monoW(" "+w, mutFont)
		if cum+need > avail {
			rest = words[i:]
			break
		}
		if len(line1.Segs) == 1 { // empty Pct: the tail seg starts here
			line1.Segs = append(line1.Segs, segV{Color: mutSt.color, Size: mutFont})
		}
		line1.Segs[len(line1.Segs)-1].Text += esc(" " + w)
		cum += need
	}
	if len(rest) == 0 {
		return []lineV{line1}
	}
	// Variant C's column: the grey tail's OWN start on line 1 — right
	// after the counter (number + space), before the share/words.
	tailStart := valueX + monoW(num, rowFont) + monoW(" ", mutFont)
	chunks := make([]chunk, len(rest))
	for i, w := range rest {
		chunks[i] = chunk{w, mutSt, mutFont, false}
	}
	return wrapChunks([]lineV{line1}, chunks, tailStart)
}

// segRowLines lays out a plain segs row when it overflows; lines==nil → it
// fits, the caller renders legacy (byte-stable). Line 1 keeps whole segs up
// to the budget; everything from the first seg that crosses it wraps with
// seg styles preserved. A bare " · " separator stranded at the line-1 end
// drops (it glues to what follows, never what precedes).
func segRowLines(r Row) (lines []lineV, glow bool) {
	avail := availW()
	segs := make([]segV, 0, len(r.Segs))
	tot, cum, cut := 0, 0, -1
	for _, s := range r.Segs {
		st := styleFor(s.Kind)
		size := rowFont
		if st.mut {
			size = mutFont
		}
		if s.Kind == "ok" {
			glow = true
		}
		segs = append(segs, segV{st.color, st.bold, size, esc(s.Text)})
		tot += monoW(s.Text, size)
	}
	if tot <= avail {
		return nil, glow
	}
	for i, sv := range segs {
		if cum+monoW(unescape(sv.Text), sv.Size) > avail {
			cut = i
			break
		}
		cum += monoW(unescape(sv.Text), sv.Size)
	}
	var chunks []chunk
	for i, sv := range segs[cut:] {
		chunks = append(chunks, segChunks(sv, splitModeFor(r.Segs[cut+i].Kind))...)
	}
	if cut == 0 { // even the first seg crosses: the whole row flows as chunks
		return wrapChunks(nil, chunks, valueX), glow
	}
	// A trailing separator glues the wrapped continuation to line 1 — at a
	// break it glues nothing, so it drops instead of stranding.
	if cut > 1 {
		last := unescape(segs[cut-1].Text)
		if strings.TrimSpace(last) == "·" {
			cut--
			cum -= monoW(last, segs[cut].Size)
		}
	}
	// Variant C's column: the grey tail's line-1 start — the first mut
	// seg's own x (the tail region the wrapped lines align under).
	// Without a mut seg on line 1 the first wrapped chunk's own x.
	startX := valueX + cum
	if wrapMode == "C" {
		w := 0
		for _, s := range r.Segs {
			if s.Kind == "mut" {
				startX = valueX + w
				break
			}
			st := styleFor(s.Kind)
			size := rowFont
			if st.mut {
				size = mutFont
			}
			w += monoW(s.Text, size)
		}
	}
	return wrapChunks([]lineV{{X: valueX, Segs: segs[:cut]}}, chunks, startX), glow
}

// splitMode picks a seg's wrap-unit granularity.
type splitMode int

const (
	splitClamp splitMode = iota // colored counters never break: oversized clamps
	splitWords                  // mut tails break at spaces
	splitAny                    // plain segs (the sfs query) break anywhere — a pattern, not prose
)

func splitModeFor(kind string) splitMode {
	switch kind {
	case "mut":
		return splitWords
	case "plain":
		return splitAny
	}
	return splitClamp
}

// segChunks turns one seg into wrap units: itself when it fits a whole
// line-cap; otherwise splitWords → its words, splitAny → left whole for
// wrapChunks to char-split, splitClamp → a single clamped unit.
func segChunks(sv segV, mode splitMode) []chunk {
	s := unescape(sv.Text)
	st := segStyle{sv.Color, sv.Bold, false}
	if monoW(s, sv.Size) <= availW() {
		return []chunk{{s, st, sv.Size, mode == splitClamp}}
	}
	if mode == splitWords {
		ws := strings.Fields(s)
		cs := make([]chunk, len(ws))
		for i, w := range ws {
			cs[i] = chunk{w, st, sv.Size, false}
		}
		return cs
	}
	if mode == splitClamp {
		return []chunk{{clampToW(s, sv.Size, availW()), st, sv.Size, true}}
	}
	return []chunk{{s, st, sv.Size, false}}
}

// wrapChunks fills the wrapped lines after lines[0] (nil lines → it builds
// the whole flow) from chunks, at x = wrapX(startX), each line capped at
// avail − (x − valueX). A chunk that doesn't fit the remainder moves to the
// next line whole; an oversized unit (wider than a whole line) fills its
// line and continues on the next (splitFit). A bare " · " chunk at a line
// end drops (a separator glues forward, never backward). At most
// maxExtraLines extra lines: the excess folds into a trailing ellipsis.
func wrapChunks(lines []lineV, chunks []chunk, startX int) []lineV {
	x := wrapX(startX)
	cap := availW() - (x - valueX)
	if wrapMode == "C" {
		// Counter-integrity floor (round 13 hardening): a colored counter
		// never breaks mid-number. When the wrap column is narrower than
		// the counter and the grey tail that belongs to it, widen the
		// column — anchor left toward A — until that group fits whole.
		need, n := 0, 0
		for _, c := range chunks {
			if n == 0 && !c.noBreak {
				continue // the group starts at the flow's first counter
			}
			if n > 0 && (c.noBreak || strings.TrimSpace(c.text) == "·") {
				break // the counter's own tail ends here
			}
			if n > 0 && !strings.HasPrefix(c.text, " ") {
				need += monoW(" ", c.size) // the flow's glue space
			}
			need += c.w()
			n++
		}
		if need > cap {
			if need > availW() {
				need = availW() // ponytail: a monster group still splits after the counter
			}
			cap = need
			x = valueX + availW() - cap
		}
	}
	var cur []chunk
	curW := 0
	flush := func() {
		for len(cur) > 1 && strings.TrimSpace(cur[len(cur)-1].text) == "·" {
			cur = cur[:len(cur)-1] // stranded separator: drop
		}
		if len(cur) == 0 {
			return
		}
		segs := make([]segV, len(cur))
		for i, c := range cur {
			segs[i] = segV{c.st.color, c.st.bold, c.size, esc(c.text)}
		}
		lines = append(lines, lineV{X: x, Segs: segs})
		cur, curW = nil, 0
	}
	pending := chunks
	for len(pending) > 0 {
		c := pending[0]
		pending = pending[1:]
		// A bare " · " separator glues forward, never backward: at a line
		// START it would render a leading glyph + double space before the
		// continuation (round-13 lane A) — drop it like the line-end case.
		if curW == 0 && strings.TrimSpace(c.text) == "·" {
			continue
		}
		sp := 0
		if curW > 0 && !strings.HasPrefix(c.text, " ") &&
			!strings.HasSuffix(cur[len(cur)-1].text, " ") {
			sp = monoW(" ", c.size) // glue space only when neither side has one
		}
		if curW+sp+c.w() > cap {
			flush()
			sp = 0
		}
		if curW == 0 { // a line starts clean: no leading glue space
			c.text = strings.TrimLeft(c.text, " ")
		} else if sp > 0 {
			c.text = " " + c.text
		}
		if c.w() > cap { // oversized
			if c.noBreak { // a colored counter never shatters mid-number —
				// clamp it whole to the line cap (a later group's counter
				// never reaches the splitFit path; round-13 lane A).
				if cl := clampToW(c.text, c.size, cap); cl != "" {
					cur = append(cur, chunk{cl, c.st, c.size, true})
				}
				flush()
				continue
			}
			head, rest := splitFit(c, cap)
			cur = append(cur, head)
			flush()
			if rest.text != "" {
				pending = append([]chunk{rest}, pending...)
			}
			continue
		}
		curW += sp + c.w()
		cur = append(cur, c)
	}
	flush()
	return foldLines(lines, 1+maxExtraLines)
}

// foldLines trims a wrapped flow to at most maxLines lines, the last kept
// line ending with an ellipsis (clamped when the line is full). Each line's
// own cap = availW − (its x − valueX). Shared by wrapChunks' maxExtraLines
// clamp and Render's canvas-bottom clamp (round-13 review A3).
func foldLines(lines []lineV, maxLines int) []lineV {
	if maxLines >= len(lines) {
		return lines
	}
	lines = lines[:maxLines]
	last := &lines[len(lines)-1]
	cap := availW() - (last.X - valueX)
	segs := last.Segs
	e := monoW("…", segs[len(segs)-1].Size)
	w := 0
	for _, sv := range segs {
		w += monoW(unescape(sv.Text), sv.Size)
	}
	lv := &segs[len(segs)-1]
	if w+e > cap {
		rest := w - monoW(unescape(lv.Text), lv.Size)
		lv.Text = esc(clampToW(unescape(lv.Text), lv.Size, cap-e-rest))
	} else {
		lv.Text += "…"
	}
	last.Segs = segs
	return lines
}

// splitFit splits an oversized chunk so head's width ≤ cap and rest carries
// the remainder (empty when the whole chunk fit).
func splitFit(c chunk, cap int) (chunk, chunk) {
	r := []rune(c.text)
	i := len(r)
	for i > 1 && monoW(string(r[:i]), c.size) > cap {
		i--
	}
	if i == len(r) {
		return c, chunk{}
	}
	return chunk{string(r[:i]), c.st, c.size, c.noBreak}, chunk{string(r[i:]), c.st, c.size, c.noBreak}
}

// unescape reverses esc for width math (EscapeText only produces &amp;
// &lt; &gt; &#39; &#34;).
func unescape(s string) string {
	r := strings.NewReplacer("&lt;", "<", "&gt;", ">", "&#39;", "'", "&#34;", "\"", "&amp;", "&")
	return r.Replace(s)
}

// clampToW cuts s so monoW(s, size) ≤ cap, ending with "…" when it cut.
// A cap narrower than even the ellipsis returns "" — the caller drops the
// piece entirely (never 4px of stray ink past the budget; round-13 lane A).
func clampToW(s string, size, cap int) string {
	if monoW(s, size) <= cap {
		return s
	}
	r := []rune(s)
	for i := len(r) - 1; i > 0; i-- {
		if monoW(string(r[:i])+"…", size) <= cap {
			return string(r[:i]) + "…"
		}
	}
	if monoW("…", size) <= cap {
		return "…"
	}
	return ""
}

// rowLineCount is the row's total rendered line count (wrap-aware); the
// legacy counts (bullets = one line each, plain rows = one line) fall out
// when nothing overflows or detection is off.
func rowLineCount(r Row) int {
	if wrapMode == "single" {
		if len(r.Bullets) > 0 {
			return len(r.Bullets)
		}
		return 1
	}
	if len(r.Bullets) > 0 {
		n := 0
		for _, b := range r.Bullets {
			n += len(bulletLines(b))
		}
		return n
	}
	if len(r.Segs) > 0 {
		if lines, _ := segRowLines(r); lines != nil {
			return len(lines)
		}
	}
	return 1
}
