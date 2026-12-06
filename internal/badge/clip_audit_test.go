package badge

// Round 12 clip audit + pin (2026-11-26, user: "Look into sfl & sfs text
// clipping edge of badge"): the round-10/11 probe pattern — rasterize a
// realistic shape matrix and measure the ACTUAL rendered ink extent per row
// band against the value column's budget (valueX+availW = 646) and the
// frame's right inner edge (frameX+frameW = 654; the 6px stroke spans
// 651..657, so ink past 651 collides with the stroke). The env-gated probe
// dumps per-row tables + PNGs for the report's before → after audit; the
// permanent pin (TestNoInkPastFrameEdge) fails on ANY ink past 650 design px
// in a row band.

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// inkMaxX returns the rightmost design-px x carrying SOLID text ink
// (channel > 150 — full-opacity text; the 0.3-opacity frame glow and the
// antialiased ring read dimmer) within the y band [y0, y1) (design px,
// callers pass the band's INTERIOR — the frame's own horizontal edges
// paint bright ink at band tops/bottoms), scanning x < xLimit (651 = the
// frame stroke's inner edge).
func inkMaxX(img image.Image, scale float64, y0, y1, xLimit int) (int, bool) {
	maxX := -1
	for y := int(float64(y0) * scale); y < int(float64(y1)*scale) && y < img.Bounds().Dy(); y++ {
		for x := 0; x < int(float64(xLimit)*scale) && x < img.Bounds().Dx(); x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			if r>>8 > 150 || g>>8 > 150 || b>>8 > 150 {
				fx := int(float64(x)/scale + 0.5)
				if fx > maxX {
					maxX = fx
				}
			}
		}
	}
	return maxX, maxX >= 0
}

// auditShape is one matrix entry: a realistic (or stress) badge plus a name.
type auditShape struct {
	name string
	d    Data
}

// sflRows builds the sfl row set verbatim from cmd/sfl's mapping space.
func sflRows(in, inNested, lines, uniq, pct, envFiles, tdata string, bullets []Bullet) []Row {
	rows := []Row{
		{Label: "Input", Segs: []Seg{{Text: in, Kind: "cnt"}, {Text: " archives", Kind: "mut"}, {Text: " · ", Kind: "mut"}, {Text: inNested, Kind: "cnt"}, {Text: " nested", Kind: "mut"}}},
		{Label: "Lines", Segs: []Seg{{Text: lines, Kind: "ice"}}},
		{Label: "Unique", Segs: []Seg{{Text: uniq, Kind: "cnt"}, {Text: " (" + pct + ")", Kind: "mut"}}},
		{Label: "Secrets", Segs: []Seg{{Text: envFiles, Kind: "cnt"}, {Text: " files", Kind: "mut"}, {Text: " · ", Kind: "mut"}, {Text: tdata, Kind: "cnt"}, {Text: " tdata", Kind: "mut"}}},
	}
	if len(bullets) > 0 {
		rows = append(rows, Row{Label: "Removed", Bullets: bullets})
	}
	return rows
}

func sfsRows(query, hits, scanned string) []Row {
	return []Row{
		{Label: "Search", Segs: []Seg{{Text: query, Kind: "plain"}}},
		{Label: "Hits", Segs: []Seg{{Text: hits, Kind: "cnt"}}},
		{Label: "Scanned", Segs: []Seg{{Text: scanned, Kind: "byt"}, {Text: " lines", Kind: "mut"}}},
	}
}

// longQuery: the sfs worst case — arbitrary user input, no spaces (a pattern,
// not prose). 64 chars ≈ 2.6 line-widths at the 700 value column.
const longQuery = `[A-Za-z0-9._%+-]+@mail.google.com:yah00::a0l::hotm4il::target`

