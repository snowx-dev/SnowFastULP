package badge

// Round 10 (2026-11-26) MORE-VERTICAL format probes — env-gated, pure
// render, NOT merged template changes. The 900x820 design (PNG 630x574,
// aspect 1.10) reads "very square"; this probe renders the SAME sample
// badge (one per tool, worst-realistic content) at narrower design widths
// (H fixed 820) and MEASURES the two fit risks per variant:
//   - the header line (SnowFastULP>tool + right-aligned slug): head ink end
//     vs slug ink start, rendered separately for unambiguous measurement;
//   - the value rows + library value: rightmost ink vs the content box's
//     right edge.
// Set BADGE_VARIANT_PROBE_DIR to a writable path to run (go test
// ./internal/badge -run TestRenderWidthVariantsProbe); the test writes
// badge-<tool>-<W>.png plus measure.txt there and Skips otherwise.

import (
	"bytes"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"

	"github.com/snowx-dev/SnowFastULP/internal/badge/qrcode"
)

// probeVariants: candidate design widths (H fixed 820). 630x574 → aspect
// 900/820 = 1.10; each variant raises it by narrowing W. A is skipped
// (820x820 = 1.00, square-ER).
var probeVariants = []struct{ w, outW int }{
	{900, 1260}, // current reference (for side-by-side)
	{780, 1092}, // B
	{740, 1036}, // C
	{700, 980},  // D
	{660, 924},  // E
	{620, 868},  // F
}

// probeTemplate: svgSrc with every canvas-width-dependent number swapped for
// template fields. H (920), the vertical rhythm, fonts, and all Y geometry
// are UNCHANGED from the locked round-14 layout.
var probeTemplate = template.Must(template.New("probe").
	Funcs(template.FuncMap{}).Parse(strings.NewReplacer(
	`width="980" height="{{.OutH}}" viewBox="0 0 700 {{.H}}"`, `width="{{.OutW}}" height="1288" viewBox="0 0 {{.W}} 920"`,
	`<rect width="700" height="{{.H}}"`, `<rect width="{{.W}}" height="920"`,
	`width="688" height="{{.Hm12}}"`, `width="{{.Wm12}}" height="908"`,
	`width="608"`, `width="{{.FrameW}}"`,
	`width="604"`, `width="{{.BoxW}}"`,
).Replace(svgSrc)))

// probeSvg is svgData plus the width fields the probe template references.
type probeSvg struct {
	svgData
	W, OutW, Wm12, FrameW, BoxW int
	// H/OutH/Hm12: the probe renders the BASE canvas only (920/1288/908).
	H, OutH, Hm12 int
}

