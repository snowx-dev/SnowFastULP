// Package badge renders the end-of-run badge shared by the sfu, sfl and sfs
// CLIs: a 980x1288 output (round 18 2026-11-27: rasterized at 2× the
// round-14 490x644 — vector master, chat apps display fit-to-width, so the
// card's perceived size is unchanged while chat upscaling downsamples sharp
// pixels instead of blowing up soft ones; round 13 2026-11-26: canvas 700
// wide — user picked 700 from the round-10 width probes; round 14 grows the
// height to 920 so the doubled QR bottom margin keeps the stress shapes' QR
// block) drawn from the 700x920 design
// viewBox — the root carries width/height 980/1288
// with viewBox="0 0 700 920" so the locked layout math scales uniformly
// (design source: design-previews.html @ b-flat/0x, flat #050506
// background; round 8 widens the layout with the canvas — frame/box/lib
// keep their left x and margins, frameW 808 / boxW 804 — so the fixed 300px
// QR box clears the bottom on EVERY current card shape; round 9 compresses
// the canvas to 900x820 / output 630x574 with a tighter vertical rhythm —
// frameTop 60, box pads 22/22, hdrGap 32, rowGap 16, libGap 12 — so the
// worst realistic shape still clears the fixed QR slot). Render emits the
// SVG master, deterministic for a
// fixed Data; callers own the slug and map their run summary numbers into
// Rows. Write rasterizes the SVG to PNG unless the resolved path ends
// .svg. Locked by the 2026-11-23 five-model design review
// (Agent/workspace/2026-11-23/badge-critique): xml:space="preserve" (tspan
// leading spaces were collapsed, gluing values to units), the content
// block anchored at a constant frameTop instead of per-badge centering,
// the status frame bound to the status (amber on PARTIAL), brand glyphs as
// inline paths (no fallback-font roulette), and the tool tag as the loudest
// header element (bold, tool gradient).
package badge

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"
)

// Seg is one styled value segment. Kind is one of "byt", "cnt", "cntm",
// "ok", "ice", "warn", "plain", "mut".
type Seg struct{ Text, Kind string }

// Bullet is one Removed-style line: "<Num> (<Pct>) <Text>". Empty Pct omits
// the parens; Num arrives verbatim (round 5: the cmd builders send no minus
// sign — the Removed label + unit text already say it's a removal).
type Bullet struct{ Num, Pct, Text string }

// Row is one label + value line; Bullets replaces Segs with stacked lines
// indented under the value column.
type Row struct {
	Label   string
	Segs    []Seg
	Bullets []Bullet
}

// Library is the ingest sub-box (sfu/sfl); nil omits it.
type Library struct{ Value, Mut string }

// Data is the full badge input.
type Data struct {
	Tool    string // "sfu" | "sfl" | "sfs"
	OK      bool   // false → ⚠ PARTIAL (amber text AND amber frame)
	Slug    string
	Rows    []Row
	Library *Library
	// QR supplies the whole input names for the QR block in the dead band
	// below the content (nil → badge unchanged, no QR block).
	QR *QR
}

const maxRows = 8

type segStyle struct {
	color string
	bold  bool
	mut   bool
}

var kindStyle = map[string]segStyle{
	"byt": {"#d7af87", true, false},
	// Round 15 (2026-11-26, user: "Unique should be closer to GREEN,
	// Removed more MUTED"): the good-news counter kind. uniq values render
	// in the uniqGrad LIGHT GREEN gradient — brighter than the status green
	// (#3fd66f) so the number reads as a VALUE, not the status word; both
	// stops ≥ 8:1 vs #050506 (measured ≈ 14.5 / 17.6, pinned). The soft
	// under-glow behind the uniq value is the round-15 user ask.
	"uniq": {"url(#uniqGrad)", true, false},
	// cnt keeps the round-7 light violet for every NON-unique counter
	// (sfu/sfl Runs/Input/Secrets/etc. AND sfs Hits — sfs has no Unique
	// row, so Hits keeps cnt and its violet).
	"cnt": {"url(#cntGrad)", true, false},
	// cntm (round 16, 2026-11-26, user: "the darker ones shouldn't be dark
	// green, more like light greyish"): the sfu Lines counter's light-grey
	// fill — #c9ccc4 reads light greyish at montage scale where the cyan
	// `ice` read dark-teal/green. Deliberately NOT a global change: `ice`
	// keeps #7DD3E8 (sfl's run-badge Lines stays cyan; variant B — ice grey
	// everywhere — was offered to the user and not picked by default).
	"cntm":  {"#c9ccc4", true, false},
	"ok":    {"#3fd66f", true, false},
	"ice":   {"#7DD3E8", true, false},
	"warn":  {"#d7a65f", false, false},
	"plain": {"#ececec", false, false},
	"mut":   {"#8f8f97", false, true},
}