// auditMatrix is the realistic shape matrix (round 12 audit).
func auditMatrix() []auditShape {
	sflLib := &Library{Value: "302,918,447,210", Mut: "lines"}
	qr := &QR{Files: []string{"/tmp/in/sample.zip"}}
	return []auditShape{
		{"sfl-real", Data{Tool: "sfl", OK: true, Slug: "s", QR: qr, Library: sflLib, Rows: sflRows(
			"128,429", "12,481", "4,812,553", "2,802,595,065", "60.0%", "1,204,881", "88,412",
			[]Bullet{{Num: "2,802,595,065", Pct: "60.0%", Text: "in library"}, {Num: "1,204,881,913", Pct: "25.8%", Text: "run dupes"}})}},
		// Round 13 big-number stress: one more magnitude than the user's
		// 10-13 digit examples — a 19-digit counter on the Unique row and
		// the Removed bullet (the C clamp + counter-integrity floor's
		// hardening targets; TestNoInkPastFrameEdge covers these bands).
		{"sfl-monster", Data{Tool: "sfl", OK: true, Slug: "s", QR: qr, Library: sflLib, Rows: []Row{
			{Label: "Input", Segs: []Seg{{Text: "128,429", Kind: "cnt"}, {Text: " archives", Kind: "mut"}}},
			{Label: "Lines", Segs: []Seg{{Text: "4,812,553,021,337", Kind: "ice"}}},
			{Label: "Unique", Segs: []Seg{{Text: "12,345,678,901,234", Kind: "cnt"}, {Text: " (60.0%)", Kind: "mut"}}},
			{Label: "Removed", Bullets: []Bullet{
				{Num: "12,345,678,901,234,567", Pct: "60.0%", Text: "in library"},
				{Num: "2,802,595,065", Pct: "60.0%", Text: "in library"},
			}},
		}}},
		{"sfl-secrets-stress", Data{Tool: "sfl", OK: true, Slug: "s", QR: qr, Library: sflLib, Rows: sflRows(
			"128,429", "12,481,003", "4,812,553,021", "2,802,595,065", "60.0%", "1,204,881,913", "88,412,003",
			[]Bullet{{Num: "2,802,595,065", Pct: "60.0%", Text: "in library"}})}},
		// The wrapped-secrets shape whose QR still renders (bottom 484, the
		// fit table's "sfl secrets-stress 4r+lib": Input without the nested
		// tail — a nested tail wraps too and pushes past the collision rule)
		// — the wrapped-sfl decode gate's fixture.
		{"sfl-secrets-stress-4r", Data{Tool: "sfl", OK: true, Slug: "s", QR: qr, Library: sflLib, Rows: []Row{
			{Label: "Input", Segs: []Seg{{Text: "128,429", Kind: "cnt"}, {Text: " archives", Kind: "mut"}}},
			{Label: "Lines", Segs: []Seg{{Text: "4,812,553", Kind: "ice"}}},
			{Label: "Unique", Segs: []Seg{{Text: "842,116", Kind: "cnt"}, {Text: " (57.6%)", Kind: "mut"}}},
			secretsRow(),
		}}},
		{"sfl-2b+lib (pathological)", Data{Tool: "sfl", OK: true, Slug: "s", QR: qr, Library: sflLib, Rows: sflRows(
			"128,429", "12,481", "4,812,553", "2,802,595,065", "60.0%", "1,204,881", "88,412",
			[]Bullet{{Num: "2,802,595,065", Pct: "60.0%", Text: "in library"}, {Num: "1,204,881,913", Pct: "25.8%", Text: "run dupes"}})}},
		{"sfs-real", Data{Tool: "sfs", OK: true, Slug: "s", QR: &QR{Lines: []string{"admin@mail.com:u:p"}, Total: 1},
			Rows: sfsRows("admin", "1,204,881", "1.25B")}},
		{"sfs-query-long", Data{Tool: "sfs", OK: true, Slug: "s", QR: &QR{Lines: []string{"hit:1:admin@mail.com"}, Total: 1},
			Rows: sfsRows(longQuery, "88,412", "3,412,881,013")}},
		{"sfu-real", Data{Tool: "sfu", OK: true, Slug: "s", QR: qr, Library: sflLib, Rows: []Row{
			{Label: "Input", Segs: []Seg{{Text: "5.2 GB", Kind: "byt"}, {Text: " · 1,204,881 files", Kind: "mut"}}},
			{Label: "Lines", Segs: []Seg{{Text: "998,551,240", Kind: "ice"}}},
			{Label: "Unique", Segs: []Seg{{Text: "2,802,595,065", Kind: "cnt"}, {Text: " (60.0%)", Kind: "mut"}}},
			{Label: "Removed", Bullets: []Bullet{{Num: "1,204,881,913", Pct: "25.8%", Text: "run dupes"}}},
		}}},
	}
}

