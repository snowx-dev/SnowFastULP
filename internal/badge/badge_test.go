package badge

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

func sampleData() Data {
	return Data{
		Tool: "sfu",
		OK:   true,
		Slug: "20261122_fs7hm2",
		Rows: []Row{
			{Label: "Input", Segs: []Seg{{Text: "4.2 GB", Kind: "byt"}, {Text: "· 3 files", Kind: "mut"}}},
			{Label: "Lines", Segs: []Seg{{Text: "3,842,193", Kind: "ice"}}},
			{Label: "Unique", Segs: []Seg{{Text: "842,116", Kind: "ok"}}},
			{Label: "Removed", Bullets: []Bullet{
				{Num: "−118,248", Pct: "3.1%", Text: "run dupes"},
				{Num: "−2,381,829", Pct: "62.0%", Text: "in library"},
			}},
		},
		Library: &Library{Value: "3.91B", Mut: "lines"},
	}
}

func TestRenderContainsRowLabelsAndValues(t *testing.T) {
	out := string(Render(sampleData()))
	for _, want := range []string{
		"Input", "Lines", "Unique", "Removed", "Library",
		"4.2 GB", "· 3 files", "3,842,193", "842,116",
		"−118,248", "(3.1%) run dupes", "−2,381,829", "(62.0%) in", "library",
		"3.91B", "lines",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
}

func TestRenderParsesAsXML(t *testing.T) {
	var v interface{}
	if err := xml.Unmarshal(Render(sampleData()), &v); err != nil {
		t.Fatalf("not valid XML: %v", err)
	}
}

func TestRenderEscapesDynamicStrings(t *testing.T) {
	d := Data{
		Tool: "sfs",
		OK:   true,
		Slug: "s<>&g",
		Rows: []Row{
			{Label: "L<b>", Segs: []Seg{{Text: "a<b>&c", Kind: "plain"}}},
			{Label: "R", Bullets: []Bullet{{Num: "n<1>", Pct: "p<%>", Text: "t<&>t"}}},
		},
		Library: &Library{Value: "v<&>1", Mut: "m"},
	}
	out := string(Render(d))
	for _, want := range []string{
		"a&lt;b&gt;&amp;c", "L&lt;b&gt;", "n&lt;1&gt;", "p&lt;%&gt;",
		"t&lt;&amp;&gt;t", "v&lt;&amp;&gt;1", "s&lt;&gt;&amp;g",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("escaped form %q missing", want)
		}
	}
	for _, raw := range []string{"a<b", "n<1>", "t<&>t", "v<&>1"} {
		if strings.Contains(out, raw) {
			t.Errorf("unescaped %q leaked into output", raw)
		}
	}
	var v interface{}
	if err := xml.Unmarshal(Render(d), &v); err != nil {
		t.Fatalf("not valid XML: %v", err)
	}
}

func TestRenderHeaderAndSlug(t *testing.T) {
	out := string(Render(sampleData()))
	for _, want := range []string{`id="flake"`, "SnowFastULP", `fill="url(#toolGrad)">>sfu<`, "url(#iceGrad)", "20261122_fs7hm2", `fill="#71838D"`} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q", want)
		}
	}
	if strings.Contains(out, "◆") {
		t.Error("round 7 addendum 2: the diamond separator must be gone (SnowFastULP>tool)")
	}
	// Round 8: the slug right edge aligns to the COMPLETE status frame's
	// right border edge — frameX + frameW = 654 (the outer edge of the
	// frame rect, stroke included). text-anchor=end at that x.
	slugX := frameX + frameW
	if !strings.Contains(out, fmt.Sprintf(`<text x="%d" y="%d" font-size="22" text-anchor="end"`, slugX, headerBaseY)) {
		t.Errorf("slug must right-align at x=%d (frameX + frameW, the frame's right border edge)", slugX)
	}
	if strings.Contains(out, `<text x="700"`) {
		t.Error("stale slug anchor x=700 (round-7 inner-border alignment) must be gone")
	}
}

