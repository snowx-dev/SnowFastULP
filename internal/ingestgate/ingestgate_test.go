package ingestgate

import (
	"archive/zip"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

// completeZip writes a two-member zip and returns its size.
func completeZip(t *testing.T, path string) int64 {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for _, name := range []string{"Passwords.txt", "more.txt"} {
		fw, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte("URL: https://x.example\nUSER: u\nPASS: p\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	return fi.Size()
}

func TestZipVerdicts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "full.zip")
	size := completeZip(t, path)
	if got := Check(path, size); got != Complete {
		t.Fatalf("complete zip: got %v", got)
	}
	// Truncated mid-download: the EOCD tail is gone.
	trunc := filepath.Join(dir, "trunc.zip")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trunc, body[:size/2], 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(trunc, size/2); got != Incomplete {
		t.Fatalf("truncated zip: got %v", got)
	}
	// Comment: the EOCD may sit before an equally long comment.
	commented := filepath.Join(dir, "comment.zip")
	if err := os.WriteFile(commented, append(append([]byte{}, body...), []byte("uploader note")...), 0o644); err != nil {
		t.Fatal(err)
	}
	// Fix the EOCD's comment length (last 2 bytes = 13): after the append
	// the EOCD starts at csize-35, so its comment field is at csize-15.
	cs, _ := os.Stat(commented)
	csize := cs.Size()
	f, err := os.OpenFile(commented, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	var cl [2]byte
	binary.LittleEndian.PutUint16(cl[:], 13)
	if _, err := f.WriteAt(cl[:], csize-15); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if got := Check(commented, csize); got != Complete {
		t.Fatalf("commented zip: got %v", got)
	}
	// Zip64 sentinels in the plain EOCD need the locator 20 bytes ahead.
	z64 := filepath.Join(dir, "z64.zip")
	z := append([]byte{}, body...)
	e := len(z) - 22
	binary.LittleEndian.PutUint32(z[e+16:e+20], 0xFFFFFFFF)
	binary.LittleEndian.PutUint32(z[e+12:e+16], 0xFFFFFFFF)
	loc := make([]byte, 20)
	copy(loc, zipLocator64)
	z = append(z[:e], append(loc, z[e:]...)...)
	if err := os.WriteFile(z64, z, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(z64, int64(len(z))); got != Complete {
		t.Fatalf("zip64-sentinel zip: got %v", got)
	}
}

func TestSevenZVerdicts(t *testing.T) {
	dir := t.TempDir()
	orig, err := os.ReadFile(filepath.Join("..", "sflog", "testdata", "7z-encrypted-info.7z"))
	if err != nil {
		t.Skipf("7z fixture unavailable: %v", err)
	}
	full := filepath.Join(dir, "full.7z")
	if err := os.WriteFile(full, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(full, int64(len(orig))); got != Complete {
		t.Fatalf("complete 7z: got %v", got)
	}
	trunc := filepath.Join(dir, "trunc.7z")
	if err := os.WriteFile(trunc, orig[:len(orig)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(trunc, int64(len(orig)/2)); got != Incomplete {
		t.Fatalf("truncated 7z: got %v", got)
	}
	// Corrupt the NextHeaderCRC → no longer a trustworthy end header.
	bad := append([]byte{}, orig...)
	bad[len(bad)-1] ^= 0xFF
	corrupt := filepath.Join(dir, "corrupt.7z")
	if err := os.WriteFile(corrupt, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(corrupt, int64(len(bad))); got != Incomplete {
		t.Fatalf("corrupt 7z next-header CRC: got %v", got)
	}
}

// rar5Part builds a minimal RAR5 volume: signature, a MAIN header, n FILE
// headers with dataSize raw bytes each, then (with end) an ENDARC block.
func rar5Part(withEnd bool, n int) []byte {
	block := func(typ byte, flags byte, extra []byte, data uint64) []byte {
		var dv []byte
		if flags&0x02 != 0 {
			dv = appendVint(nil, data)
		}
		// HEAD_SIZE counts from the type field through the header end
		// (type + flags + optional vints + type-specific area); the walk
		// adds CRC + the vint's own length + the data area on top.
		head := appendVint(nil, uint64(2+len(dv)+len(extra)))
		body := append(append([]byte{}, head...), typ, flags)
		body = append(body, dv...)
		body = append(body, extra...)
		b := make([]byte, 4)
		binary.LittleEndian.PutUint32(b, crc32.ChecksumIEEE(body))
		b = append(b, body...)
		for i := uint64(0); i < data; i++ {
			b = append(b, 'd')
		}
		return b
	}
	out := []byte(rar5sig)
	out = append(out, block(1, 0, nil, 0)...) // MAIN
	for i := 0; i < n; i++ {
		out = append(out, block(2, 0x02, nil, 8)...) // FILE with a data area
	}
	if withEnd {
		out = append(out, block(5, 0, nil, 0)...) // ENDARC
	}
	return out
}

func appendVint(dst []byte, v uint64) []byte {
	var buf [10]byte
	n := 0
	for {
		buf[n] = byte(v & 0x7F)
		v >>= 7
		if v == 0 {
			break
		}
		n++
	}
	for i := n; i >= 0; i-- {
		b := buf[i]
		if i != 0 {
			b |= 0x80
		}
		dst = append(dst, b)
	}
	return dst
}

func TestRar5Verdicts(t *testing.T) {
	dir := t.TempDir()
	full := filepath.Join(dir, "full.rar")
	if err := os.WriteFile(full, rar5Part(true, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(full, int64(len(rar5Part(true, 2)))); got != Complete {
		t.Fatalf("ENDARC rar5: got %v", got)
	}
	// Real-world RAR5 fixture (sflog's own) walks its ENDARC → Complete,
	// and a half-truncated copy of it Incomplete.
	orig, err := os.ReadFile(filepath.Join("..", "sflog", "testdata", "nested-only-passwords.rar"))
	if err != nil {
		t.Skipf("rar fixture unavailable: %v", err)
	}
	real := filepath.Join(dir, "real.rar")
	if err := os.WriteFile(real, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(real, int64(len(orig))); got != Complete {
		t.Fatalf("real rar5 fixture: got %v", got)
	}
	trunc := filepath.Join(dir, "trunc.rar")
	if err := os.WriteFile(trunc, orig[:len(orig)/2], 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(trunc, int64(len(orig)/2)); got != Incomplete {
		t.Fatalf("truncated rar5: got %v", got)
	}
	// Clean end without ENDARC: legitimate for every non-final volume of
	// a multi-volume set (alone or behind a higher volume) — no verdict;
	// real truncation is proven mid-block, where the walk hits EOF.
	last := filepath.Join(dir, "set.part2.rar")
	if err := os.WriteFile(last, rar5Part(false, 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(last, int64(len(rar5Part(false, 1)))); got != Unknown {
		t.Fatalf("clean-end last volume: got %v", got)
	}
	mid := filepath.Join(dir, "set.part1.rar")
	if err := os.WriteFile(mid, rar5Part(false, 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(mid, int64(len(rar5Part(false, 1)))); got != Unknown {
		t.Fatalf("middle volume: got %v", got)
	}
}

func TestZstdVerdicts(t *testing.T) {
	dir := t.TempDir()
	// Degenerate stored frame: FHD 0x20 (single-segment, 1-byte FCS, no
	// checksum), FCS 3, three raw bytes. FCS is the UNCOMPRESSED size, so
	// the exact-fit shape is the only provable-complete one.
	stored := append([]byte(zstdsig+"\x20\x03"), []byte("abc")...)
	p := filepath.Join(dir, "stored.zst")
	if err := os.WriteFile(p, stored, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(p, int64(len(stored))); got != Complete {
		t.Fatalf("stored frame: got %v", got)
	}
	if err := os.WriteFile(p, stored[:len(stored)-1], 0o644); err != nil {
		t.Fatal(err)
	}
	// Truncated by one byte: no longer exact — but not provably truncated
	// either (compression makes complete files smaller than their FCS).
	if got := Check(p, int64(len(stored)-1)); got != Unknown {
		t.Fatalf("near-miss stored frame: got %v", got)
	}
	// FCS-less frame (streaming): no verdict.
	noFCS := append([]byte(zstdsig+"\x00\x10"), []byte("junkjunk")...)
	if err := os.WriteFile(p, noFCS, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(p, int64(len(noFCS))); got != Unknown {
		t.Fatalf("FCS-less frame: got %v", got)
	}
	// Real compressed output (zstd CLI): complete on disk but smaller than
	// its FCS — must stay Unknown, never Incomplete.
	real := filepath.Join(dir, "real.zst")
	if err := os.WriteFile(real, append([]byte(zstdsig+"\x64\xf4\x00"), []byte("compressed!\x02\xfa\x85\x41\xe8")...), 0o644); err != nil {
		t.Fatal(err)
	}
	// FHD 0x64: 2-byte FCS 244+256=500, checksum. File shorter than
	// headEnd+500+4 → no verdict.
	if got := Check(real, int64(5+2+len("compressed!")+4)); got != Unknown {
		t.Fatalf("compressed frame shorter than FCS: got %v", got)
	}
}

func TestInFlightName(t *testing.T) {
	for _, yes := range []string{"/d/x.zip.crdownload", "/d/ULP.TXT.part", "/d/A.part"} {
		if !InFlightName(yes) {
			t.Fatalf("InFlightName(%q) = false", yes)
		}
	}
	for _, no := range []string{"/d/x.zip", "/d/party.rar", "/d/part.txt"} {
		if InFlightName(no) {
			t.Fatalf("InFlightName(%q) = true", no)
		}
	}
}

func TestUnknowns(t *testing.T) {
	dir := t.TempDir()
	// Plain text: no container magic.
	txt := filepath.Join(dir, "d.txt")
	if err := os.WriteFile(txt, []byte("line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(txt, 5); got != Unknown {
		t.Fatalf("txt: got %v", got)
	}
	// Missing file: environment problem, not truncation.
	if got := Check(filepath.Join(dir, "gone.zip"), 10); got != Unknown {
		t.Fatalf("missing: got %v", got)
	}
	// RAR4 (old magic) is out of scope: no verdict.
	rar4 := filepath.Join(dir, "old.rar")
	if err := os.WriteFile(rar4, []byte("Rar!\x1a\x07\x00xxxx"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(rar4, 12); got != Unknown {
		t.Fatalf("rar4: got %v", got)
	}
	// A raw byte-split part carries zip magic but is a SLICE, not a
	// container: no verdict even though its tail holds no EOCD.
	split := filepath.Join(dir, "set.zip.001")
	if err := os.WriteFile(split, []byte("PK\x03\x04truncated-raw-slice-no-eocd"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(split, 32); got != Unknown {
		t.Fatalf("split part: got %v", got)
	}
}