func styleFor(kind string) segStyle {
	if st, ok := kindStyle[kind]; ok {
		return st
	}
	return kindStyle["plain"]
}

// uniqGlowSegs styles the row's uniq segs for the under-glow copy (the glow
// draws only the green value, so the pct suffix never blurs).
func uniqGlowSegs(r Row) []segV {
	var out []segV
	for _, s := range r.Segs {
		if s.Kind != "uniq" {
			continue
		}
		st := styleFor(s.Kind)
		out = append(out, segV{st.color, st.bold, rowFont, esc(s.Text)})
	}
	return out
}

var toolGrad = map[string][2]string{
	"sfu": {"#5A56E0", "#EE6FF8"},
	"sfl": {"#9E3A6E", "#DD2E44"},
	"sfs": {"#E8703A", "#F6C8A8"},
}

// Layout constants (design: 720x720 viewBox, 2px frame padding, radius 18
// frame /
// 16 surface, 182px label column). The content block is ANCHORED at
// frameTop on every tool — the 2026-11-23 review replaced height-based
// centering, which gave each tool a different header gap (sfs drew a
// ~200px void). Type metrics follow the approved design preview at its
// effective scale; unit/descriptor text sits at mutFont 23 (the old 21
// aliased below legibility at the 300px chat-share slot).
const (
	// Round 11 (2026-11-26, user: "I think 700 is the best one"): canvas
	// width locks at 700 (frameW 808→608, boxW 804→604 with the left x /
	// margins kept). Round 13 (2026-11-26, user: "Stress with QR") grows
	// the canvas HEIGHT so the stress shapes keep the QR: the round-12
	// stress worst content bottom is 576 (sfl secrets-stress + wrapped
	// bullet + lib), so the collision rule needs canvasH ≥ 576+9+300+
	// 26+6(borderInset) = 917 — 920 is the locked round-14 height (3px over
	// the floor, exact 70% output scale; round 14 doubled the QR bottom
	// margin, which raised the floor from round 13's 904). Output 980x1288
	// since round 18 (2× the round-14 490x644, pixels only); the header lift
	// and the compressed vertical rhythm stay (frameTop 60, headerBaseY 44).
	canvasW = 700
	canvasH = 920
	outW    = 980  // output image: 2× the round-14 490x644 (round 18, 2026-11-27:
	outH    = 1288 // user: badge text reads low-res in chat shares). Vector
	// master, so the extra pixels are free; phone/chat display is fit-to-width,
	// so the perceived card size is unchanged and chat upscaling now downsamples
	// sharp pixels instead of blowing up soft ones. The 1288 long side sits at
	// Telegram's photo-recompress cap (chat downscale is negligible — and a
	// chat downscale is the sharp regime, never an upscale). outH is the BASE
	// canvas's output height: grown shapes (round 19 adaptive height) render
	// outHFor(h).
	headerBaseY = 44
	innerPad    = 2
	frameTop    = 60
	frameX      = 46
	frameW      = 608 // round 11: narrowed with the 700 canvas, left x kept
	boxX        = 48
	boxW        = 604 // round 11: narrowed with the 700 canvas, left x kept
	frameBorder = 2
	// borderInset is the outer toolGrad ring thickness (2026-11-25 round 8:
	// 6 design px, was round 7's 10 — user: "slightly thinner"). The inner
	// dark card rect sits at this inset; the crop-survival pin is re-based
	// on it (TestRenderOuterBorderThick).
	borderInset = 6
	boxPadTop   = 22
	boxPadBot   = 22
	boxPadX     = 30
	rowFont     = 26
	mutFont     = 23
	hdrFont     = 27
	headFont    = 22
	hdrFontH    = 28
	hdrBase     = 25
	hdrGap      = 32
	labelW      = 182
	labelX      = boxX + boxPadX
	valueX      = labelX + labelW
	rowH        = 33
	rowGap      = 16
	bulletGap   = 10
	textBase    = 26 // baseline offset within a rowH row
	libGap      = 12
	libFrameH   = 81
	libBoxH     = 77
	libPadTop   = 22
	libPadX     = 30
	// Status glyph lockup: icon center x (icon ≈ 21px wide, left edge
	// lands where the old ✓ text did) and label text start (the ~9px gap
	// reads as a word space at the 300px chat-share slot).
	statusIconX = 88
	statusTextX = 108
	// Optical center of the status icon above the header baseline.
	iconLift = 9
)

