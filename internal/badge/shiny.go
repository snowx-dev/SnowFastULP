package badge

import (
	"fmt"
	"image"
	"image/color"
	"image/color/palette"
	"image/draw"
	"image/gif"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Timing knobs (mutable for short unit-test encodes only).
// 2.0s @ 10fps → 20 frames (was 2.5s@12 → 30): star-dither look, trims MB.
var (
	shinyFPS    = 10
	shinyDurSec = 2.0
)

const (
	shinyMinTotal = 100
	shinyMinPct   = 70
)

// Eligible reports whether unique share qualifies for a shiny GIF unlock.
// Requires total >= 100 and uniq/total >= 70% (integer compare).
func Eligible(uniq, total int64) bool {
	if total < shinyMinTotal || uniq < 0 || uniq > total {
		return false
	}
	return uniq*100 >= total*shinyMinPct
}

// MaybeWriteShiny is the shared sfu/sfl gate: PNG-only, Eligible, skip under
// `go test` binaries. Soft-fail: one diag line, empty return, PNG kept.
func MaybeWriteShiny(diag io.Writer, pngPath string, uniq, total int64) string {
	if pngPath == "" || !strings.EqualFold(filepath.Ext(pngPath), ".png") ||
		!Eligible(uniq, total) || underGoTest() {
		return ""
	}
	gifPath, err := WriteShiny(pngPath)
	if err != nil {
		if diag == nil {
			diag = os.Stderr
		}
		fmt.Fprintf(diag, "badge shiny: %v\n", err)
		return ""
	}
	return gifPath
}

func underGoTest() bool {
	return strings.Contains(os.Args[0], ".test")
}

// WriteShiny reads the badge PNG and writes an 8-bit star GIF beside it
// (TG-locked: prepSoft + nearest body, Floyd–Steinberg only on star pixels).
// Soft-fail friendly: returns error on failure; writes via .tmp then rename
// (wipes .tmp on failure, keeps any prior good .gif). Stdlib only — no ffmpeg.
func WriteShiny(pngPath string) (gifPath string, err error) {
	f, err := os.Open(pngPath)
	if err != nil {
		return "", err
	}
	baseImg, err := png.Decode(f)
	_ = f.Close()
	if err != nil {
		return "", err
	}
	b := baseImg.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 2 || h < 2 {
		return "", fmt.Errorf("badge shiny: image too small (%dx%d)", w, h)
	}

	base := prepSoft(baseImg)
	stars := seedStars(w, h)
	pal := shinyPalette(base)
	nFrames := int(shinyDurSec * float64(shinyFPS))
	if nFrames < 1 {
		nFrames = 1
	}
	delay := 100 / shinyFPS
	if delay < 1 {
		delay = 1
	}

	frames := make([]*image.Paletted, nFrames)
	delays := make([]int, nFrames)
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	var wg sync.WaitGroup
	ch := make(chan int, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for fi := range ch {
				rgba := starFrame(base, w, h, stars, float64(fi)/float64(shinyFPS))
				frames[fi] = quantizeStarDither(base, rgba, pal)
				delays[fi] = delay
			}
		}()
	}
	for fi := 0; fi < nFrames; fi++ {
		ch <- fi
	}
	close(ch)
	wg.Wait()

	gifPath = shinySibling(pngPath, ".gif")
	tmp := gifPath + ".tmp"
	// Wipe tmp on every exit unless rename succeeded (keeps prior good .gif).
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()
	out, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	encErr := gif.EncodeAll(out, &gif.GIF{Image: frames, Delay: delays, LoopCount: 0})
	_ = out.Close()
	if encErr != nil {
		return "", encErr
	}
	if err := os.Rename(tmp, gifPath); err != nil {
		return "", err
	}
	renamed = true
	return gifPath, nil
}

func shinySibling(pngPath, ext string) string {
	dir := filepath.Dir(pngPath)
	base := filepath.Base(pngPath)
	stem := base
	if i := len(base) - len(filepath.Ext(base)); i > 0 {
		stem = base[:i]
	}
	return filepath.Join(dir, stem+ext)
}

