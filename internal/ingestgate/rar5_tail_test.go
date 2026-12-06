package ingestgate

// RAR5 tail-scan pins (2026-11-30 tail-gate round, run_dc18e0bc0171 item 40).
// The block-walk from offset 8 was replaced by a bounded tail scan: a
// mid-data cut with NO header in the window is no longer provable and rides
// the stability timer — the walk's sharpness there is deliberately gone
// (owner accepted the trade). The pins below carry a `// mechanism pin`
// comment where they hold at base too and lock the new scan's machinery
// instead of a behavior change.

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// vintBytes encodes v as a RAR5 vint the way readVint decodes it (little-
// endian 7-bit groups, continuation bit on every byte but the last). The
// package's other fixture helper appendVint emits byte-reversed groups,
// which only round-trips for single-byte values.
func vintBytes(v uint64) []byte {
	var groups [10]byte
	n := 0
	for {
		groups[n] = byte(v & 0x7F)
		v >>= 7
		if v == 0 {
			break
		}
		n++
	}
	out := make([]byte, 0, n+1)
	for i := 0; i <= n; i++ {
		b := groups[i]
		if i < n {
			b |= 0x80
		}
		out = append(out, b)
	}
	return out
}

// rar5ChainBlob builds a RAR5 volume: signature, MAIN, n FILE blocks each
// declaring a dataSize-byte data area, then (withEnd) ENDARC. Data areas
// are left as holes: the caller Truncates to place them (sparse fixture).
// Returns the byte layout as (chunks to write at absolute offsets) via the
// returned slice of (offset, bytes) plus the final file size.
type rar5Blob struct {
	off  int64
	data []byte
}

func rar5ChainBlob(n int, dataSize uint64, withEnd bool, endArea []byte) ([]rar5Blob, int64) {
	var out []rar5Blob
	block := func(typ byte, flags byte, extra []byte, data uint64) (int64, []byte) {
		var dv []byte
		if flags&0x02 != 0 {
			dv = vintBytes(data)
		}
		head := vintBytes(uint64(2 + len(dv) + len(extra)))
		body := append(append([]byte{}, head...), typ, flags)
		body = append(body, dv...)
		body = append(body, extra...)
		b := make([]byte, 4)
		binary.LittleEndian.PutUint32(b, crc32.ChecksumIEEE(body))
		b = append(b, body...)
		return int64(len(b)) + int64(data), b
	}
	off := int64(0)
	out = append(out, rar5Blob{0, []byte(rar5sig)})
	off += int64(len(rar5sig))
	sz, b := block(1, 0, nil, 0) // MAIN
	out = append(out, rar5Blob{off, b})
	off += sz
	// n FILE blocks at stride blkLen (each header once; the data areas are
	// holes the final Truncate places).
	blkLen, b := block(2, 0x02, nil, dataSize)
	for i := 0; i < n; i++ {
		out = append(out, rar5Blob{off + blkLen*int64(i), b})
	}
	off += blkLen * int64(n)
	if withEnd {
		_, eb := block(5, 0, endArea, 0)
		out = append(out, rar5Blob{off, eb})
		off += int64(len(eb))
	}
	return out, off
}

func writeSparse(t *testing.T, path string, blobs []rar5Blob, size int64) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, bl := range blobs {
		if _, err := f.WriteAt(bl.data, bl.off); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
}

// A download cut mid-data with the cut block's header MORE than one tail
// window behind EOF: no header in-window → no proof → Unknown (rides the
// stability timer). At base the walk proved Incomplete — this is the
// deliberately traded sharpness (RED at base: walk returned Incomplete).
func TestRar5TailMidDataCutBeyondWindow(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "far.rar")
	// One FILE block declaring 5 MB, cut 100 bytes before its declared end:
	// the header sits ~1.2 MB before the 4 MB window's leading edge — the
	// window holds only data bytes, no proof in reach.
	blobs, full := rar5ChainBlob(1, 5<<20, false, nil)
	// Cut 100 bytes before the block's declared end: the header sits ~1.2 MB
	// before the 4 MB window's leading edge, the window holds only data
	// bytes — no proof in reach.
	const cutFromEnd = 100
	size := full - cutFromEnd
	writeSparse(t, p, blobs, size)
	if got := Check(p, size); got != Unknown {
		t.Fatalf("mid-data cut beyond the window: got %v, want Unknown (stability path)", got)
	}
}