// Round 15 (supersedes the round-7 violet lock): uniq values (the Unique
// rows) render in the uniqGrad LIGHT GREEN gradient — the good-news number.
// BOTH stops must hold ≥ 8:1 vs the #050506 card (measured ≈ 14.5 / 17.6).
// cnt (every non-unique counter, incl. sfs Hits) keeps the round-7 violet
// via cntGrad.
func TestUniqGradContrast(t *testing.T) {
	lum := func(hex string) float64 {
		ch := func(i int) float64 {
			v, _ := strconv.ParseInt(hex[i:i+2], 16, 32)
			f := float64(v) / 255
			if f <= 0.03928 {
				return f / 12.92
			}
			return math.Pow((f+0.055)/1.055, 2.4)
		}
		return 0.2126*ch(1) + 0.7152*ch(3) + 0.0722*ch(5)
	}
	for _, stop := range []string{"#7ef0a5", "#b4ffcf"} {
		c := (lum(stop) + 0.05) / (lum("#050506") + 0.05)
		if c < 8 {
			t.Errorf("uniqGrad stop %s contrast %.1f:1 below 8:1", stop, c)
		}
	}
	// The Removed bullet num (muted slate) must stay readable but dimmer
	// than the uniq green's dimmest stop.
	mm := (lum("#7a9992") + 0.05) / (lum("#050506") + 0.05)
	if mm < 4.5 || mm > (lum("#7ef0a5")+0.05)/(lum("#050506")+0.05) {
		t.Errorf("muted num contrast %.1f:1 out of [4.5, uniq-green) band", mm)
	}
	// Round 16: cntm (sfu Lines) is light grey, ≥ 4.5:1 vs the card, dimmer
	// than uniq green; `ice` keeps its cyan (variant B not picked by
	// default).
	cm := (lum("#c9ccc4") + 0.05) / (lum("#050506") + 0.05)
	if cm < 4.5 || cm > (lum("#7ef0a5")+0.05)/(lum("#050506")+0.05) {
		t.Errorf("cntm contrast %.1f:1 out of [4.5, uniq-green) band", cm)
	}
	if cy := (lum("#7DD3E8") + 0.05) / (lum("#050506") + 0.05); cy < 4.5 {
		t.Errorf("ice contrast %.1f:1 below 4.5:1", cy)
	}
	d := sampleData()
	d.Rows = []Row{
		{Label: "Unique", Segs: []Seg{
			{Text: "842,116", Kind: "uniq"},
			{Text: " (21.9%)", Kind: "mut"},
		}},
		{Label: "Runs", Segs: []Seg{{Text: "12", Kind: "cnt"}}},
		{Label: "Lines", Segs: []Seg{{Text: "1,234", Kind: "cntm"}}},
	}
	out := string(Render(d))
	if !strings.Contains(out, `fill="#c9ccc4" font-size="26" font-weight="700">1,234<`) {
		t.Error("cntm values must render bold light grey (#c9ccc4)")
	}
	if !strings.Contains(out, `fill="url(#uniqGrad)" font-size="26" font-weight="700">842,116<`) {
		t.Error("uniq values must render with the uniqGrad green fill")
	}
	if !strings.Contains(out, `fill="url(#cntGrad)" font-size="26" font-weight="700">12<`) {
		t.Error("cnt values must keep the cntGrad violet fill (round 15 split)")
	}
	// C1: Unique label uses uniqGrad + bold (other labels stay grey).
	if !strings.Contains(out, `fill="url(#uniqGrad)" font-weight="700">Unique<`) {
		t.Error("Unique label must use uniqGrad fill and bold")
	}
	if !strings.Contains(out, `fill="#a0a0a8">Runs<`) {
		t.Error("non-Unique labels must stay grey #a0a0a8")
	}
	// C1: dual T16 phosphor-bleed filters + under-glow layers.
	if !strings.Contains(out, `id="uniqBloomTight"`) || !strings.Contains(out, `stdDeviation="4"`) {
		t.Error("missing uniqBloomTight filter (stdDeviation 4)")
	}
	if !strings.Contains(out, `id="uniqBloomWide"`) || !strings.Contains(out, `stdDeviation="11"`) {
		t.Error("missing uniqBloomWide filter (stdDeviation 11)")
	}
	if !strings.Contains(out, `<g filter="url(#uniqBloomTight)" opacity="0.75">`) {
		t.Error("uniq count missing tight bloom under-glow")
	}
	if !strings.Contains(out, `<g filter="url(#uniqBloomWide)" opacity="0.40">`) {
		t.Error("uniq count missing wide bloom under-glow")
	}
	// COMPLETE header still uses textBlur — uniq glow must not reuse it.
	if strings.Contains(out, `<g filter="url(#textBlur)" opacity="0.3">`) {
		t.Error("stale textBlur@0.3 uniq glow must be gone")
	}
	// The glow copies only the uniq value: the pct suffix must not appear in
	// either bloom layer.
	for _, marker := range []string{`url(#uniqBloomTight)`, `url(#uniqBloomWide)`} {
		i := strings.Index(out, marker)
		if i < 0 {
			continue
		}
		glow := out[i:]
		if j := strings.Index(glow, "</g>"); j >= 0 && strings.Contains(glow[:j], "%") {
			t.Errorf("uniq glow layer %s must not include the pct suffix", marker)
		}
	}
}

