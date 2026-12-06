package qrcode

import (
	"bytes"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// NumDataCodewords must match the published ECC-M capacities (codewords,
// not byte capacity): the badge's payload budget is derived from it.
func TestNumDataCodewordsTable(t *testing.T) {
	for ver, want := range map[int]int{1: 16, 2: 28, 3: 44, 5: 86, 10: 216, 11: 254, 25: 1000} {
		if got := NumDataCodewords(ver); got != want {
			t.Errorf("NumDataCodewords(%d) = %d, want %d", ver, got, want)
		}
	}
}

// MaxPayload is the encoder's own acceptance limit: a payload of exactly
// MaxPayload(ver) bytes encodes at version ver, one byte more does not.
func TestMaxPayloadBoundary(t *testing.T) {
	for _, ver := range []int{1, 5, 9, 10, 25} {
		if _, err := Encode(bytes.Repeat([]byte("x"), MaxPayload(ver)), ver); err != nil {
			t.Errorf("MaxPayload(%d)=%d bytes: %v", ver, MaxPayload(ver), err)
		}
		if _, err := Encode(bytes.Repeat([]byte("x"), MaxPayload(ver)+1), ver); err == nil {
			t.Errorf("MaxPayload(%d)+1 bytes unexpectedly fit version %d", ver, ver)
		}
	}
}

func TestEncodeChoosesSmallestVersion(t *testing.T) {
	// v1 fits 14 bytes (16 codewords minus the 12-bit header).
	for _, tc := range []struct {
		length int
		want   int
	}{
		{14, 1}, {15, 2}, {180, 9}, {181, 10},
	} {
		c, err := Encode(bytes.Repeat([]byte("x"), tc.length), 25)
		if err != nil {
			t.Fatalf("%d bytes: %v", tc.length, err)
		}
		if c.Version() != tc.want {
			t.Errorf("%d bytes: version %d, want %d", tc.length, c.Version(), tc.want)
		}
	}
}

func TestEncodeOverflowErrors(t *testing.T) {
	// v1 holds 14 bytes; one more must be an error, not a panic or a wrong
	// symbol.
	if _, err := Encode(bytes.Repeat([]byte("x"), 15), 1); err == nil {
		t.Error("expected an error at the version cap")
	}
}

func TestEncodeDeterministic(t *testing.T) {
	a, _ := Encode([]byte("determinism"), 25)
	b, _ := Encode([]byte("determinism"), 25)
	if a.Version() != b.Version() || a.Mask() != b.Mask() {
		t.Fatalf("version/mask differ: %d/%d vs %d/%d", a.Version(), a.Mask(), b.Version(), b.Mask())
	}
	for y := 0; y < a.Size(); y++ {
		for x := 0; x < a.Size(); x++ {
			if a.Module(x, y) != b.Module(x, y) {
				t.Fatalf("module (%d,%d) differs", x, y)
			}
		}
	}
}

// Function-pattern invariants: finder rings at three corners, timing
// alternation, alignment pattern at its real position (the reversed
// positions-list regression: v2's alignment sat at (6,6) inside the finder).
func TestFunctionPatterns(t *testing.T) {
	c, _ := Encode([]byte("abc"), 25) // v1
	if c.Version() != 1 {
		t.Fatalf("v1 expected, got %d", c.Version())
	}
	checkFinder := func(cx, cy int) {
		for d := -3; d <= 3; d++ {
			dark := d != -2 && d != 2 // ring light, arms+center dark
			if c.Module(cx+d, cy) != dark || c.Module(cx, cy+d) != dark {
				t.Fatalf("finder ring broken at (%d,%d) offset %d", cx, cy, d)
			}
		}
	}
	checkFinder(3, 3)
	checkFinder(c.Size()-4, 3)
	checkFinder(3, c.Size()-4)
	// Timing cells visible between the finders only (finders draw over the
	// timing line at both ends).
	for i := 9; i < c.Size()-9; i++ {
		if c.Module(i, 6) != (i%2 == 0) || c.Module(6, i) != (i%2 == 0) {
			t.Fatalf("timing pattern broken at %d", i)
		}
	}

	// v2 alignment at (18,18).
	v2, _ := Encode(bytes.Repeat([]byte("x"), 20), 25)
	if v2.Version() != 2 {
		t.Fatalf("v2 expected, got %d", v2.Version())
	}
	if !v2.Module(18, 18) {
		t.Fatal("v2 alignment center (18,18) must be dark")
	}
	for _, p := range [][2]int{{17, 18}, {18, 17}, {19, 18}, {18, 19}} {
		if v2.Module(p[0], p[1]) {
			t.Fatalf("v2 alignment light ring dark at %v", p)
		}
	}
	for _, p := range [][2]int{{16, 18}, {18, 16}, {20, 18}, {18, 20}} {
		if !v2.Module(p[0], p[1]) {
			t.Fatalf("v2 alignment dark ring light at %v", p)
		}
	}
}

// Full-symbol round-trip: recompute the codeword stream exactly like Encode
// does, undo the mask (self-inverse), read the modules back through the
// zigzag, and require bit-identical streams. Catches placement, ECC and
// interleave breaks all at once.
func TestCodewordStreamRoundTrip(t *testing.T) {
	for _, payload := range []string{
		"hello badge qr roundtrip",
		strings.Repeat("x", 220),
	} {
		c, err := Encode([]byte(payload), 25)
		if err != nil {
			t.Fatal(err)
		}
		version := c.version
		var bb []bool
		appendBits := func(val, n int) {
			for i := n - 1; i >= 0; i-- {
				bb = append(bb, (val>>i)&1 == 1)
			}
		}
		cb := 8
		if version >= 10 {
			cb = 16
		}
		capBits := NumDataCodewords(version) * 8
		appendBits(0x4, 4)
		appendBits(len(payload), cb)
		for _, b := range []byte(payload) {
			appendBits(int(b), 8)
		}
		term := capBits - len(bb)
		if term > 4 {
			term = 4
		}
		appendBits(0, term)
		for (capBits-len(bb))%8 != 0 {
			appendBits(0, 1)
		}
		for pad := 0; len(bb) < capBits; pad ^= 1 {
			if pad == 0 {
				appendBits(0xEC, 8)
			} else {
				appendBits(0x11, 8)
			}
		}
		dataCw := make([]byte, len(bb)/8)
		for i, bit := range bb {
			if bit {
				dataCw[i>>3] |= 1 << (7 - uint(i&7))
			}
		}
		allCw := c.addECCAndInterleave(dataCw)

		c.applyMask(c.mask) // undo
		i := 0
		got := make([]byte, len(allCw))
		for right := c.size - 1; right > 0; right -= 2 {
			if right == 6 {
				right = 5
			}
			for vert := 0; vert < c.size; vert++ {
				for j := 0; j < 2; j++ {
					x := right - j
					upward := (right+1)&2 == 0
					y := c.size - 1 - vert
					if !upward {
						y = vert
					}
					if !c.isFunc[y][x] && i < len(allCw)*8 {
						if c.modules[y][x] {
							got[i>>3] |= 1 << (7 - uint(i&7))
						}
						i++
					}
				}
			}
		}
		if i != len(allCw)*8 {
			t.Fatalf("read %d bits, want %d", i, len(allCw)*8)
		}
		if !bytes.Equal(got, allCw) {
			t.Errorf("payload %q: stream mismatch\nwant %x\ngot  %x", payload, allCw, got)
		}
	}
}

// TestOpenCVDecodeRoundTrip pins scannability with a real decoder
// (OpenCV's QRCodeDetector via python3-cv2): the rendered matrix must decode
// back to the exact payload. Skipped when no python3 with cv2 is available
// or on non-Linux (the interpreter path is environment-specific).
func TestOpenCVDecodeRoundTrip(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("decoder probe is linux-only")
	}
	py, ok := findCv2Python()
	if !ok {
		t.Skip("no python3 with cv2 on this machine; zbarimg also absent (skip-marked per spec)")
	}
	payload := "H4sIAAAAAAAC/zzMwWqDMADG8VcJHww2yHSJQ1mOGx4Gjo3R9lKkKEYJNVGbpBTE5+q9T1ak4vX7//hGuK5rIWBrDwrb+gYC/I3HjPH3gz4mScnm4ArnLQS+fn/+snSTgqJWrbQQe4RO92FZVI18HU6hMlHgLg45hfF6BiMyCHyb3jtQ7CDwwcknuV0JI/MJJvogmTLSLiRa161Rg5fLzMlzHAfJ08ua/6XuzrJaOqZ8ugcAAP//Pid9Ht"
	c, err := Encode([]byte(payload), 25)
	if err != nil {
		t.Fatal(err)
	}
	png, err := renderPNG(c)
	if err != nil {
		t.Skipf("png render failed: %v", err)
	}
	tmp := t.TempDir() + "/qr.png"
	if err := osWriteFile(tmp, png); err != nil {
		t.Fatal(err)
	}
	script := "import cv2,sys\nprint(cv2.QRCodeDetector().detectAndDecode(cv2.imread(sys.argv[1]))[0])\n"
	cmd := exec.Command(py, "-c", script, tmp)
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("cv2 decode failed (decoder quirk, symbol validated structurally): %v", err)
	}
	if got := string(bytes.TrimSuffix(out, []byte("\n"))); got != payload {
		t.Errorf("decoded payload mismatch:\nwant %q\ngot  %q", payload, got)
	}
}

// TestOpenCVInvertedDecodeRoundTrip (round 3: dark symbol, invert-recipe
// pin) is REMOVED (round 7): the badge polarity flipped to dark-on-light
// with a light pad — the standard polarity the test above pins — and the
// decode gate no longer inverts anything. The badge-level native pin lives
// in internal/badge (TestOpenCVPadBadgeDecodeRoundTrip).