// prepSoft — TG-locked soft AA prep (crush only dark/light ends; keep mid AA).
func prepSoft(src image.Image) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(b)
	draw.Draw(dst, b, src, b.Min, draw.Src)
	const (
		bgR, bgG, bgB                = uint8(5), uint8(5), uint8(6)
		inkR, inkG, inkB             = uint8(228), uint8(228), uint8(235)
		softInkR, softInkG, softInkB = uint8(200), uint8(200), uint8(210)
	)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			i := dst.PixOffset(x, y)
			r, g, bl := dst.Pix[i+0], dst.Pix[i+1], dst.Pix[i+2]
			maxc, minc := r, r
			if g > maxc {
				maxc = g
			}
			if bl > maxc {
				maxc = bl
			}
			if g < minc {
				minc = g
			}
			if bl < minc {
				minc = bl
			}
			if int(maxc)-int(minc) >= 28 {
				continue
			}
			lum := (int(r)*3 + int(g)*6 + int(bl)*1) / 10
			switch {
			case lum < 40:
				dst.Pix[i+0], dst.Pix[i+1], dst.Pix[i+2] = bgR, bgG, bgB
			case lum > 120:
				dst.Pix[i+0], dst.Pix[i+1], dst.Pix[i+2] = inkR, inkG, inkB
			case lum > 100:
				dst.Pix[i+0], dst.Pix[i+1], dst.Pix[i+2] = softInkR, softInkG, softInkB
			}
		}
	}
	return dst
}

type shinyStar struct {
	x, y  int
	size  int
	phase float64
	rgb   [3]uint8
}

func seedStars(w, h int) []shinyStar {
	cols := [][3]uint8{
		{0, 255, 255}, {255, 0, 231}, {255, 255, 0}, {255, 60, 180},
		{255, 255, 255}, {80, 255, 120}, {0, 200, 255}, {255, 120, 40},
	}
	qrL, qrT := int(float64(w)*0.286), int(float64(h)*0.639)
	qrR, qrB := int(float64(w)*0.714), int(float64(h)*0.964)
	// Margins + bottom-left only — never on stats/counters (Unique/Removed/…).
	const (
		wantOuter      = 19
		wantBottomLeft = 5
	)
	out := make([]shinyStar, 0, wantOuter+wantBottomLeft)
	var nOuter, nBL int
	rng := uint32(0xC0FFEE)
	next := func() float64 {
		rng ^= rng << 13
		rng ^= rng >> 17
		rng ^= rng << 5
		return float64(rng&0xffff) / 65535
	}
	tryAdd := func(x, y, sz int) bool {
		// Glow is drawn at size*1.45 → half≈0.725*sz; pad must clear that.
		pad := int(float64(sz)*0.75) + 6
		if x < pad || y < pad || x >= w-pad || y >= h-pad {
			return false
		}
		if x+pad > qrL && x-pad < qrR && y+pad > qrT && y-pad < qrB {
			return false
		}
		// Keepout covers labels + values (incl. Removed) with star glow pad.
		if overlapsCounters(x, y, pad, w, h) {
			return false
		}
		for _, s := range out {
			dx, dy := x-s.x, y-s.y
			minD := (sz+s.size)/2 + 10
			if dx*dx+dy*dy < minD*minD {
				return false
			}
		}
		out = append(out, shinyStar{x: x, y: y, size: sz, phase: next(), rgb: cols[len(out)%len(cols)]})
		return true
	}
	for tries := 0; nOuter < wantOuter && tries < 8000; tries++ {
		x, y := sampleEmpty(w, h, next)
		if tryAdd(x, y, 22+int(next()*28)) {
			nOuter++
		}
	}
	// Bottom-left-ish (left of QR / lower flank).
	for tries := 0; nBL < wantBottomLeft && tries < 3000; tries++ {
		x := int(0.04*float64(w) + next()*0.24*float64(w))
		y := int(0.68*float64(h) + next()*0.26*float64(h))
		if tryAdd(x, y, 20+int(next()*24)) {
			nBL++
		}
	}
	return out
}