// xml:space="preserve" is load-bearing: callers pass unit segments with
// leading spaces (" files") and SVG's default whitespace handling collapses
// them, gluing values to units (2026-11-23 review, P0 on every model).
func TestRenderPreservesWhitespace(t *testing.T) {
	if !strings.Contains(string(Render(sampleData())), `xml:space="preserve"`) {
		t.Error("root missing xml:space=preserve")
	}
}

// The content block is anchored at frameTop on every tool — same header gap
// whether the stack is 1 row or 8 (the old centering gave each tool a
// different gap; sfs drew a ~200px void).
func TestRenderFrameAnchored(t *testing.T) {
	for n := 1; n <= maxRows; n++ {
		var rows []Row
		for i := 0; i < n; i++ {
			rows = append(rows, Row{Label: "X", Segs: []Seg{{Text: "1", Kind: "cnt"}}})
		}
		d := sampleData()
		d.Rows = rows
		out := string(Render(d))
		if !strings.Contains(out, fmt.Sprintf(`<rect x="46" y="%d"`, frameTop)) {
			t.Errorf("%d-row badge not anchored at frameTop=%d", n, frameTop)
		}
	}
}

func TestRenderDeterministic(t *testing.T) {
	a := Render(sampleData())
	b := Render(sampleData())
	if !bytes.Equal(a, b) {
		t.Error("same Data produced different bytes")
	}
}

// yBefore returns the integer of the last y="N" attribute before marker.
func yBefore(t *testing.T, out, marker string) int {
	t.Helper()
	i := strings.Index(out, marker)
	if i < 0 {
		t.Fatalf("marker %q not found", marker)
	}
	seg := out[:i]
	j := strings.LastIndex(seg, `y="`)
	if j < 0 {
		t.Fatalf("no y= before %q", marker)
	}
	rest := seg[j+3:]
	k := strings.Index(rest, `"`)
	if k < 0 {
		t.Fatalf("unterminated y= before %q", marker)
	}
	var n int
	if _, err := fmt.Sscanf(rest[:k], "%d", &n); err != nil {
		t.Fatalf("bad y value %q: %v", rest[:k], err)
	}
	return n
}

func TestRenderTwoBulletStacked(t *testing.T) {
	out := string(Render(sampleData()))
	// Round 11: the Lines path (this row overflows at 700) renders via the
	// "segs" helper — the num tspan carries font-size like every seg.
	// Round 15: the num is muted slate, NOT bold — the visual demotion.
	if !strings.Contains(out, `fill="#7a9992" font-size="26">−118,248<`) {
		t.Error("muted non-bold bullet number missing")
	}
	// Round 11: the Lines path (this row overflows at 700) carries the tail
	// with a leading space inside the mut tspan.
	if !strings.Contains(out, `fill="#8f8f97" font-size="23"> (3.1%) run dupes<`) {
		t.Error("muted parens segment missing")
	}
	y1 := yBefore(t, out, "(3.1%) run dupes")
	y2 := yBefore(t, out, "(62.0%) in")
	if y2-y1 != rowH+bulletGap {
		t.Errorf("bullets not stacked: y %d vs %d, want %d apart", y1, y2, rowH+bulletGap)
	}
}

func TestRenderBulletEmptyPctOmitsParens(t *testing.T) {
	d := sampleData()
	d.Rows = d.Rows[:1]
	d.Rows[0] = Row{Label: "Removed", Bullets: []Bullet{{Num: "−5", Text: "run dupes"}}}
	out := string(Render(d))
	if !strings.Contains(out, ">−5<") || !strings.Contains(out, "run dupes") {
		t.Error("bullet line missing")
	}
	if strings.Contains(out, "()") {
		t.Error("empty Pct rendered empty parens")
	}
}