func rowHeight(r Row) int {
	n := rowLineCount(r)
	if n <= 1 {
		return rowH
	}
	return n*rowH + (n-1)*bulletGap
}

// rowsBudget is the row-stack height the content may consume before the
// status frame — plus the library box when present — would run past the
// inner card bottom (h − borderInset). The round-13 canvas clamp folds
// wrapped rows against it: never clip; since round 19 the canvas grows to
// fitCanvasH first (capped at canvasHMax), so the fold only fires on
// pathological depth beyond the cap.
func rowsBudget(h int, hasLib bool) int {
	b := h - borderInset - frameTop - 2*frameBorder - boxPadTop - hdrFontH - hdrGap - boxPadBot
	if hasLib {
		b -= libGap + libFrameH
	}
	return b
}

func esc(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func bulletTail(b Bullet) string {
	if b.Pct == "" {
		return b.Text
	}
	return "(" + b.Pct + ") " + b.Text
}

type segV struct {
	Color string
	Bold  bool
	Size  int
	Text  string
}

type bulletV struct {
	Y    int
	Num  string
	Tail string
}

type rowV struct {
	LabelY    int
	Label     string
	LabelFill string // default #a0a0a8; Unique → url(#uniqGrad)
	LabelBold bool
	Segs      []segV
	Bullets   []bulletV
	// Lines: the wrap path (round 11) — non-nil when the row overflowed
	// and its grey tail wrapped. The legacy Bullets/Segs branches stay
	// byte-identical when Lines is nil.
	Lines []lineV
	Glow  bool
	// GlowSegs (round 15): the uniq value's segs only — a soft under-glow
	// behind the green number, never the pct suffix or mut tail.
	GlowSegs []segV
}

type libV struct {
	FrameY int
	BoxY   int
	BaseY  int
	Value  string
	Mut    string
}

type svgData struct {
	Tool string
	Slug string
	// SlugX: the slug right-aligns to the COMPLETE status frame's right
	// border edge — frameX + frameW (round 8; supersedes round 7's
	// inner-border alignment). Computed from the layout constants, never
	// hand-inlined in the template.
	SlugX int
	GradA string
	GradB string
	OK    bool
	// H/OutH/Hm12 (round 19 adaptive height): this render's canvas height
	// (canvasH base, grown to fitCanvasH for dense shapes), its output-pixel
	// height (outHFor), and the inner dark card's height (H − 2×borderInset).
	H        int
	OutH     int
	Hm12     int
	HeadFont int
	HdrFont  int
	HdrY     int
	IconX    int
	IconY    int
	TextX    int
	FrameY   int
	FrameH   int
	BoxY     int
	BoxH     int
	RowFont  int
	MutFont  int
	ValueX   int
	Rows     []rowV
	Lib      *libV
	QR       *qrV
}

// svgSrc: xml:space="preserve" on the root is load-bearing — callers pass
// unit segments with leading spaces (" files") and SVG's default
// whitespace handling collapses them, gluing values to units.
const svgSrc = `<svg xmlns="http://www.w3.org/2000/svg" width="980" height="{{.OutH}}" viewBox="0 0 700 {{.H}}" font-family="ui-monospace, Menlo, Consolas, monospace" xml:space="preserve">
<defs>
<linearGradient id="toolGrad" x1="0" y1="0" x2="0.42" y2="1"><stop offset="0" stop-color="{{.GradA}}"/><stop offset="1" stop-color="{{.GradB}}"/></linearGradient>
<linearGradient id="iceGrad" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#7DD3E8"/><stop offset="1" stop-color="#F2F8FC"/></linearGradient>
<linearGradient id="okGrad" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#3CC451"/><stop offset="1" stop-color="#88FF7B"/></linearGradient>
<linearGradient id="warnGrad" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#d7a65f"/><stop offset="1" stop-color="#f5d9a0"/></linearGradient>
<linearGradient id="uniqGrad" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#7ef0a5"/><stop offset="1" stop-color="#b4ffcf"/></linearGradient>
<linearGradient id="cntGrad" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="#a89bff"/><stop offset="1" stop-color="#dab3ff"/></linearGradient>
<g id="flake" fill="none" stroke="#6f93a8" stroke-width="1.6" stroke-linecap="round"><path d="M0 -7V7M-6.1 -3.5L6.1 3.5M-6.1 3.5L6.1 -3.5"/></g>
<path id="check" fill="none" stroke="#3fd66f" stroke-width="3.2" stroke-linecap="round" stroke-linejoin="round" d="M-9 0.5L-3 6.5L9 -6.5"/>
<g id="warn"><path d="M0 -9L10.5 7.5H-10.5Z" fill="#d7a65f"/><path d="M0 -3.6V2.4" stroke="#050506" stroke-width="2.4" stroke-linecap="round" fill="none"/><circle cx="0" cy="5.2" r="1.4" fill="#050506"/></g>
<filter id="softBlur" x="-40%" y="-40%" width="180%" height="180%"><feGaussianBlur stdDeviation="8"/></filter>
<filter id="textBlur" x="-30%" y="-30%" width="160%" height="160%"><feGaussianBlur stdDeviation="3"/></filter>
<filter id="uniqBloomTight" x="-40%" y="-40%" width="180%" height="180%"><feGaussianBlur stdDeviation="4"/></filter>
<filter id="uniqBloomWide" x="-60%" y="-60%" width="220%" height="220%"><feGaussianBlur stdDeviation="11"/></filter>
{{if .QR}}<linearGradient id="qrPadGrad" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="{{.QR.GradA}}"/><stop offset="1" stop-color="{{.QR.GradB}}"/></linearGradient>{{end}}
</defs>
<rect width="700" height="{{.H}}" fill="#050506"/>
<rect width="700" height="{{.H}}" rx="18" fill="url(#toolGrad)"/>
<rect x="6" y="6" width="688" height="{{.Hm12}}" rx="16" fill="#050506"/>
<use href="#flake" x="52" y="36"/>
<text x="64" y="44" font-size="{{.HeadFont}}" fill="url(#iceGrad)">SnowFastULP<tspan dx="12" letter-spacing="2" font-weight="700" fill="url(#toolGrad)">>{{.Tool}}</tspan></text>
<text x="{{.SlugX}}" y="44" font-size="{{.HeadFont}}" text-anchor="end" fill="#71838D" letter-spacing="1">{{.Slug}}</text>
<rect x="46" y="{{.FrameY}}" width="608" height="{{.FrameH}}" rx="12" fill="none" stroke="{{if .OK}}url(#okGrad){{else}}url(#warnGrad){{end}}" stroke-width="6" filter="url(#softBlur)" opacity="0.3"/>
<rect x="46" y="{{.FrameY}}" width="608" height="{{.FrameH}}" rx="12" fill="{{if .OK}}url(#okGrad){{else}}url(#warnGrad){{end}}"/>
<rect x="48" y="{{.BoxY}}" width="604" height="{{.BoxH}}" rx="10" fill="#000"/>
{{if .OK}}<g filter="url(#textBlur)" opacity="0.5"><use href="#check" x="{{.IconX}}" y="{{.IconY}}"/><text x="{{.TextX}}" y="{{.HdrY}}" font-size="{{.HdrFont}}" font-weight="700" fill="#3fd66f" letter-spacing="1">COMPLETE</text></g><use href="#check" x="{{.IconX}}" y="{{.IconY}}"/><text x="{{.TextX}}" y="{{.HdrY}}" font-size="{{.HdrFont}}" font-weight="700" fill="#3fd66f" letter-spacing="1">COMPLETE</text>{{else}}<use href="#warn" x="{{.IconX}}" y="{{.IconY}}"/><text x="{{.TextX}}" y="{{.HdrY}}" font-size="{{.HdrFont}}" font-weight="700" fill="#d7a65f" letter-spacing="1">PARTIAL</text>{{end}}
{{define "segs"}}{{range .}}<tspan fill="{{.Color}}" font-size="{{.Size}}"{{if .Bold}} font-weight="700"{{end}}>{{.Text}}</tspan>{{end}}{{end}}
{{range .Rows}}<text x="78" y="{{.LabelY}}" font-size="{{$.RowFont}}" fill="{{.LabelFill}}"{{if .LabelBold}} font-weight="700"{{end}}>{{.Label}}</text>{{if .Lines}}{{if .Glow}}<g filter="url(#textBlur)" opacity="0.5"><text x="{{(index .Lines 0).X}}" y="{{(index .Lines 0).Y}}" font-size="{{$.RowFont}}">{{template "segs" (index .Lines 0).Segs}}</text></g>{{end}}{{if .GlowSegs}}<g filter="url(#uniqBloomTight)" opacity="0.75"><text x="{{(index .Lines 0).X}}" y="{{(index .Lines 0).Y}}" font-size="{{$.RowFont}}">{{template "segs" .GlowSegs}}</text></g><g filter="url(#uniqBloomWide)" opacity="0.40"><text x="{{(index .Lines 0).X}}" y="{{(index .Lines 0).Y}}" font-size="{{$.RowFont}}">{{template "segs" .GlowSegs}}</text></g>{{end}}{{range .Lines}}<text x="{{.X}}" y="{{.Y}}" font-size="{{$.RowFont}}">{{template "segs" .Segs}}</text>{{end}}{{else}}{{if .Bullets}}{{range .Bullets}}<text x="{{$.ValueX}}" y="{{.Y}}" font-size="{{$.RowFont}}"><tspan fill="#7a9992">{{.Num}}</tspan> <tspan fill="#8f8f97" font-size="{{$.MutFont}}">{{.Tail}}</tspan></text>
{{end}}{{else}}{{if .Glow}}<g filter="url(#textBlur)" opacity="0.5"><text x="{{$.ValueX}}" y="{{.LabelY}}" font-size="{{$.RowFont}}">{{template "segs" .Segs}}</text></g>{{end}}{{if .GlowSegs}}<g filter="url(#uniqBloomTight)" opacity="0.75"><text x="{{$.ValueX}}" y="{{.LabelY}}" font-size="{{$.RowFont}}">{{template "segs" .GlowSegs}}</text></g><g filter="url(#uniqBloomWide)" opacity="0.40"><text x="{{$.ValueX}}" y="{{.LabelY}}" font-size="{{$.RowFont}}">{{template "segs" .GlowSegs}}</text></g>{{end}}<text x="{{$.ValueX}}" y="{{.LabelY}}" font-size="{{$.RowFont}}">{{template "segs" .Segs}}</text>{{end}}{{end}}
{{end}}{{if .Lib}}<rect x="46" y="{{.Lib.FrameY}}" width="608" height="81" rx="12" fill="none" stroke="url(#toolGrad)" stroke-width="6" filter="url(#softBlur)" opacity="0.3"/>
<rect x="46" y="{{.Lib.FrameY}}" width="608" height="81" rx="12" fill="url(#toolGrad)"/>
<rect x="48" y="{{.Lib.BoxY}}" width="604" height="77" rx="10" fill="#000"/>
<text x="78" y="{{.Lib.BaseY}}" font-size="{{$.RowFont}}" fill="#a0a0a8">Library</text>
<text x="{{$.ValueX}}" y="{{.Lib.BaseY}}" font-size="{{$.RowFont}}"><tspan fill="#3fd66f" font-weight="700">{{.Lib.Value}}</tspan> <tspan fill="#8f8f97" font-size="{{$.MutFont}}">{{.Lib.Mut}}</tspan></text>{{end}}{{if .QR}}<rect x="{{.QR.X}}" y="{{.QR.Y}}" width="{{.QR.Pad}}" height="{{.QR.Pad}}" rx="12" fill="{{.QR.PadFill}}"/><path d="{{.QR.Path}}" fill="#050506" fill-rule="evenodd"/>{{end}}
</svg>
`

var svgTemplate = template.Must(template.New("svg").Parse(svgSrc))

// pngMakers lists SVG→PNG rasterizers in preference order: rsvg-convert
// (crispest text), then ImageMagick 7 (magick), then 6 (convert). Each form
// reads SVG on stdin and writes PNG on stdout. The IM arms exclude the
// date:create/modify/timestamp tEXt chunks (wall-clock + TZ offset — an
// opsec leak in a badge meant for sharing; rsvg-convert adds none by
// default, no define needed there).
var pngMakers = [][]string{
	{"rsvg-convert"},
	{"magick", "-define", "png:exclude-chunk=date,time", "svg:-", "png:-"},
	{"convert", "-define", "png:exclude-chunk=date,time", "svg:-", "png:-"},
}

// rasterize converts the SVG master to PNG bytes via the first converter on
// PATH. None found → error naming the fix; nothing has been written.
func rasterize(svg []byte) ([]byte, error) {
	for _, args := range pngMakers {
		bin, err := exec.LookPath(args[0])
		if err != nil {
			continue
		}
		cmd := exec.Command(bin, args[1:]...)
		cmd.Stdin = bytes.NewReader(svg)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			continue
		}
		if png := out.Bytes(); bytes.HasPrefix(png, []byte("\x89PNG")) {
			return png, nil
		}
	}
	return nil, fmt.Errorf("badge: no svg rasterizer on PATH (install librsvg or ImageMagick), or point -badge at a .svg file")
}