// overlapsCounters is the stats block keepout (Input…Removed / Library above QR).
func overlapsCounters(cx, cy, pad, w, h int) bool {
	l := int(0.08*float64(w)) - pad
	r := int(0.92*float64(w)) + pad
	t := int(0.07*float64(h)) - pad
	b := int(0.62*float64(h)) + pad
	return cx >= l && cx <= r && cy >= t && cy <= b
}

func quantizeStarDither(base, withStars *image.RGBA, pal color.Palette) *image.Paletted {
	p := image.NewPaletted(withStars.Bounds(), pal)
	draw.Draw(p, p.Bounds(), base, image.Point{}, draw.Src)
	full := image.NewPaletted(withStars.Bounds(), pal)
	draw.FloydSteinberg.Draw(full, full.Bounds(), withStars, image.Point{})
	b := withStars.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			si := withStars.PixOffset(x, y)
			bi := base.PixOffset(x, y)
			dr := shinyAbs8(withStars.Pix[si+0], base.Pix[bi+0])
			dg := shinyAbs8(withStars.Pix[si+1], base.Pix[bi+1])
			db := shinyAbs8(withStars.Pix[si+2], base.Pix[bi+2])
			if dr+dg+db > 18 {
				p.SetColorIndex(x, y, full.ColorIndexAt(x, y))
			}
		}
	}
	return p
}

func shinyAbs8(a, b uint8) int {
	if a >= b {
		return int(a - b)
	}
	return int(b - a)
}

func sampleEmpty(w, h int, next func() float64) (x, y int) {
	zone := next()
	switch {
	case zone < 0.22:
		return int(next() * float64(w)), int(next() * 0.11 * float64(h))
	case zone < 0.42:
		return int(next() * 0.13 * float64(w)), int(0.08*float64(h) + next()*0.55*float64(h))
	case zone < 0.62:
		return int(0.87*float64(w) + next()*0.13*float64(w)), int(0.08*float64(h) + next()*0.55*float64(h))
	case zone < 0.82:
		if next() < 0.5 {
			return int(next() * 0.28 * float64(w)), int(0.55*float64(h) + next()*0.40*float64(h))
		}
		return int(0.72*float64(w) + next()*0.28*float64(w)), int(0.55*float64(h) + next()*0.40*float64(h))
	default:
		return int(next() * float64(w)), int(next() * float64(h))
	}
}

func shinyPalette(base image.Image) color.Palette {
	type key uint32
	freq := map[key]int{}
	b := base.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y += 2 {
		for x := b.Min.X; x < b.Max.X; x += 2 {
			r, g, bl, _ := base.At(x, y).RGBA()
			rr, gg, bb := uint8(r>>11)<<3, uint8(g>>11)<<3, uint8(bl>>11)<<3
			k := key(uint32(rr)<<16 | uint32(gg)<<8 | uint32(bb))
			freq[k]++
		}
	}
	type pair struct {
		k key
		n int
	}
	list := make([]pair, 0, len(freq))
	for k, n := range freq {
		list = append(list, pair{k, n})
	}
	for i := 0; i < len(list); i++ {
		best := i
		for j := i + 1; j < len(list); j++ {
			if list[j].n > list[best].n {
				best = j
			}
		}
		list[i], list[best] = list[best], list[i]
	}
	p := make(color.Palette, 0, 256)
	neons := []color.Color{
		color.RGBA{0, 255, 255, 255}, color.RGBA{0, 200, 255, 255},
		color.RGBA{255, 0, 231, 255}, color.RGBA{255, 60, 180, 255},
		color.RGBA{255, 255, 0, 255}, color.RGBA{255, 200, 0, 255},
		color.RGBA{80, 255, 120, 255}, color.RGBA{255, 120, 40, 255},
		color.RGBA{255, 255, 255, 255}, color.RGBA{0, 0, 0, 255},
	}
	p = append(p, neons...)
	for _, it := range list {
		if len(p) >= 256 {
			break
		}
		p = append(p, color.RGBA{uint8(it.k >> 16), uint8(it.k >> 8), uint8(it.k), 255})
	}
	for _, c := range palette.Plan9 {
		if len(p) >= 256 {
			break
		}
		p = append(p, c)
	}
	return p
}

