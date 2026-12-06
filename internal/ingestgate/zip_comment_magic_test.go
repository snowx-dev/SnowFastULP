package ingestgate

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// Item 4 (2026-11-30 owner): a comment that CONTAINS the EOCD signature must
// not force Incomplete on a valid file — the backward scan must accept the
// record whose comment length reaches EOF exactly — while a truncated file
// with the magic in its tail still proves Incomplete.
func TestZipCommentWithEOCDMagic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "comment-magic.zip")
	size := completeZip(t, path)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Valid file whose comment carries the EOCD magic itself. The comment
	// must be >= 22 bytes: only then does the magic fall inside the
	// backward scan's window (len(buf)-22) and mask the true EOCD.
	comment := []byte("PK\x05\x06 magic inside a long uploader comment note")
	full := append(append([]byte{}, body...), comment...)
	if err := os.WriteFile(path, full, 0o644); err != nil {
		t.Fatal(err)
	}
	cs := int64(len(full))
	f, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	var cl [2]byte
	binary.LittleEndian.PutUint16(cl[:], uint16(len(comment)))
	// The EOCD now sits at cs-22-len(comment); its comment-length field is
	// its last two bytes.
	if _, err := f.WriteAt(cl[:], cs-int64(len(comment))-2); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if got := Check(path, cs); got != Complete {
		t.Fatalf("comment containing EOCD magic: got %v, want Complete", got)
	}

	// Truncated file with the magic in its tail: still Incomplete.
	trunc := filepath.Join(dir, "trunc-magic.zip")
	tail := append(append([]byte{}, body[:size/2]...), []byte("PK\x05\x06ZZ")...)
	if err := os.WriteFile(trunc, tail, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(trunc, int64(len(tail))); got != Incomplete {
		t.Fatalf("truncated tail with EOCD magic: got %v, want Incomplete", got)
	}
}
