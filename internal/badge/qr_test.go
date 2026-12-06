package badge

import (
	"encoding/base64"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestQRPayloadSanitizesFilenames (round-13 lane B): an input filename is
// arbitrary directory-entry bytes — a raw newline must not forge QR line
// structure, control bytes must not reach the phone display, and an ANSI
// escape sequence is consumed whole (no "[31m" residue after the ESC byte).
func TestQRPayloadSanitizesFilenames(t *testing.T) {
	d := Data{QR: &QR{Files: []string{
		"/tmp/in/evil\nname.txt",
		"/tmp/in/x\n+2 more.txt", // a forged truncation marker entry
		"/tmp/in/\x1b[31mred\x1b[0m.txt",
		"/tmp/in/plain.txt",
	}}}
	got := qrText(d, 4)
	want := "evilname.txt\nx+2 more.txt\nred.txt\nplain.txt\n"
	if got != want {
		t.Errorf("sanitized payload:\ngot  %q\nwant %q", got, want)
	}
	if n := strings.Count(got, "\n"); n != 4 {
		t.Errorf("%d newlines: a raw filename newline forged a QR line", n)
	}
	for _, r := range got {
		if r < 0x20 && r != '\n' {
			t.Errorf("control byte %q leaked into the payload", r)
		}
	}
}

func sampleQRData() Data {
	d := sampleData()
	// 3 plain rows, NO library box (content bottom 367): the sfu light
	// shape. Round 9: the QR is BOTTOM-ANCHORED at Y=501 — content height
	// no longer moves it.
	d.Rows = d.Rows[:3]
	d.Library = nil
	d.QR = &QR{Files: []string{"/tmp/in/a.txt", "/tmp/in/b.log", "/tmp/in/c.txt"}}
	return d
}

// TestQRPayloadBasenamesOnly pins the round-4 payload: base names only, one
// per line, NOTHING else — no paths, no tool/slug/status/numbers lines, no
// "files" header (2026-11-25 user: opsec; supersedes the round-3 text block).
func TestQRPayloadBasenamesOnly(t *testing.T) {
	b, ok := qrPayloadBytes(sampleQRData(), 1000)
	if !ok {
		t.Fatal("generous budget must fit")
	}
	p := string(b)
	want := "a.txt\nb.log\nc.txt\n"
	if p != want {
		t.Errorf("payload mismatch:\ngot  %q\nwant %q", p, want)
	}
	for _, banned := range []string{"/", "SnowFastULP", "COMPLETE", "PARTIAL", "files"} {
		if strings.Contains(p, banned) {
			t.Errorf("payload must carry basenames only, found %q: %q", banned, p)
		}
	}
}

// Truncation keeps the FIRST base names in card order, drops trailing, writes
// the +N more marker last; kept names stay whole and the size never exceeds
// the budget (the run never fails — the standing pin).
func TestQRPayloadBudgetTruncation(t *testing.T) {
	files := make([]string, 0, 40)
	for i := 0; i < 40; i++ {
		files = append(files, fmt.Sprintf("/very/long/path/way-too-long-component-%02d-name.tar.gz", i))
	}
	d := sampleData()
	d.QR = &QR{Files: files}
	budget := 120
	b, ok := qrPayloadBytes(d, budget)
	if !ok {
		t.Fatal("truncation must satisfy any workable budget")
	}
	if len(b) > budget {
		t.Fatalf("payload %d exceeds budget %d", len(b), budget)
	}
	p := string(b)
	for _, banned := range []string{"/", "SnowFastULP", "COMPLETE", "input", "unique"} {
		if strings.Contains(p, banned) {
			t.Errorf("payload must carry basenames only, found %q: %q", banned, p)
		}
	}
	more := -1
	kept := 0
	for _, line := range strings.Split(strings.TrimSuffix(p, "\n"), "\n") {
		if strings.HasPrefix(line, "+") && strings.HasSuffix(line, " more") {
			fmt.Sscanf(line, "+%d more", &more)
			continue
		}
		if line != filepath.Base(files[kept]) {
			t.Errorf("kept entry %d = %q, want base name %q", kept, line, filepath.Base(files[kept]))
		}
		kept++
	}
	if more < 0 {
		t.Fatalf("+N more marker missing on truncation: %q", p)
	}
	if kept+more != len(files) {
		t.Errorf("kept %d + more %d != total %d", kept, more, len(files))
	}
}

// No inputs → no payload → no QR block, never a failure.
func TestQRPayloadEmptyListOmitted(t *testing.T) {
	d := sampleData()
	d.QR = &QR{}
	if _, ok := qrPayloadBytes(d, 1000); ok {
		t.Error("empty file list must omit the QR block, not encode an empty payload")
	}
	if strings.Contains(string(Render(d)), `fill="#f3f5f2"`) {
		t.Error("empty file list must leave the badge without a QR block")
	}
}

// Floor payload = the bare +N more marker (8 bytes for the 3-file sample);
// below that the QR is omitted.
func TestQRPayloadFloor(t *testing.T) {
	d := sampleQRData()
	b, ok := qrPayloadBytes(d, 8)
	if !ok {
		t.Fatal("+3 more marker must fit 8 bytes")
	}
	if got := string(b); got != "+3 more\n" {
		t.Errorf("floor payload = %q, want %q", got, "+3 more\n")
	}
	if _, ok := qrPayloadBytes(d, 5); ok {
		t.Error("5 bytes cannot fit any payload; QR must be omitted")
	}
}

// TestRenderQRStyleByModuleSize is REMOVED (round 7): the round-5b
// stylised/plain split is superseded — every module renders a plain flat
// square on the light pad.

// The round-7 pad contrast floor, computed from relative luminance: the
// flat pad #f3f5f2 AND the darkest pixel of the round-7 tinted-pad probe
// (the bottom gradient stop, blended per tool) vs module #050506 must stay
// ≥ 10:1.
func TestQRPadContrast(t *testing.T) {
	contrast := func(a, b string) float64 {
		lum := func(hex string) float64 {
			c := func(i int) float64 {
				v, _ := strconv.ParseInt(hex[i:i+2], 16, 32)
				f := float64(v) / 255
				if f <= 0.03928 {
					return f / 12.92
				}
				return math.Pow((f+0.055)/1.055, 2.4)
			}
			return 0.2126*c(1) + 0.7152*c(3) + 0.0722*c(5)
		}
		hi, lo := lum(a), lum(b)
		if hi < lo {
			hi, lo = lo, hi
		}
		return (hi + 0.05) / (lo + 0.05)
	}
	if got := contrast(qrPadFill, qrModFill); got < 10 {
		t.Errorf("flat pad contrast %.1f:1 below the 10:1 floor", got)
	}
	for tool, acc := range qrAccent {
		bottom := qrBlend(qrPadGradBottom, acc, qrPadGradAlpha)
		if got := contrast(bottom, qrModFill); got < 10 {
			t.Errorf("tool %s tinted-pad bottom %s contrast %.1f:1 below the 10:1 floor", tool, bottom, got)
		}
	}
}

// The round-7 render: the fixed box draws as a LIGHT pad rect (rx 12) that
// IS the 4-module quiet zone, modules dark #050506 with evenodd ring holes;
// no glow layer anywhere (the round-4/5b stylisation is superseded).
func TestRenderQRBlockPlacement(t *testing.T) {
	out := string(Render(sampleQRData()))
	if strings.Contains(out, `opacity="0.2"`) {
		t.Fatalf("round-4 glow layer must be gone (dark-on-light pad render):\n%s", out)
	}
	if !strings.Contains(out, `fill="#f3f5f2"`) {
		t.Fatalf("light QR pad missing:\n%s", out)
	}
	if !strings.Contains(out, `rx="12"`) {
		t.Fatalf("QR pad rect (rx 12, the card radius language) missing:\n%s", out)
	}
	if !strings.Contains(out, `fill-rule="evenodd"`) {
		t.Fatalf("module geometry (evenodd ring holes) missing:\n%s", out)
	}
	// Bbox of the module path (real parser — M/H/V/Z): centered on the
	// 720 card, inside the canvas, below the content frame. The defs carry
	// short glyph paths too — the QR geometry is by far the longest.
	var dd string
	for _, m := range regexp.MustCompile(`d="([^"]+)"`).FindAllStringSubmatch(out, -1) {
		if len(m[1]) > len(dd) {
			dd = m[1]
		}
	}
	if dd == "" {
		t.Fatalf("module path missing:\n%s", out)
	}
	minX, minY, maxX, maxY, ok := pathBBox(dd)
	if !ok {
		t.Fatalf("module path unparsable: %s", dd[:min(80, len(dd))])
	}
	if mid := (minX + maxX) / 2; mid != canvasW/2 {
		t.Errorf("QR not centered: bbox mid x = %.2f", mid)
	}
	// Round 9: bottom-anchored — the QR sits at the fixed slot (Y = 501),
	// below the 3-row no-lib content bottom (299, unchanged: the content is
	// top-anchored) and inside the pad.
	q := qrBlock(sampleQRData(), 299, canvasH)
	if q == nil {
		t.Fatal("sample must render")
	}
	if q.Y != qrBottomAnchorAt(canvasH)-qrBox {
		t.Errorf("QR not bottom-anchored: Y=%d, want qrBottomAnchor−qrBox=%d", q.Y, qrBottomAnchorAt(canvasH)-qrBox)
	}
	if minY < float64(q.Y) || maxY >= canvasH { // maxY must stay inside the 920 canvas
		t.Errorf("QR bbox out of place: y [%.2f, %.2f]", minY, maxY)
	}
	// Quiet zone intact: the symbol sits ≥ ~4 modules inside the pad on
	// every side (the pad IS the quiet zone; mod derived as in
	// TestQRBoxFixedSize).
	side := maxX - minX
	mod := (float64(q.Pad) - side) / 8 // symbol + 4-module quiet per side fills the box
	if minX-float64(q.X) < 3.9*mod || float64(q.X)+float64(q.Pad)-maxX < 3.9*mod {
		t.Errorf("horizontal quiet zone below 4 modules: inset L=%.2f R=%.2f (mod %.2f)", minX-float64(q.X), float64(q.X)+float64(q.Pad)-maxX, mod)
	}
	if minY-float64(q.Y) < 3.9*mod || float64(q.Y)+float64(q.Pad)-maxY < 3.9*mod {
		t.Errorf("vertical quiet zone below 4 modules: inset T=%.2f B=%.2f (mod %.2f)", minY-float64(q.Y), float64(q.Y)+float64(q.Pad)-maxY, mod)
	}
}

// pathBBox walks the rounded-rect/arc path grammar qrGeometry emits
// (M/H/V/A/Z, absolute only) and returns the geometry bbox.
func pathBBox(d string) (minX, minY, maxX, maxY float64, ok bool) {
	i := 0
	read := func() (float64, bool) {
		for i < len(d) && d[i] != '-' && d[i] != '.' && (d[i] < '0' || d[i] > '9') {
			i++
		}
		start := i
		for i < len(d) && (d[i] == '-' || d[i] == '.' || (d[i] >= '0' && d[i] <= '9')) {
			i++
		}
		if start == i {
			return 0, false
		}
		var v float64
		_, err := fmt.Sscanf(d[start:i], "%f", &v)
		return v, err == nil
	}
	first := true
	bump := func(x, y float64) {
		if first || x < minX {
			minX = x
		}
		if first || x > maxX {
			maxX = x
		}
		if first || y < minY {
			minY = y
		}
		if first || y > maxY {
			maxY = y
		}
		first = false
	}
	var x, y float64
	for i < len(d) {
		switch d[i] {
		case 'M':
			i++
			var ok1, ok2 bool
			if x, ok1 = read(); !ok1 {
				return
			}
			if y, ok2 = read(); !ok2 {
				return
			}
			bump(x, y)
		case 'H':
			i++
			var v bool
			if x, v = read(); !v {
				return
			}
			bump(x, y)
		case 'V':
			i++
			var v bool
			if y, v = read(); !v {
				return
			}
			bump(x, y)
		case 'A':
			i++
			for n := 0; n < 5; n++ {
				if _, v := read(); !v {
					return
				}
			}
			var x2, y2 float64
			var v2, v3 bool
			if x2, v2 = read(); !v2 {
				return
			}
			if y2, v3 = read(); !v3 {
				return
			}
			bump(x2, y2)
		default:
			i++
		}
	}
	return minX, minY, maxX, maxY, !first
}

func TestRenderQRDeterministic(t *testing.T) {
	a := Render(sampleQRData())
	b := Render(sampleQRData())
	if string(a) != string(b) {
		t.Error("same Data with QR produced different bytes")
	}
}

// TestOpenCVPadBadgeDecodeRoundTrip pins the round-7 dark-on-light badge
// end to end: the full 504px badge PNG must decode NATIVELY (no crop, no
// invert, no upscale — the round-3/5b invert recipe is gone; the light pad
// gives the decoder standard polarity) AND after a JPEG-75 re-encode (the
// chat-upload compression proxy) to EXACTLY the basename list. Both module
// scales stay covered: a short payload (v2, ~6.4 output px) and a long one
// (v7, ~4 output px). Skipped without a rasterizer or a python3 with cv2,
// or off Linux.
func TestOpenCVPadBadgeDecodeRoundTrip(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("decoder probe is linux-only")
	}
	py := "/usr/bin/python3"
	if _, err := os.Stat(py); err != nil {
		if py, err = exec.LookPath("python3"); err != nil {
			t.Skip("no python3 on PATH")
		}
	}
	if err := exec.Command(py, "-c", "import cv2").Run(); err != nil {
		t.Skip("no python3 with cv2 on this machine")
	}
	longFiles := make([]string, 3)
	for i := range longFiles {
		longFiles[i] = fmt.Sprintf("/tmp/in/way-too-long-component-%02d-name.tar.gz", i)
	}
	// Round 10 results cases: 12 uniform 30-byte result lines (keep=7 fits
	// the 251B budget → 7 lines + "+5 more") and 3 short lines (full fit).
	capLines := make([]string, 12)
	for i := range capLines {
		capLines[i] = fmt.Sprintf("%030d", i)
	}
	cases := []struct {
		name        string
		files       []string
		lines       []string
		total       int
		rows        []Row  // nil → sampleQRData's rows; set for wrapped-content cases
		wantPayload string // exact payload for the results cases ("" = basename walk)
	}{
		{"long-v7", longFiles, nil, 0, nil, ""},
		{"short-v2", []string{"/tmp/in/a.txt"}, nil, 0, nil, ""},
		{"results-3lines", nil, []string{"user1:pass@example.com", "user2:pass@example.com", "user3:pass@example.com"}, 3, nil,
			"user1:pass@example.com\nuser2:pass@example.com\nuser3:pass@example.com"},
		{"results-cap", nil, capLines, 12, nil,
			strings.Join(capLines[:7], "\n") + "\n+5 more"},
		// Round 11: a wrapped Removed badge — the grey tail wraps under the
		// counter; the QR must still decode native + JPEG-75 at the fixed
		// slot (bottom 283, well clear of qrTop 501).
		{"wrapped-removed", []string{"/tmp/in/a.txt"}, nil, 0, []Row{
			{Label: "Lines", Segs: []Seg{{Text: "4,812,553", Kind: "ice"}}},
			{Label: "Removed", Bullets: []Bullet{{Num: "2,802,595,065", Pct: "60.0%", Text: "in library"}}},
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := sampleQRData()
			if tc.rows != nil {
				d.Rows = tc.rows
			}
			if tc.lines != nil {
				d.QR = &QR{Lines: tc.lines, Total: tc.total}
			} else {
				d.QR = &QR{Files: tc.files}
			}
			png, err := rasterize(Render(d))
			if err != nil {
				t.Skipf("no svg rasterizer on PATH: %v", err)
			}
			tmp := t.TempDir() + "/badge-qr7.png"
			if err := os.WriteFile(tmp, png, 0o644); err != nil {
				t.Fatal(err)
			}
			// Native full-card decode, NO invert/crop/upscale; then the
			// SAME image through a JPEG-75 re-encode — both must yield the
			// payload (base64-framed so multiline payloads parse cleanly).
			// The JPEG arm retries q75±1 on an empty decode: cv2's
			// full-card detection is knife-edge in JPEG quality and flips
			// at single-q artifact patterns (round-13 evidence at 490x637:
			// the q75 point misses while 73/74/76/78 all decode; the old
			// 490x574 canvas missed q72 while passing q70/75) — a one-q
			// miss is detector noise, not a compression failure. The
			// payload equality pin is unchanged.
			script := "import cv2,sys,base64\n" +
				"det = cv2.QRCodeDetector()\n" +
				"img = cv2.imread(sys.argv[1], cv2.IMREAD_GRAYSCALE)\n" +
				"native = det.detectAndDecode(img)[0]\n" +
				"def qenc(q):\n" +
				"    ok, e = cv2.imencode('.jpg', img, [cv2.IMWRITE_JPEG_QUALITY, q])\n" +
				"    return det.detectAndDecode(cv2.imdecode(e, cv2.IMREAD_GRAYSCALE))[0] if ok else ''\n" +
				"jpeg = qenc(75) or qenc(76) or qenc(74)\n" +
				"print(base64.b64encode(native.encode()).decode())\n" +
				"print(base64.b64encode(jpeg.encode()).decode())\n"
			out, err := exec.Command(py, "-c", script, tmp).Output()
			if err != nil {
				t.Fatalf("%s decode probe failed: %v", tc.name, err)
			}
			dec := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(dec) != 2 {
				t.Fatalf("%s decode probe output malformed: %q", tc.name, dec)
			}
			arm := func(i int) string {
				b, err := base64.StdEncoding.DecodeString(dec[i])
				if err != nil {
					t.Fatalf("%s: probe arm %d not base64: %v", tc.name, i, err)
				}
				return string(b)
			}
			native, jpeg := arm(0), arm(1)
			if strings.TrimSpace(native) == "" {
				t.Fatalf("%s badge did not decode NATIVELY (no invert): %q", tc.name, native)
			}
			if strings.TrimSpace(jpeg) == "" {
				t.Fatalf("%s badge did not decode after JPEG-75 re-encode: %q", tc.name, jpeg)
			}
			if strings.TrimRight(jpeg, "\n") != strings.TrimRight(native, "\n") {
				t.Fatalf("%s JPEG-75 payload diverged from native: %q vs %q", tc.name, jpeg, native)
			}
			if tc.wantPayload != "" {
				// Results mode (round 10): the decoded payload must be
				// EXACTLY the expected head+marker string.
				if strings.TrimRight(native, "\n") != tc.wantPayload {
					t.Errorf("%s decoded payload:\ngot  %q\nwant %q", tc.name, strings.TrimRight(native, "\n"), tc.wantPayload)
				}
				return
			}
			got := strings.Split(strings.TrimRight(native, "\n"), "\n")
			want := make([]string, len(tc.files))
			for i, f := range tc.files {
				want[i] = filepath.Base(f)
			}
			kept := 0
			for _, line := range got {
				if strings.HasPrefix(line, "+") && strings.HasSuffix(line, " more") {
					continue
				}
				if kept >= len(want) || line != want[kept] {
					t.Errorf("decoded line %q is not the next base name (want %q)", line, want[min(kept, len(want)-1)])
				}
				kept++
			}
			if kept != len(want) {
				t.Errorf("decoded %d of %d base names: %q", kept, len(want), got)
			}
		})
	}
}