// renderAtWidth lays out d on a W-wide canvas (H fixed 820) with the SAME
// vertical math as Render: only the horizontal numbers move with W (frameW
// = W−92, boxW = W−96, slug right edge, QR centered on the new width).
func renderAtWidth(d Data, w, rowFontV, mutFontV int) []byte {
	frameW := w - 2*frameX
	boxW := w - 2*boxX
	grad := toolGrad[d.Tool]
	rowsH := 0
	for i, r := range d.Rows {
		if i > 0 {
			rowsH += rowGap
		}
		rowsH += rowHeight(r)
	}
	boxH := boxPadTop + hdrFontH + hdrGap + rowsH + boxPadBot
	frameH := boxH + 2*frameBorder
	top := frameTop
	boxY := top + frameBorder
	v := svgData{
		Tool: esc(d.Tool), Slug: esc(d.Slug), SlugX: frameX + frameW,
		GradA: grad[0], GradB: grad[1], OK: d.OK,
		HeadFont: headFont, HdrFont: hdrFont,
		HdrY: boxY + boxPadTop + hdrBase, IconX: statusIconX,
		IconY: boxY + boxPadTop + hdrBase - iconLift, TextX: statusTextX,
		FrameY: top, FrameH: frameH, BoxY: boxY, BoxH: boxH,
		// rowFontV/mutFontV: the probe's label/value fonts (natural =
		// the locked 26/23; the shrunk 620 render passes ~23/20 — a
		// DEMONSTRATION variant, never silently merged).
		RowFont: rowFontV, MutFont: mutFontV, ValueX: valueX,
	}
	rowsTop := boxY + boxPadTop + hdrFontH + hdrGap
	off := 0
	for _, r := range d.Rows {
		y := rowsTop + off
		rv := rowV{LabelY: y + textBase, Label: esc(r.Label)}
		if len(r.Bullets) > 0 {
			for i, b := range r.Bullets {
				rv.Bullets = append(rv.Bullets, bulletV{Y: y + i*(rowH+bulletGap) + textBase, Num: esc(b.Num), Tail: esc(bulletTail(b))})
			}
		} else {
			for _, s := range r.Segs {
				st := styleFor(s.Kind)
				size := rowFont
				if st.mut {
					size = mutFont
				}
				rv.Segs = append(rv.Segs, segV{Color: st.color, Bold: st.bold, Size: size, Text: esc(s.Text)})
				if s.Kind == "ok" {
					rv.Glow = true
				}
			}
		}
		v.Rows = append(v.Rows, rv)
		off += rowHeight(r) + rowGap
	}
	if d.Library != nil {
		ly := top + frameH + libGap
		v.Lib = &libV{FrameY: ly, BoxY: ly + frameBorder, BaseY: ly + frameBorder + libPadTop + textBase,
			Value: esc(d.Library.Value), Mut: esc(d.Library.Mut)}
	}
	if d.QR != nil {
		bottom := top + frameH
		if v.Lib != nil {
			bottom = v.Lib.FrameY + libFrameH
		}
		v.QR = probeQRBlock(d, bottom, w)
	}
	var buf bytes.Buffer
	ps := probeSvg{svgData: v, W: w, OutW: w * 14 / 10, Wm12: w - 12, FrameW: frameW, BoxW: boxW, H: 920, OutH: 1288, Hm12: 908}
	if err := probeTemplate.Execute(&buf, ps); err != nil {
		panic("probe: template: " + err.Error())
	}
	return buf.Bytes()
}

// probeQRBlock is qrBlock with the horizontal centering parameterized on w
// (everything else — slot Y, collision rule, version search, module floor —
// is the locked round-9 logic, reused verbatim).
func probeQRBlock(d Data, bottom, w int) *qrV {
	if !qrHasSource(d) {
		return nil
	}
	y := qrBottomAnchorAt(920) - qrBox // the probe's canvas H is fixed 920
	if y-bottom < qrMarginMin {
		return nil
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
			return nil
		}
		payload = []byte(t)
	} else {
		p, ok := qrPayloadBytes(d, qrcode.MaxPayload(maxVer))
		if !ok {
			return nil
		}
		payload = p
	}
	code, err := qrcode.Encode(payload, maxVer)
	if err != nil {
		return nil
	}
	m := code.Size()
	mod := float64(qrBox) / float64(m+8)
	x := (w - qrBox) / 2
	return &qrV{X: x, Y: y, Pad: qrBox, PadFill: qrPadFill,
		Path: qrGeometry(code, float64(x)+4*mod, float64(y)+4*mod, mod)}
}

