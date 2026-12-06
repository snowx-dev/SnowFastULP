package badge

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestEligible(t *testing.T) {
	cases := []struct {
		uniq, total int64
		want        bool
	}{
		{7, 10, false},
		{70, 100, true},
		{69, 100, false},
		{700, 1000, true},
		{699, 1000, false},
		{0, 0, false},
		{50, 50, false},
		{100, 100, true},
		{-1, 100, false},
		{101, 100, false},
		{84, 100, true},
	}
	for _, tc := range cases {
		if got := Eligible(tc.uniq, tc.total); got != tc.want {
			t.Errorf("Eligible(%d,%d)=%v want %v", tc.uniq, tc.total, got, tc.want)
		}
	}
}

func TestWriteShinyGIFSmoke(t *testing.T) {
	oldDur, oldFPS := shinyDurSec, shinyFPS
	shinyDurSec, shinyFPS = 0.25, 8
	t.Cleanup(func() { shinyDurSec, shinyFPS = oldDur, oldFPS })

	dir := t.TempDir()
	pngPath := filepath.Join(dir, "badge-sfu-test.png")
	img := image.NewRGBA(image.Rect(0, 0, 64, 84))
	for y := 0; y < 84; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{R: 5, G: 5, B: 6, A: 255})
		}
	}
	f, err := os.Create(pngPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()

	gifPath, err := WriteShiny(pngPath)
	if err != nil {
		t.Fatalf("WriteShiny: %v", err)
	}
	want := filepath.Join(dir, "badge-sfu-test.gif")
	if gifPath != want {
		t.Fatalf("gif path %q want %q", gifPath, want)
	}
	st, err := os.Stat(gifPath)
	if err != nil || st.Size() < 50 {
		t.Fatalf("gif missing/small: %v %#v", err, st)
	}
	raw, err := os.ReadFile(gifPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 6 || string(raw[:6]) != "GIF89a" {
		t.Fatalf("not GIF89a")
	}
}

func TestShinySibling(t *testing.T) {
	got := shinySibling("/tmp/badge-sfu-abc.png", ".gif")
	if got != "/tmp/badge-sfu-abc.gif" {
		t.Fatalf("got %q", got)
	}
}

func TestSeedStarsAvoidCounters(t *testing.T) {
	const w, h = 980, 1288
	stars := seedStars(w, h)
	if len(stars) < 10 {
		t.Fatalf("too few stars: %d", len(stars))
	}
	for _, s := range stars {
		pad := int(float64(s.size)*0.75) + 6
		if overlapsCounters(s.x, s.y, pad, w, h) {
			t.Fatalf("star at (%d,%d) size=%d overlaps counters keepout", s.x, s.y, s.size)
		}
		// Strict: center must stay outside the unpadded stats box.
		if overlapsCounters(s.x, s.y, 0, w, h) {
			t.Fatalf("star center (%d,%d) inside counters box", s.x, s.y)
		}
	}
}