// Render returns the SVG badge master (980x1288 output on the 700x920 design
// viewBox, round 18 2× bump on the round-14 490x644). Panics on >8 rows or an
// unknown tool (programmer error; callers are fixed-shape).
func Render(d Data) []byte {
	if len(d.Rows) > maxRows {
		panic(fmt.Sprintf("badge: %d rows exceeds max %d", len(d.Rows), maxRows))
	}
	grad, ok := toolGrad[d.Tool]
	if !ok {
		panic("badge: unknown tool " + d.Tool)
	}
	// Per-row wrap layout + canvas-bottom clamp (round 13, review A3): a
	// row's wrapped depth folds so the status frame — plus the library box
	// when present — never runs past the inner card bottom. Plain/legacy
	// rows (1 line) never trigger it; only pathological wrap depth does.
	type rowPre struct {
		lines []lineV
		glow  bool
		h     int
	}
	pre := make([]rowPre, len(d.Rows))
	// Pass 1 (unfolded): wrap every row with no clamp — the UNFOLDED
	// content bottom decides whether the canvas grows (round 19 adaptive
	// height: light shapes stay byte-identical, dense shapes grow past the
	// QR collision floor instead of omitting the block).
	rowsHU, accU := 0, 0
	for i, r := range d.Rows {
		p := rowPre{}
		if i > 0 {
			accU += rowGap
			rowsHU += rowGap
		}
		if wrapMode != "single" {
			if len(r.Bullets) > 0 {
				clamped := false
				for _, b := range r.Bullets {
					p.lines = append(p.lines, bulletLines(b)...)
					clamped = clamped || monoW(b.Num, rowFont) > availW()
				}
				if len(p.lines) == len(r.Bullets) && !clamped {
					p.lines = nil // nothing wraps → the legacy branch, byte-stable
				}
			} else {
				p.lines, p.glow = segRowLines(r)
			}
		}
		n := 1
		if p.lines != nil {
			n = len(p.lines)
		} else if len(r.Bullets) > 0 {
			n = len(r.Bullets)
		}
		p.h = rowH
		if n > 1 {
			p.h = n*rowH + (n-1)*bulletGap
		}
		accU += p.h
		rowsHU += p.h
		pre[i] = p
	}
	// Round 19 adaptive height (user pick: grow ONLY when required — the
	// rejected-bullet round's option 1): dense shapes grow just past the QR
	// collision floor (capped at canvasHMax); every shape that already fit
	// stays byte-identical at canvasH.
	bottomU := frameTop + 2*frameBorder + boxPadTop + hdrFontH + hdrGap + rowsHU + boxPadBot
	if d.Library != nil {
		bottomU += libGap + libFrameH
	}
	H := fitCanvasH(bottomU)
	budget := rowsBudget(H, d.Library != nil)
	// Pass 2: the round-13 fold clamp against the (possibly grown) budget —
	// pathological wrap depth beyond the cap folds with a trailing ellipsis.
	rowsH, acc := 0, 0
	for i := range pre {
		p := &pre[i]
		if i > 0 {
			acc += rowGap
			rowsH += rowGap
		}
		n := 1
		if p.lines != nil {
			n = len(p.lines)
		} else if len(d.Rows[i].Bullets) > 0 {
			n = len(d.Rows[i].Bullets)
		}
		if acc+p.h > budget {
			allowed := (budget - acc + bulletGap) / (rowH + bulletGap)
			if allowed < 1 {
				allowed = 1
			}
			if allowed < n {
				p.lines = foldLines(p.lines, allowed)
				p.h = allowed*rowH + (allowed-1)*bulletGap
			}
		}
		acc += p.h
		rowsH += p.h
	}
	// The greedy fold is row-local: early rows stay unfolded, so a shape
	// beyond the canvasHMax cap can still overflow (each over-budget tail
	// row clamps to 1 line but the stack keeps growing). Shave the deepest
	// wrapped row one line at a time until the stack fits the budget —
	// ≤ maxRows single-line rows always do (A3 invariant: never run past
	// the inner card bottom).
	for acc > budget {
		deepest, deep := -1, 1
		for i := range pre {
			if l := len(pre[i].lines); l > deep {
				deep = l
				deepest = i
			}
		}
		if deepest < 0 || deep < 2 {
			break // nothing foldable left; must not happen at ≤ maxRows rows
		}
		pre[deepest].lines = foldLines(pre[deepest].lines, deep-1)
		pre[deepest].h = (deep-1)*rowH + (deep-2)*bulletGap
		rowsH, acc = 0, 0
		for i := range pre {
			if i > 0 {
				acc += rowGap
				rowsH += rowGap
			}
			acc += pre[i].h
			rowsH += pre[i].h
		}
	}
	boxH := boxPadTop + hdrFontH + hdrGap + rowsH + boxPadBot
	frameH := boxH + 2*frameBorder
	top := frameTop // constant anchor: same header gap on every tool
	boxY := top + frameBorder
	v := svgData{
		Tool:     esc(d.Tool),
		Slug:     esc(d.Slug),
		SlugX:    frameX + frameW,
		GradA:    grad[0],
		GradB:    grad[1],
		OK:       d.OK,
		H:        H,
		OutH:     outHFor(H),
		Hm12:     H - 2*borderInset,
		HeadFont: headFont,
		HdrFont:  hdrFont,
		HdrY:     boxY + boxPadTop + hdrBase,
		IconX:    statusIconX,
		IconY:    boxY + boxPadTop + hdrBase - iconLift,
		TextX:    statusTextX,
		FrameY:   top,
		FrameH:   frameH,
		BoxY:     boxY,
		BoxH:     boxH,
		RowFont:  rowFont,
		MutFont:  mutFont,
		ValueX:   valueX,
	}
	rowsTop := boxY + boxPadTop + hdrFontH + hdrGap
	off := 0
	for i, r := range d.Rows {
		y := rowsTop + off
		p := pre[i]
		rv := rowV{LabelY: y + textBase, Label: esc(r.Label), LabelFill: "#a0a0a8"}
		if r.Label == "Unique" {
			rv.LabelFill = "url(#uniqGrad)"
			rv.LabelBold = true
		}
		// Round 15 / C1: Unique count dual phosphor-bleed under-glow
		// (tight+wide); share mut never included (uniqGlowSegs Kind==uniq).
		if ug := uniqGlowSegs(r); len(ug) > 0 {
			rv.GlowSegs = ug
		}
		// Round 11 wrap path: when the row overflows the value column,
		// its lines come from bulletLines/segRowLines (laid out in the
		// pre-pass above, clamped to the canvas budget); Y lands per line
		// slot. Nothing overflows (or detection off) → the legacy branch,
		// byte-identical to pre-round-11 output.
		lines := p.lines
		if lines != nil {
			for j := range lines {
				lines[j].Y = y + j*(rowH+bulletGap) + textBase
			}
			rv.Lines = lines
			rv.Glow = p.glow
		} else if len(r.Bullets) > 0 {
			for i, b := range r.Bullets {
				rv.Bullets = append(rv.Bullets, bulletV{
					Y:    y + i*(rowH+bulletGap) + textBase,
					Num:  esc(b.Num),
					Tail: esc(bulletTail(b)),
				})
			}
		} else {
			for _, s := range r.Segs {
				st := styleFor(s.Kind)
				size := rowFont
				if st.mut {
					size = mutFont
				}
				rv.Segs = append(rv.Segs, segV{
					Color: st.color, Bold: st.bold, Size: size, Text: esc(s.Text),
				})
				if s.Kind == "ok" {
					rv.Glow = true
				}
			}
		}
		v.Rows = append(v.Rows, rv)
		off += p.h + rowGap
	}
	if d.Library != nil {
		ly := top + frameH + libGap
		v.Lib = &libV{
			FrameY: ly,
			BoxY:   ly + frameBorder,
			BaseY:  ly + frameBorder + libPadTop + textBase,
			Value:  esc(d.Library.Value),
			Mut:    esc(d.Library.Mut),
		}
	}
	// QR block: centered horizontally in the dead band below the content
	// (below the library box when present). nil QR or no room → nothing.
	if d.QR != nil {
		bottom := top + frameH
		if v.Lib != nil {
			bottom = v.Lib.FrameY + libFrameH
		}
		v.QR = qrBlock(d, bottom, H)
	}
	var buf bytes.Buffer
	if err := svgTemplate.Execute(&buf, v); err != nil {
		panic("badge: template: " + err.Error())
	}
	return buf.Bytes()
}