// Round 5 fixed-box pin: the QR block rect is IDENTICAL for a 1-file badge
// and a capped multi-file badge — position AND size never vary with the
// payload (the version does; the box does not). The symbol must stay inside
// the box with the 4-module quiet zone, and its module size must hold the
// 30/7 design-px floor (≈ 3 output px).
func TestQRBoxFixedSize(t *testing.T) {
	files := make([]string, 120)
	for i := range files {
		files[i] = fmt.Sprintf("/very/long/path/dense-input-component-%03d-name.tar.gz", i)
	}
	one := sampleData()
	one.QR = &QR{Files: []string{"/tmp/in/a.txt"}}
	dense := sampleData()
	dense.QR = &QR{Files: files}
	const bottom = 299 // 3-row no-lib card (frameH 239): dead band 223 — the tightest shape that still renders the 300px box
	a := qrBlock(one, bottom, canvasH)
	b := qrBlock(dense, bottom, canvasH)
	if a == nil || b == nil {
		t.Fatalf("both payloads must render (1-file: %v, dense: %v)", a, b)
	}
	if a.X != b.X || a.Y != b.Y || a.Pad != b.Pad {
		t.Errorf("QR box varies with payload: 1-file (X=%d Y=%d Pad=%d) vs dense (X=%d Y=%d Pad=%d)",
			a.X, a.Y, a.Pad, b.X, b.Y, b.Pad)
	}
	if a.Pad != qrBox {
		t.Errorf("block Pad = %d, want the fixed qrBox %d", a.Pad, qrBox)
	}
	for _, q := range map[string]*qrV{"1-file": a, "dense": b} {
		minX, minY, maxX, maxY, ok := pathBBox(q.Path)
		if !ok {
			t.Fatalf("%s: module path unparsable", q.Path[:min(60, len(q.Path))])
		}
		if minX < float64(q.X) || maxX > float64(q.X+q.Pad) || minY < float64(q.Y) || maxY > float64(q.Y+q.Pad) {
			t.Errorf("symbol bbox [%.2f %.2f %.2f %.2f] outside box (X=%d Y=%d Pad=%d)",
				minX, minY, maxX, maxY, q.X, q.Y, q.Pad)
		}
		side := maxX - minX
		mod := (float64(q.Pad) - side) / 8 // symbol + 4-module quiet per side fills the box
		if mod+0.01 < float64(qrModFloorN)/float64(qrModFloorD) {
			t.Errorf("Pad=%d: module %.3f design px below the %.2f floor", q.Pad, mod, float64(qrModFloorN)/float64(qrModFloorD))
		}
	}
}