// A far-apart chain of ~1.5M block headers spanning 3 GB (an 11 GB-range
// archive's shape) still gates in under a second: the scan reads one tail
// window, not one seek per block. RED at base: the walk paid a ReadAt per
// header and cleared a second.
func TestRar5TailScanBigFixtureUnder1s(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "big.rar")
	// ~1.5M FILE headers × 2 KB data ≈ 3 GB, ENDARC at EOF.
	const n = 1_500_000
	blobs, size := rar5ChainBlob(n, 2048, true, nil)
	writeSparse(t, p, blobs, size)
	start := time.Now()
	got := Check(p, size)
	wall := time.Since(start)
	if got != Complete {
		t.Fatalf("3GB chain with ENDARC: got %v, want Complete (wall %v)", got, wall)
	}
	if wall > time.Second {
		t.Fatalf("3GB chain gated in %v, want < 1s", wall)
	}
	// Second probe: the verdict memo must not re-scan.
	start = time.Now()
	if got := Check(p, size); got != Complete {
		t.Fatalf("memoized re-probe: got %v", got)
	}
	if wall := time.Since(start); wall > 100*time.Millisecond {
		t.Fatalf("memoized re-probe took %v — did the memo miss?", wall)
	}
}

// ENDARC not-final through the tail scan: its own flags vint carries 0x0001
// (rardecode endArc5NotLast) — the volume is complete, the set continues.
// Mechanism pin (the walk already returned Unknown here).
func TestRar5TailEndarcNotFinal(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "part1.rar")
	blobs, size := rar5ChainBlob(1, 8, true, []byte{0x01})
	writeSparse(t, p, blobs, size)
	if got := Check(p, size); got != Unknown {
		t.Fatalf("not-final ENDARC via tail scan: got %v, want Unknown", got)
	}
	// Same volume, final volume (clear flags area) → Complete.
	p2 := filepath.Join(dir, "part4.rar")
	blobs, size = rar5ChainBlob(1, 8, true, []byte{0x00})
	writeSparse(t, p2, blobs, size)
	if got := Check(p2, size); got != Complete {
		t.Fatalf("final ENDARC via tail scan: got %v, want Complete", got)
	}
}

// A header straddling the 4 MB window's leading edge (its start lies 8 bytes
// before it) hides the only truncation proof from the first pass; the scan
// grows the window ONCE (16 MB) and proves Incomplete. Mechanism pin (the
// walk proved the same Incomplete without any window).
func TestRar5TailStraddleGrowsWindow(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "straddle.rar")
	blobs, full := rar5ChainBlob(1, 5<<20, false, nil)
	// full = 26 + 5 MB (chain end == declared block end). Cut at edge+8:
	// size = 4 MB + 23 puts the header start 8 bytes before the window's
	// leading edge; the declared data then runs 100 bytes past EOF.
	blobs, _ = rar5ChainBlob(1, (5<<20)+100, false, nil)
	size := int64(4<<20) + 23
	writeSparse(t, p, blobs, size)
	if got := Check(p, size); got != Incomplete {
		t.Fatalf("straddling header, declared overrun: got %v, want Incomplete (full was %d)", got, full)
	}
}

// The verdict memo: a second Check on an unchanged file must not re-probe.
// Mechanism pin — the counter exists only with the new scan.
func TestRar5TailMemoNoSecondProbe(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "memo.rar")
	blobs, size := rar5ChainBlob(1, 8, true, []byte{0x00})
	writeSparse(t, p, blobs, size)
	before := probes.Load()
	if got := Check(p, size); got != Complete {
		t.Fatalf("first probe: got %v", got)
	}
	if got := Check(p, size); got != Complete {
		t.Fatalf("second probe: got %v", got)
	}
	if probes.Load() != before+1 {
		t.Fatalf("probes = %d, want %d — the memo re-probed an unchanged file", probes.Load(), before+1)
	}
}

// rar5 service records (quickopen/recovery) carry compressed copies of the
// archive's own headers. A copy is byte-identical to its real header, so it
// CRC-verifies anywhere it sits — but it never lies on the chain, and must
// never prove a false truncation. Hands-on finding on the owner's real
// 275 MB / 314 MB archives (2026-11-30): the pre-chain scan false-returned
// Incomplete on both.
func TestRar5TailServiceDataHeaderCopies(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "quickopen.rar")
	// MAIN + one FILE block declaring ~4 MB of data (present), then a
	// SERVICE block whose data area holds an exact copy of the FILE
	// header, then ENDARC.
	blobs, off := rar5ChainBlob(1, (4<<20)+100, false, nil)
	fileHdr := append([]byte{}, blobs[len(blobs)-1].data...)
	mkHdr := func(typ byte, flags byte, declared uint64) []byte {
		body := append(vintBytes(uint64(2+len(vintBytes(declared)))), typ, flags)
		body = append(body, vintBytes(declared)...)
		b := make([]byte, 4)
		binary.LittleEndian.PutUint32(b, crc32.ChecksumIEEE(body))
		return append(b, body...)
	}
	svc := append(mkHdr(3, 0x02, uint64(len(fileHdr))), fileHdr...) // SERVICE, data = the copy
	end := mkHdr(5, 0, 0)                                           // ENDARC
	blobs = append(blobs, rar5Blob{off, svc}, rar5Blob{off + int64(len(svc)), end})
	size := off + int64(len(svc)+len(end))
	writeSparse(t, p, blobs, size)
	if got := Check(p, size); got != Complete {
		t.Fatalf("service-data header copy: got %v, want Complete", got)
	}
}