func starFrame(base image.Image, w, h int, stars []shinyStar, t float64) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(out, out.Bounds(), base, image.Point{}, draw.Src)
	qrL, qrT := int(float64(w)*0.286), int(float64(h)*0.639)
	qrR, qrB := int(float64(w)*0.714), int(float64(h)*0.964)
	for _, s := range stars {
		a, sc := starBlink(t, s.phase)
		if a < 0.08 {
			continue
		}
		sz := int(float64(s.size) * sc)
		if sz < 6 {
			sz = 6
		}
		blitPlus(out, s.x, s.y, sz, s.rgb[0], s.rgb[1], s.rgb[2], a, qrL, qrT, qrR, qrB)
	}
	return out
}

func starBlink(t, phase float64) (alpha, scale float64) {
	const period = 0.42
	u := math.Mod(t/period+phase, 1.0)
	step := int(u * 6)
	if step > 3 {
		step = 6 - step
	}
	levels := [4]float64{0.25, 0.55, 0.85, 1.0}
	a := levels[step]
	if math.Mod(t*0.85+phase*3, 1.0) < 0.12 {
		a = 1.0
	}
	return a, 0.60 + 0.40*a
}

func blitPlus(dst *image.RGBA, cx, cy, size int, r, g, b uint8, alpha float64, qrL, qrT, qrR, qrB int) {
	drawPlus(dst, cx, cy, int(float64(size)*1.45), r, g, b, alpha*0.40, qrL, qrT, qrR, qrB)
	drawPlus(dst, cx, cy, size, r, g, b, alpha, qrL, qrT, qrR, qrB)
	core := size * 45 / 100
	if core < 4 {
		core = 4
	}
	drawPlus(dst, cx, cy, core, 255, 255, 255, alpha*0.95, qrL, qrT, qrR, qrB)
}

func drawPlus(dst *image.RGBA, cx, cy, size int, r, g, b uint8, alpha float64, qrL, qrT, qrR, qrB int) {
	if size < 4 || alpha <= 0 {
		return
	}
	half := size / 2
	thick := size * 10 / 100
	if thick < 3 {
		thick = 3
	}
	fillRectBlend(dst, cx-thick/2, cy-half, thick, size, r, g, b, alpha, qrL, qrT, qrR, qrB)
	fillRectBlend(dst, cx-half, cy-thick/2, size, thick, r, g, b, alpha, qrL, qrT, qrR, qrB)
}

func fillRectBlend(dst *image.RGBA, x0, y0, rw, rh int, r, g, b uint8, a float64, qrL, qrT, qrR, qrB int) {
	bounds := dst.Bounds()
	for y := y0; y < y0+rh; y++ {
		if y < bounds.Min.Y || y >= bounds.Max.Y {
			continue
		}
		for x := x0; x < x0+rw; x++ {
			if x < bounds.Min.X || x >= bounds.Max.X {
				continue
			}
			if x >= qrL && x <= qrR && y >= qrT && y <= qrB {
				continue
			}
			i := dst.PixOffset(x, y)
			dst.Pix[i+0] = shinyLerp8(dst.Pix[i+0], r, a)
			dst.Pix[i+1] = shinyLerp8(dst.Pix[i+1], g, a)
			dst.Pix[i+2] = shinyLerp8(dst.Pix[i+2], b, a)
		}
	}
}

func shinyLerp8(base, over uint8, a float64) uint8 {
	if a >= 1 {
		return over
	}
	if a <= 0 {
		return base
	}
	return uint8(float64(base)*(1-a) + float64(over)*a + 0.5)
}