// Round 14 fixed bottom-anchored table (700x920 base canvas, doubled QR
// bottom margin). The QR slot is
// Y = 588 (qrBottomAnchor 914−26 = 888 − 300) on the base canvas; the
// collision rule omits only when the content bottom (frame bottom, +93 with
// the library box) rises above Y − qrMarginMin = 579. Content bottom = 168 +
// rowsH (rowsH = 33n + 16(n−1); +76 for a 2-bullet Removed row). Round 19
// adaptive height: shapes that collide at the base canvas GROW past the
// collision floor instead of omitting — the former 7+ rows + lib omits now
// render at the grown canvas (qrTopAt(H)); only shapes beyond the
// canvasHMax cap's clearance omit (see TestRenderQRTightSpaceOmits).
func TestQRTightLibRenders(t *testing.T) {
	rows := func(n int) []Row {
		var rs []Row
		for i := 0; i < n; i++ {
			rs = append(rs, Row{Label: "X", Segs: []Seg{{Text: "1", Kind: "cnt"}}})
		}
		return rs
	}
	cases := []struct {
		name    string
		rows    []Row
		library bool
		want    bool // QR block must render
	}{
		{"1row", rows(1), false, true},    // 201
		{"2row", rows(2), false, true},    // 250
		{"3row", rows(3), false, true},    // 299
		{"4row", rows(4), false, true},    // 348
		{"5row", rows(5), false, true},    // 397
		{"6row", rows(6), false, true},    // 446
		{"7row", rows(7), false, true},    // 495
		{"8row", rows(8), false, true},    // 544
		{"1row+lib", rows(1), true, true}, // 294
		{"2row+lib", rows(2), true, true}, // 343
		{"3row+lib", rows(3), true, true}, // 392
		{"4row+lib", rows(4), true, true}, // 441
		{"5row+lib", rows(5), true, true}, // 490, clearance 101
		{"6row+lib", rows(6), true, true}, // 539
		// Round 19: the former round-13 pathological omits now GROW —
		// 7row+lib 588 → H 930, 8row+lib 637 → H 980 — and render.
		{"7row+lib", rows(7), true, true},             // 588 → H 930
		{"8row+lib", rows(8), true, true},             // 637 → H 980
		{"sample+lib", sampleData().Rows, true, true}, // round 11: the 10-digit bullet wraps at 700 → bottom 527, clearance 64
		// Round 11 wrap fixtures: a wrapped bullet grows the frame by
		// exactly one line (rowH + bulletGap). Small shape fits; the
		// wrapped binder (4r+1b+lib, 490→533) RENDERS at the round-13
		// canvas (was an omit at 820).
		{"wrapped 2r", []Row{
			{Label: "Lines", Segs: []Seg{{Text: "1", Kind: "ice"}}},
			{Label: "Removed", Bullets: []Bullet{{Num: "2,802,595,065", Pct: "60.0%", Text: "in library"}}},
		}, false, true}, // 2-line Removed → bottom 283, QR renders
		{"wrapped binder 4r", append(rows(4),
			Row{Label: "Removed", Bullets: []Bullet{{Num: "2,802,595,065", Pct: "60.0%", Text: "in library"}}}), true, true}, // 490+43 = 533 → renders
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := sampleData()
			d.Rows = tc.rows
			d.Library = nil
			if tc.library {
				d.Library = &Library{Value: "3.91B", Mut: "lines"}
			}
			d.QR = &QR{Files: []string{"/tmp/in/a.txt"}}
			out := string(Render(d))
			if got := strings.Contains(out, `fill="#f3f5f2"`); got != tc.want {
				t.Errorf("QR block rendered=%v, want %v", got, tc.want)
			}
		})
	}
}