// expandTilde expands a leading ~ (bare, or with / or \ separator) to the
// user's home, like the config loader's path resolution; a mid-path ~ stays
// verbatim. On failure the path is returned unchanged.
func expandTilde(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") && !strings.HasPrefix(path, `~\`) {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	return home + path[1:] // keep the remainder (incl. trailing sep) verbatim
}

// resolveWritePath applies the dir-hint rule: leading-~ expansion, then raw
// trailing separator, then Clean, then Stat (existing directory), matching
// outdir.IsDirHint order. The dir-hint file name is badge-<tool>.png, stamped
// to badge-<tool>-<stamp>.png when stamp is non-empty (the badge exports PNG
// by default; an explicit .svg path keeps the SVG master).
func resolveWritePath(path, tool, stamp string) string {
	name := "badge-" + tool + ".png"
	if stamp != "" {
		name = "badge-" + tool + "-" + stamp + ".png"
	}
	path = expandTilde(path)
	if strings.HasSuffix(path, "/") || strings.HasSuffix(path, string(os.PathSeparator)) {
		return filepath.Join(path, name)
	}
	clean := filepath.Clean(path)
	if info, err := os.Stat(clean); err == nil && info.IsDir() {
		return filepath.Join(clean, name)
	}
	return clean
}

// Write renders d and writes the badge to the path resolved by the dir-hint
// rule: PNG by default, or the SVG master verbatim when the resolved path
// ends .svg. A leading ~ expands to the home directory. A dir hint —
// trailing separator or existing directory (raw check first, then Clean,
// then Stat, matching outdir.IsDirHint order) — names a directory and the
// file becomes <dir>/badge-<tool>.png (legacy name: Write is reached with
// already-resolved paths from the cmd call sites, which stamp the name via
// ResolveWriteTarget first); anything else is the file path.
// Missing parents are created; an existing file is overwritten. PNG needs
// a rasterizer on PATH (rsvg-convert, magick or convert); without one
// nothing is written and the error says so.
func Write(path string, d Data) error {
	p := resolveWritePath(path, d.Tool, "")
	data := Render(d)
	if !strings.EqualFold(filepath.Ext(p), ".svg") {
		png, err := rasterize(data)
		if err != nil {
			return err
		}
		data = png
	}
	if dir := filepath.Dir(p); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("badge: create parent dir: %w", err)
		}
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return fmt.Errorf("badge: write: %w", err)
	}
	return nil
}