func TestRenderPartialStatus(t *testing.T) {
	ok := string(Render(sampleData()))
	d := sampleData()
	d.OK = false
	part := string(Render(d))
	if !strings.Contains(part, ">PARTIAL<") || strings.Contains(part, ">COMPLETE<") {
		t.Error("status text not switched to PARTIAL")
	}
	if !strings.Contains(part, `fill="#d7a65f"`) {
		t.Error("PARTIAL not amber")
	}
	// Frame, glow and status glyph follow the status: warnGrad on PARTIAL,
	// okGrad on OK (2026-11-23 review — a green frame around an amber
	// PARTIAL read as success before the word parsed).
	for _, tok := range []string{`stroke="url(#warnGrad)"`, `fill="url(#warnGrad)"`, `href="#warn"`} {
		if !strings.Contains(part, tok) {
			t.Errorf("PARTIAL render missing %s", tok)
		}
		if strings.Contains(ok, tok) {
			t.Errorf("OK render carries %s", tok)
		}
	}
	for _, tok := range []string{`stroke="url(#okGrad)"`, `fill="url(#okGrad)"`, `href="#check"`} {
		if !strings.Contains(ok, tok) {
			t.Errorf("OK render missing %s", tok)
		}
		if strings.Contains(part, tok) {
			t.Errorf("PARTIAL render carries %s", tok)
		}
	}
}

func TestRenderPanicsOverEightRows(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on >8 rows")
		}
	}()
	d := sampleData()
	for len(d.Rows) < 9 {
		d.Rows = append(d.Rows, Row{Label: "X", Segs: []Seg{{Text: "1", Kind: "cnt"}}})
	}
	Render(d)
}