// rowsBand returns each row's [y0, y1) design-px band, matching Render's
// layout (rowsTop = boxY + boxPadTop + hdrFontH + hdrGap).
func rowsBand(rows []Row) [][2]int {
	top := frameTop + frameBorder + boxPadTop + hdrFontH + hdrGap
	var bands [][2]int
	for _, r := range rows {
		h := rowHeight(r)
		bands = append(bands, [2]int{top, top + h})
		top += h + rowGap
	}
	return bands
}

func rasterizeData(t *testing.T, d Data) (image.Image, string) {
	t.Helper()
	raw, err := rasterize(Render(d))
	if err != nil {
		if strings.Contains(err.Error(), "rasterizer") {
			t.Skip("no rasterizer on PATH")
		}
		t.Fatalf("rasterize: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("png: %v", err)
	}
	return img, string(Render(d))
}

// TestBadgeClipAuditProbe: env-gated (BADGE_CLIP_AUDIT_DIR) — renders the
// audit matrix, measures ink extents, dumps audit.txt + PNGs (the report's
// before/after evidence and the vision pair sources).
func TestBadgeClipAuditProbe(t *testing.T) {
	dir := os.Getenv("BADGE_CLIP_AUDIT_DIR")
	if dir == "" {
		t.Skip("BADGE_CLIP_AUDIT_DIR not set (audit renders are opt-in)")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	scale := float64(outW) / float64(canvasW)
	var rep strings.Builder
	rep.WriteString("shape | row | segW sum (budget 386) | ink max-x (646 budget / 651 stroke / 652 box) | verdict\n")
	for _, sh := range auditMatrix() {
		img, svg := rasterizeData(t, sh.d)
		if err := os.WriteFile(filepath.Join(dir, sh.name+".png"), func() []byte {
			var buf bytes.Buffer
			if err := png.Encode(&buf, img); err != nil {
				t.Fatal(err)
			}
			return buf.Bytes()
		}(), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = svg
		bands := rowsBand(sh.d.Rows)
		for i, r := range sh.d.Rows {
			tot := 0
			for _, s := range r.Segs {
				st := styleFor(s.Kind)
				size := rowFont
				if st.mut {
					size = mutFont
				}
				tot += monoW(s.Text, size)
			}
			if len(r.Bullets) > 0 {
				for _, b := range r.Bullets {
					tot += monoW(b.Num, rowFont)
					if b.Pct != "" {
						tot += monoW(" ("+b.Pct+")", mutFont)
					}
					tot += monoW(" "+b.Text, mutFont)
				}
			}
			maxX, _ := inkMaxX(img, scale, bands[i][0]+6, bands[i][1]-6, 651)
			verdict := "ok"
			if maxX > 651 {
				verdict = "CLIP (past stroke)"
			} else if maxX > 646 {
				verdict = "graze (past budget pad)"
			}
			rep.WriteString(fmt.Sprintf("%s | %s | %d | %d | %s\n", sh.name, r.Label, tot, maxX, verdict))
		}
		// Library band, when present.
		bottom := frameTop + frameHof(sh.d.Rows)
		if sh.d.Library != nil {
			maxX, _ := inkMaxX(img, scale, bottom+libGap+frameBorder+6, bottom+libGap+libFrameH-6, 651)
			libW := monoW(sh.d.Library.Value, rowFont) + monoW(" "+sh.d.Library.Mut, mutFont)
			verdict := "ok"
			if maxX > 651 {
				verdict = "CLIP (past stroke)"
			} else if maxX > 646 {
				verdict = "graze (past budget pad)"
			}
			rep.WriteString(fmt.Sprintf("%s | Library | %d | %d | %s\n", sh.name, libW, maxX, verdict))
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "audit.txt"), []byte(rep.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + rep.String())
}