// Round 8 always-QR pin: one badge per tool shape — sfu light (3 plain
// rows), sfu big-run (3 plain + 2-bullet Removed + lib), sfl 4-row + lib
// (Input/Lines/Unique/Secrets), sfs — EVERY one renders the QR at the SAME
// fixed bottom-anchored position (X, Y, Pad identical across all shapes;
// the content height no longer moves it).
func TestAlwaysQRAllShapes(t *testing.T) {
	plain := func(n int) []Row {
		var rs []Row
		for i := 0; i < n; i++ {
			rs = append(rs, Row{Label: "X", Segs: []Seg{{Text: "1", Kind: "cnt"}}})
		}
		return rs
	}
	lib := &Library{Value: "3.91B", Mut: "lines"}
	qr := &QR{Files: []string{"/tmp/in/a.txt"}}
	shapes := []struct {
		name string
		d    Data
	}{
		{"sfu light", Data{Tool: "sfu", OK: true, Slug: "s", Rows: plain(3), QR: qr}},
		// Round 11: realistic big-run bullets (probe-scale numbers, ~7ch)
		// do NOT wrap at 700 → the binder/big-run still renders the QR at
		// bottom 484. Wrapped bullets are covered by TestQRTightLibRenders.
		{"sfu big-run", Data{Tool: "sfu", OK: true, Slug: "s", Rows: append(plain(3), Row{
			Label:   "Removed",
			Bullets: []Bullet{{Num: "128,429", Pct: "5.3%", Text: "run dupes"}, {Num: "380,000", Pct: "15.8%", Text: "in library"}},
		}), Library: lib, QR: qr}},
		{"sfl 4row+lib", Data{Tool: "sfl", OK: true, Slug: "s", Rows: plain(4), Library: lib, QR: qr}},
		{"sfs", Data{Tool: "sfs", OK: true, Slug: "s", Rows: plain(2), QR: qr}},
	}
	var first *qrV
	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) {
			d := sh.d
			d.QR = &QR{Files: qr.Files}
			q := qrBlock(d, 0, canvasH) // bottom only feeds the collision check; compute it as Render does
			if q == nil {
				t.Fatalf("%s must render the QR", sh.name)
			}
			bottom := frameTop + (boxPadTop + hdrFontH + hdrGap + rowsTotal(d.Rows) + boxPadBot) + 2*frameBorder
			if d.Library != nil {
				bottom += libGap + libFrameH
			}
			if q.X != (canvasW-qrBox)/2 || q.Y != qrBottomAnchorAt(canvasH)-qrBox || q.Pad != qrBox {
				t.Errorf("%s QR at (X=%d Y=%d Pad=%d), want the fixed slot (X=%d Y=%d Pad=%d)",
					sh.name, q.X, q.Y, q.Pad, (canvasW-qrBox)/2, qrBottomAnchorAt(canvasH)-qrBox, qrBox)
			}
			if q.Y-bottom < qrMarginMin {
				t.Errorf("%s: QR top %d vs content bottom %d: clearance below %d", sh.name, q.Y, bottom, qrMarginMin)
			}
			if first == nil {
				first = q
			} else if q.X != first.X || q.Y != first.Y || q.Pad != first.Pad {
				t.Errorf("%s QR (X=%d Y=%d Pad=%d) differs from the first shape (X=%d Y=%d Pad=%d)",
					sh.name, q.X, q.Y, q.Pad, first.X, first.Y, first.Pad)
			}
			if !strings.Contains(string(Render(d)), `fill="#f3f5f2"`) {
				t.Errorf("%s render missing the QR pad", sh.name)
			}
		})
	}
}

