package badge

import (
	"bytes"
	"encoding/binary"
	"os/exec"
	"strings"
	"testing"
)

// opsec pin (round 17b): every rasterizer arm must emit a PNG with NO tEXt
// metadata chunks — ImageMagick's default embeds date:create / date:modify /
// date:timestamp tEXt chunks carrying wall-clock time AND the TZ offset into
// a badge meant for sharing. `identify -verbose` cannot verify this (it
// prints date: properties from the file mtime even for chunk-free PNGs), so
// this walks the chunk table directly. rsvg-convert adds no tEXt by default
// (argument-unchanged arm); the IM arms carry
// -define png:exclude-chunk=date,time.

func pngChunkTypes(png []byte) []string {
	if !bytes.HasPrefix(png, []byte("\x89PNG")) {
		return nil
	}
	r := bytes.NewReader(png[8:])
	var types []string
	for {
		var hdr [8]byte
		if _, err := r.Read(hdr[:]); err != nil {
			break
		}
		ln := binary.BigEndian.Uint32(hdr[0:4])
		types = append(types, string(hdr[4:8]))
		if _, err := r.Seek(int64(ln)+4, 1); err != nil {
			break
		}
	}
	return types
}

func assertNoMetadataChunks(t *testing.T, which string, png []byte) {
	t.Helper()
	types := pngChunkTypes(png)
	if len(types) == 0 {
		t.Fatalf("%s: output is not a PNG", which)
	}
	for _, typ := range types {
		if typ == "tEXt" {
			t.Errorf("%s: PNG carries a tEXt metadata chunk (date/time leak); chunks=%v", which, types)
			return
		}
	}
}

func TestRasterizedPNGHasNoMetadataChunks(t *testing.T) {
	svg := Render(sampleData())
	pngBytes, err := rasterize(svg)
	if err != nil {
		t.Skipf("no rasterizer on PATH: %v", err)
	}
	assertNoMetadataChunks(t, "selected rasterizer", pngBytes)
	// each arm individually, so a machine with rsvg-convert installed still
	// pins the ImageMagick defines
	for _, args := range pngMakers {
		bin, err := exec.LookPath(args[0])
		if err != nil {
			continue
		}
		name := strings.Join(args, " ")
		cmd := exec.Command(bin, args[1:]...)
		cmd.Stdin = bytes.NewReader(svg)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil || !bytes.HasPrefix(out.Bytes(), []byte("\x89PNG")) {
			t.Fatalf("%s: rasterize failed (err=%v, png=%v)", name, err, bytes.HasPrefix(out.Bytes(), []byte("\x89PNG")))
		}
		assertNoMetadataChunks(t, name, out.Bytes())
	}
}