// maxQRVerPayload names qrcode.MaxPayload without importing the qrcode
// package in more places than needed.
// probeSamples: the worst-realistic card shape per tool (big-run sfu,
// binder sfl, sfs with the long Scanned row), the SAME sample badge across
// every variant. QR payloads carry the round-10 modes.
func probeSamples() map[string]Data {
	// opsec lock (round 17): badge slugs carry NO time-of-day — the real
	// format is ulpengine.RunStamp = date(8) + "_" + 6-char crockford id.
	stamp := "20261126_48gsye"
	sfur := []Row{
		{Label: "Input", Segs: []Seg{{Text: "3.0 GB", Kind: "byt"}, {Text: " · 23 files", Kind: "mut"}}},
		{Label: "Lines", Segs: []Seg{{Text: "2,412,982", Kind: "ice"}}},
		{Label: "Unique", Segs: []Seg{{Text: "1,904,553", Kind: "cnt"}, {Text: " (78.9%)", Kind: "mut"}}},
		{Label: "Removed", Bullets: []Bullet{{Num: "128,429", Pct: "5.3%", Text: "run dupes"}, {Num: "380,000", Pct: "15.8%", Text: "in library"}}},
	}
	sflr := []Row{
		{Label: "Input", Segs: []Seg{{Text: "37", Kind: "cnt"}, {Text: " archives", Kind: "mut"}}},
		{Label: "Lines", Segs: []Seg{{Text: "4,812,553", Kind: "ice"}}},
		{Label: "Unique", Segs: []Seg{{Text: "3,902,441", Kind: "cnt"}, {Text: " (81.1%)", Kind: "mut"}}},
		{Label: "Secrets", Segs: []Seg{{Text: "12", Kind: "cnt"}, {Text: " files", Kind: "mut"}, {Text: " · ", Kind: "mut"}, {Text: "3", Kind: "cnt"}, {Text: " tdata", Kind: "mut"}}},
		{Label: "Removed", Bullets: []Bullet{{Num: "909,110", Pct: "18.9%", Text: "run dupes"}}},
	}
	sfsr := []Row{
		{Label: "Search", Segs: []Seg{{Text: "admin:login:password", Kind: "plain"}}},
		{Label: "Hits", Segs: []Seg{{Text: "4,091", Kind: "cnt"}}},
		{Label: "Scanned", Segs: []Seg{{Text: "282,106", Kind: "byt"}, {Text: " lines", Kind: "mut"}}},
	}
	files := make([]string, 23)
	for i := range files {
		files[i] = fmt.Sprintf("/data/drop-2026/import-%02d.tar.zst", i)
	}
	lines := []string{
		"user01:pass@example.com", "admin:admin:mail.ru", "tok:ghp_16C7e42F292c6012", "svc:sql:10.0.0.12:1433",
	}
	return map[string]Data{
		"sfu": {Tool: "sfu", OK: true, Slug: stamp, Rows: sfur,
			Library: &Library{Value: "3.91B", Mut: "lines"}, QR: &QR{Files: files}},
		"sfl": {Tool: "sfl", OK: true, Slug: stamp, Rows: sflr,
			Library: &Library{Value: "11.4B", Mut: "lines"}, QR: &QR{Files: files}},
		"sfs": {Tool: "sfs", OK: true, Slug: stamp, Rows: sfsr,
			QR: &QR{Lines: lines, Total: 12000}},
	}
}

// inkExtent measures the min/max ink x (pixels far from the #050506/#000
// dark background) within the design-space band y0..y1 of a rasterized
// badge, returned in DESIGN px (output scale = OutW/W). ok=false = no ink.
func inkExtent(pngData []byte, scale float64, y0, y1, xMax int) (minX, maxX float64, ok bool) {
	img, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		return 0, 0, false
	}
	first := true
	for y := int(float64(y0) * scale); y < int(float64(y1)*scale) && y < img.Bounds().Dy(); y++ {
		for x := 0; x < xMax && x < img.Bounds().Dx(); x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			// 90: above the frame-glow ceiling (okGrad at 0.3 opacity
			// tops out ≈76) and below the dimmest text (#71838D ≈113).
			if r>>8 > 90 || g>>8 > 90 || b>>8 > 90 {
				fx := float64(x) / scale
				if first {
					minX, maxX, first = fx, fx, false
				} else {
					if fx < minX {
						minX = fx
					}
					if fx > maxX {
						maxX = fx
					}
				}
			}
		}
	}
	return minX, maxX, !first
}

