package qrcode

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"strings"
)

// renderPNG draws the symbol at 8px/module with a 4-module white margin —
// a decoder-friendly rasterization of the grid.
func renderPNG(c *Code) ([]byte, error) {
	const scale = 8
	const quiet = 6
	side := (c.Size() + 2*quiet) * scale
	img := image.NewGray(image.Rect(0, 0, side, side))
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			img.SetGray(x, y, color.Gray{Y: 0xff})
		}
	}
	for my := 0; my < c.Size(); my++ {
		for mx := 0; mx < c.Size(); mx++ {
			if !c.Module(mx, my) {
				continue
			}
			for dy := 0; dy < scale; dy++ {
				for dx := 0; dx < scale; dx++ {
					img.SetGray((mx+quiet)*scale+dx, (my+quiet)*scale+dy, color.Gray{Y: 0})
				}
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// renderPNGInverted (round 3 dark-symbol render) and cv2DecodeScriptInvert
// (the invert-recipe decode script) were REMOVED (round 7): the badge
// polarity flipped to dark-on-light with a light pad, and the decode gate
// no longer inverts anything. renderPNG (standard polarity above) is the
// encoder decode pin.

// findCv2Python returns an interpreter that can import cv2, or ok=false.
func findCv2Python() (string, bool) {
	for _, py := range []string{"/usr/bin/python3", "python3"} {
		if strings.Contains(py, "/") {
			if _, err := os.Stat(py); err != nil {
				continue
			}
		} else if _, err := exec.LookPath(py); err != nil {
			continue
		}
		if err := exec.Command(py, "-c", "import cv2").Run(); err == nil {
			return py, true
		}
	}
	return "", false
}

func osWriteFile(path string, data []byte) error { return os.WriteFile(path, data, 0o644) }