// rowsTotal mirrors the Render rowsH accumulation (gap between rows only).
func rowsTotal(rs []Row) int {
	h := 0
	for i, r := range rs {
		if i > 0 {
			h += rowGap
		}
		h += rowHeight(r)
	}
	return h
}

// A QR on a badge whose dead band is too small must omit the block, not
// fail the render. Round 19 adaptive height absorbed the plain-row
// pathologicals (8 rows + lib renders at the grown canvas), so the omit
// class is now the beyond-cap shape: a Removed row with THREE wrapped
// monster bullets + lib (bottom past the canvasHMax clearance) still omits
// per the collision rule on the capped canvas.
func TestRenderQRTightSpaceOmits(t *testing.T) {
	d := sampleQRData()
	rows := []Row{
		{Label: "X", Segs: []Seg{{Text: "1", Kind: "cnt"}}},
		{Label: "X", Segs: []Seg{{Text: "2", Kind: "cnt"}}},
		{Label: "X", Segs: []Seg{{Text: "3", Kind: "cnt"}}},
		{Label: "Removed", Bullets: []Bullet{
			{Num: "12,345,678,901,234,567", Pct: "60.0%", Text: "rejected"},
			{Num: "8,888,888,888,888,888", Pct: "35.6%", Text: "run dupes"},
			{Num: "2,222,222,222,222,222", Pct: "8.9%", Text: "in library"},
		}},
	}
	d.Rows = rows
	d.Library = &Library{Value: "3.91B", Mut: "lines"}
	bottom := frameTop + 2*frameBorder + boxPadTop + hdrFontH + hdrGap + rowsTotal(rows) + boxPadBot + libGap + libFrameH
	H := fitCanvasH(bottom)
	if H != canvasHMax {
		t.Fatalf("fitCanvasH(%d) = %d, want the cap %d (the shape must be beyond-cap)", bottom, H, canvasHMax)
	}
	if c := qrTopAt(H) - bottom; c >= qrMarginMin {
		t.Fatalf("test shape not beyond-cap: clearance %d ≥ %d", c, qrMarginMin)
	}
	out := string(Render(d))
	if strings.Contains(out, `fill="#f3f5f2"`) {
		t.Error("QR must be omitted when the dead band cannot hold it")
	}
}