// headerMiniSVG renders ONE header element on the dark ground for
// unambiguous ink measurement (the full badge overlaps head and slug).
func headerMiniSVG(w int, text, anchor string, x int) []byte {
	return []byte(fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="1148" viewBox="0 0 %d 820" font-family="ui-monospace, Menlo, Consolas, monospace" xml:space="preserve"><rect width="%d" height="820" fill="#050506"/><text x="%d" y="%d" font-size="%d" text-anchor="%s" letter-spacing="1" fill="#ffffff">%s</text></svg>`,
		w*14/10, w, w, x, headerBaseY, headFont, anchor, esc(text)))
}

// TestRenderWidthVariantsProbe renders and measures the more-vertical
// candidates. See the file header.
func TestRenderWidthVariantsProbe(t *testing.T) {
	dir := os.Getenv("BADGE_VARIANT_PROBE_DIR")
	if dir == "" {
		t.Skip("BADGE_VARIANT_PROBE_DIR not set (probe renders are opt-in)")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	samples := probeSamples()
	var report strings.Builder
	report.WriteString("tool/variant | WxH (out) | header gap px | value right margin px | lib right margin px\n")
	for _, v := range probeVariants {
		scale := float64(v.outW) / float64(v.w)
		for _, tool := range []string{"sfu", "sfl", "sfs"} {
			d := samples[tool]
			pngData, err := rasterize(renderAtWidth(d, v.w, rowFont, mutFont))
			if err != nil {
				t.Fatalf("%d: rasterize: %v", v.w, err)
			}
			// PNG size check: the root width/height must ride through.
			img, err := png.Decode(bytes.NewReader(pngData))
			if err != nil {
				t.Fatalf("%d: png: %v", v.w, err)
			}
			if img.Bounds().Dx() != v.outW || img.Bounds().Dy() != 1288 {
				t.Errorf("%s %d: PNG %dx%d, want %dx1288", tool, v.w, img.Bounds().Dx(), img.Bounds().Dy(), v.outW)
			}
			name := fmt.Sprintf("badge-%s-%d.png", tool, v.w)
			if err := os.WriteFile(filepath.Join(dir, name), pngData, 0o644); err != nil {
				t.Fatal(err)
			}
			// Header fit: head-only and slug-only ink, rendered separately.
			headPNG, err := rasterize(headerMiniSVG(v.w, "SnowFastULP>"+d.Tool, "start", 64))
			if err != nil {
				t.Fatal(err)
			}
			slugPNG, err := rasterize(headerMiniSVG(v.w, d.Slug, "end", v.w-46))
			if err != nil {
				t.Fatal(err)
			}
			_, headEnd, hOK := inkExtent(headPNG, scale, 30, 62, v.outW)
			slugStart, _, sOK := inkExtent(slugPNG, scale, 30, 62, v.outW)
			gap := -1.0
			if hOK && sOK {
				gap = slugStart - headEnd
			}
			// Value rows: rightmost ink vs the box right edge (W−48). The
			// band ends 10px above the frame bottom border (its stroke and
			// glow span the full width and would read as ink).
			boxRight := float64(v.w - 48)
			rowsTop := frameTop + 2*frameBorder + boxPadTop + hdrFontH + hdrGap
			rowsH := 0
			for i, r := range d.Rows {
				if i > 0 {
					rowsH += rowGap
				}
				rowsH += rowHeight(r)
			}
			bottom := frameTop + 2*frameBorder + boxPadTop + hdrFontH + hdrGap + rowsH + boxPadBot
			_, valEnd, _ := inkExtent(pngData, scale, rowsTop, bottom-10, int(boxRight*scale)-1)
			valMargin := boxRight - valEnd
			libMargin := -1.0
			if d.Library != nil {
				ly := frameTop + 2*frameBorder + boxPadTop + hdrFontH + hdrGap + rowsH + boxPadBot + libGap
				// +14 clears the box's 10px rounded-corner leak at the
				// band's top edge (the frame fill shows through the arc).
				_, libEnd, _ := inkExtent(pngData, scale, ly+frameBorder+14, ly+libFrameH-frameBorder-10, int(boxRight*scale)-1)
				libMargin = boxRight - libEnd
			}
			report.WriteString(fmt.Sprintf("%-4s %d     | %dx%d (%dx%d) | %7.1f        | %7.1f                  | %7.1f\n",
				tool, v.w, v.w, 920, v.outW, 1288, gap, valMargin, libMargin))
		}
	}
	// The overflowing width (620) with shrunk label/value fonts (~12% down):
	// rendered for comparison only — the natural + shrunk pair the spec asks
	// for, never a silent merge.
	for _, tool := range []string{"sfu", "sfl", "sfs"} {
		d := samples[tool]
		shrunk, err := rasterize(renderAtWidth(d, 620, 23, 20))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("badge-%s-620-shrunk.png", tool)), shrunk, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "measure.txt"), []byte(report.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + report.String())
}
