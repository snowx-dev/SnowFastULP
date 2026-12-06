package ingestgate

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

// rar5EndarcArea builds rar5Part(true, 1)'s shape but with an ENDARC that
// declares a len(extra)-byte type-specific area (its flags vint first, clear
// = final volume).
func rar5EndarcArea(extraLen int) []byte {
	block := func(typ byte, flags byte, extra []byte, data uint64) []byte {
		var dv []byte
		if flags&0x02 != 0 {
			dv = appendVint(nil, data)
		}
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
	out = append(out, block(1, 0, nil, 0)...)    // MAIN
	out = append(out, block(2, 0x02, nil, 8)...) // FILE with a data area
	area := make([]byte, extraLen)               // ENDARC area: flags vint (clear) + padding
	area[0] = 0x00
	out = append(out, block(5, 0, area, 0)...) // ENDARC
	return out
}

// Item 4 (2026-11-30 owner): a download cut INSIDE the ENDARC block's own
// bytes is not Complete — the full block must be in-file first.
func TestRar5EndarcTruncation(t *testing.T) {
	dir := t.TempDir()
	full := rar5EndarcArea(16)
	p := filepath.Join(dir, "full.rar")
	if err := os.WriteFile(p, full, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(p, int64(len(full))); got != Complete {
		t.Fatalf("complete ENDARC-with-area: got %v", got)
	}
	// Truncated inside the ENDARC's declared area (header common part still
	// parses from the tail): must NOT verdict Complete.
	cut := full[:len(full)-8]
	if err := os.WriteFile(p, cut, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(p, int64(len(cut))); got != Incomplete {
		t.Fatalf("truncated inside ENDARC area: got %v, want Incomplete", got)
	}
}