// Round 6 canvas-corner lock: the page behind the rounded card used to
// rasterize WHITE (rasterizer default background), leaving white notches at
// all four PNG corners where the rx=18/16 corner cutouts expose it. The
// explicit full-canvas #050506 rect (first element of svgSrc) paints those
// cutouts near-black; the PNG stays opaque (no transparency). The fix
// touches corners only — the card interior (content box, #000) is unchanged.
func TestRenderCanvasCornersDark(t *testing.T) {
	if !strings.Contains(string(Render(sampleData())), `<rect width="700" height="920" fill="#050506"/>`) {
		t.Error("svgSrc missing the full-canvas #050506 background rect (first element)")
	}
	raw, err := rasterize(Render(sampleData()))
	if err != nil {
		t.Skipf("no svg rasterizer on PATH: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("rasterized output not a decodable PNG: %v", err)
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if w != outW || h != outH {
		t.Fatalf("png %dx%d, want %dx%d", w, h, outW, outH)
	}
	dark := func(x, y int, what string) {
		r, g, b, _ := img.At(x, y).RGBA()
		r8, g8, b8 := int(r>>8), int(g>>8), int(b>>8)
		if r8 > 32 || g8 > 32 || b8 > 32 {
			t.Errorf("%s (%d,%d) = rgb(%d,%d,%d), want dark (≤ 32)", what, x, y, r8, g8, b8)
		}
	}
	dark(0, 0, "corner")
	dark(w-1, 0, "corner")
	dark(0, h-1, "corner")
	dark(w-1, h-1, "corner")
	// Non-corner interior sample: center of the #000 content box — unchanged
	// by the fix (only the corner cutouts newly paint dark).
	dark(w/2, h/2, "interior")
}

// Round 8 (user: the round-7 10px ring is too thick): the card's outer
// toolGrad border is a 6-design-px ring (the inner dark card rect sits at
// inset 6, 8.4 output px at the round-18 1288 scale — was round 7's 10).
// Pin: scanning each side's midline inward from the PNG edge, the first ~8
// output px are gradient-colored (NOT the dark card fill) — i.e. the ring
// still survives a ~4 output-px crop on every side (the ring itself ≈ 8.4
// output px at 1288; a crop deeper than the ring would remove it by
// definition).
func TestRenderOuterBorderThick(t *testing.T) {
	if !strings.Contains(string(Render(sampleData())), `<rect x="6" y="6" width="688" height="908" rx="16" fill="#050506"/>`) {
		t.Error("svgSrc inner dark card rect must sit at the 6-design-px border inset")
	}
	raw, err := rasterize(Render(sampleData()))
	if err != nil {
		t.Skipf("no svg rasterizer on PATH: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("rasterized output not a decodable PNG: %v", err)
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	colored := func(x, y int) bool {
		r, g, b, _ := img.At(x, y).RGBA()
		// Dark canvas/fill ≈ rgb(5,5,6)/#000; every toolGrad stop is bright.
		return int(r>>8) > 48 || int(g>>8) > 48 || int(b>>8) > 48
	}
	run := func(pts [][2]int, what string) {
		n := 0
		for _, p := range pts {
			if !colored(p[0], p[1]) {
				break
			}
			n++
		}
		if n < 8 {
			t.Errorf("%s border ring only %d output px of gradient before the dark fill (want ≥ 8: the 6-design-px ring ≈ 8.4 output px at 1288)", what, n)
		}
	}
	mid := h / 2
	var top, bot, left, right [][2]int
	for i := 0; i < 10; i++ {
		top = append(top, [2]int{mid, i})
		bot = append(bot, [2]int{mid, h - 1 - i})
		left = append(left, [2]int{i, mid})
		right = append(right, [2]int{w - 1 - i, mid})
	}
	run(top, "top")
	run(bot, "bottom")
	run(left, "left")
	run(right, "right")
}

func TestWriteRoundTrip(t *testing.T) {
	d := sampleData()
	svg := Render(d)
	base := t.TempDir()

	// explicit .svg path → the SVG master verbatim
	p := filepath.Join(base, "badge.svg")
	if err := Write(p, d); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, svg) {
		t.Errorf("svg round trip: err=%v match=%v", err, bytes.Equal(got, svg))
	}

	// file path with missing parents
	deep := filepath.Join(base, "a", "b", "badge.svg")
	if err := Write(deep, d); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(deep); err != nil || !bytes.Equal(got, svg) {
		t.Errorf("nested svg round trip: err=%v match=%v", err, bytes.Equal(got, svg))
	}

	// 504x504 PNG from the IHDR (504 output on the 720 design viewBox);
	// skips when no rasterizer is on PATH.
	wantPNG := func(t *testing.T, path string) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(got, []byte("\x89PNG")) {
			t.Fatalf("%s is not a PNG", path)
		}
		if w := int(got[16])<<24 | int(got[17])<<16 | int(got[18])<<8 | int(got[19]); w != outW {
			t.Errorf("png width %d, want %d", w, outW)
		}
		if h := int(got[20])<<24 | int(got[21])<<16 | int(got[22])<<8 | int(got[23]); h != outH {
			t.Errorf("png height %d, want %d", h, outH)
		}
	}

	// trailing-/ dir hint → <dir>/badge-<tool>.png (PNG is the default export)
	hint := filepath.Join(base, "out") + "/"
	if err := Write(hint, d); err != nil {
		t.Skipf("no rasterizer on PATH: %v", err)
	}
	wantPNG(t, filepath.Join(base, "out", "badge-sfu.png"))

	// existing dir without trailing separator → same naming
	existing := filepath.Join(base, "out2")
	if err := os.MkdirAll(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Write(existing, d); err != nil {
		t.Skipf("no rasterizer on PATH: %v", err)
	}
	wantPNG(t, filepath.Join(existing, "badge-sfu.png"))

	// overwrite ok
	if err := Write(p, d); err != nil {
		t.Fatalf("overwrite failed: %v", err)
	}

	// no rasterizer → error naming the fix, nothing written
	t.Setenv("PATH", "")
	fresh := filepath.Join(base, "fresh", "badge.png")
	if err := Write(fresh, d); err == nil {
		t.Error("expected error without a rasterizer on PATH")
	} else if !strings.Contains(err.Error(), "rasterizer") {
		t.Errorf("error does not name the fix: %v", err)
	}
	if _, err := os.Stat(fresh); !os.IsNotExist(err) {
		t.Errorf("wrote %s despite missing rasterizer", fresh)
	}
}

// opsec lock (round 17): the badge slug is the run's RunStamp verbatim —
// exactly date(8)+underscore+id(6), no time-of-day, and the header renders
// it unchanged (esc only; a shape-conformant slug carries no markup chars).
func TestBadgeSlugRunStampShape(t *testing.T) {
	stamp := ulpengine.RunStamp(time.Date(2026, 11, 26, 15, 30, 42, 0, time.FixedZone("CET", 3600)), "48gsye")
	wantShape := regexp.MustCompile(`^\d{8}_[0-9a-hjkmnp-tvwxyz]{6}$`)
	if !wantShape.MatchString(stamp) || strings.Contains(stamp, ":") {
		t.Fatalf("ulpengine.RunStamp = %q: violates date(8)+underscore+id(6) / no-colon lock", stamp)
	}
	d := sampleData()
	d.Slug = stamp
	out := string(Render(d))
	// the rendered header slug element is exactly the slug — no truncation,
	// no reformat, no appended time
	if !strings.Contains(out, `letter-spacing="1">`+stamp+"</text>") {
		t.Errorf("rendered header slug missing exact %q", stamp)
	}
}
