package ingestgate

// Audit pins (2026-12-01 8h post-QA audit, run_cb2102615309 item 46; both
// reproduced at base 8ded2e0 by the Scrutizer probes, promoted here).

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

// mkAuditHdr builds one CRC-verified RAR5 block header: CRC32 | HEAD_SIZE
// vint | TYPE | FLAGS | [DataSize vint].
func mkAuditHdr(typ byte, flags byte, declared uint64) []byte {
	body := append(vintBytes(uint64(2+len(vintBytes(declared)))), typ, flags)
	body = append(body, vintBytes(declared)...)
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, crc32.ChecksumIEEE(body))
	return append(b, body...)
}

// A healthy NON-FINAL volume whose last data block holds an embedded
// byte-copy of a header that declares a dataSize overrunning EOF from the
// copy's position. The real chain ends clean at EOF. RED at base: the copy
// sits nearer EOF than the real headers, so its unanchored (step-1) overrun
// returned decisive Incomplete, memoized per (path,size,mtime) — the part
// never re-probed and the whole set held pendingStructure forever.
func TestAuditNonFinalVolumeCopyOverrun(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "part5.rar")

	// Real chain: sig + MAIN + FILE declaring 2 MiB of data (present; the
	// chain ends clean at EOF — healthy non-final volume).
	var f []byte
	f = append(f, rar5sig...)
	f = append(f, mkAuditHdr(1, 0, 0)...)        // MAIN
	f = append(f, mkAuditHdr(2, 0x02, 2<<20)...) // FILE, data = 2 MiB
	const dataLen = 2 << 20
	data := make([]byte, dataLen)
	// Embed the header copy near the end of the data area: from its
	// position, its declared 2 MiB overrun EOF.
	copy(data[dataLen-4096:], mkAuditHdr(2, 0x02, 2<<20))
	f = append(f, data...)
	size := int64(len(f))

	if err := os.WriteFile(p, f, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(p, size); got == Incomplete {
		t.Fatalf("healthy non-final volume with an embedded header copy scored Incomplete (false truncation; want Unknown)")
	}
}

// Control for the copy-overrun demotion: a COMPLETE archive whose in-window
// ENDARC wins the nearest-EOF race over the same embedded copy. A genuine
// ENDARC at EOF must still return Complete.
func TestAuditCompleteEndarcBeatsCopy(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "full.rar")
	var f []byte
	f = append(f, rar5sig...)
	f = append(f, mkAuditHdr(1, 0, 0)...)
	f = append(f, mkAuditHdr(2, 0x02, 2<<20)...)
	data := make([]byte, 2<<20)
	copy(data[len(data)-4096:], mkAuditHdr(2, 0x02, 2<<20))
	f = append(f, data...)
	f = append(f, mkAuditHdr(5, 0, 0)...) // ENDARC at EOF
	size := int64(len(f))
	if err := os.WriteFile(p, f, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Check(p, size); got != Complete {
		t.Fatalf("complete archive with embedded copy: got %v, want Complete", got)
	}
}

// A TRUNCATED volume whose proof header starts 30 bytes before the 4 MiB
// window's leading edge (straddling, per rar5Straddles) while the window
// ALSO holds a CRC-verified header copy whose chain dies. RED at base: the
// all-dead early return (decisive Unknown) suppressed the straddle growth
// that would put the real header in-window — the truncated download rode
// the stability timer and would be ingested as a half-container.
func TestAuditAllDeadSkipsStraddleGrowth(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cut.rar")

	mainHdr := mkAuditHdr(1, 0, 0)
	prefix := int64(len(rar5sig) + len(mainHdr) + 16)
	// L(D) = 4+len(vint(2+4))+2+4 = 11 for a 4-byte-vint D; want L+D = 4 MiB+70.
	declared := uint64(1<<20)*4 + 130 - 11
	fileHdr := mkAuditHdr(2, 0x02, declared)
	if len(fileHdr) != 11 {
		t.Fatalf("fixture assumption: fileHdr len=%d", len(fileHdr))
	}
	var f []byte
	f = append(f, rar5sig...)
	f = append(f, mainHdr...)
	f = append(f, make([]byte, 16)...)
	f = append(f, fileHdr...)
	// In-window dying copy 1024 bytes into the data area: a small header
	// declaring 100 B of data, then zeros (its chain step dies in them).
	cp := mkAuditHdr(2, 0x02, 100)
	f = append(f, make([]byte, 1024)...)
	f = append(f, cp...)
	// Data total = declared-100 (cut 100 B before the block's declared end).
	dataSoFar := 1024 + len(cp)
	f = append(f, make([]byte, int(declared)-100-dataSoFar)...)
	size := int64(len(f))

	if err := os.WriteFile(p, f, 0o644); err != nil {
		t.Fatal(err)
	}
	posH := prefix
	edge := size - rar5WindowFirst
	t.Logf("posH=%d edge=%d posH-edge=%d size=%d declared=%d", posH, edge, posH-edge, size, declared)
	if d := posH - edge; d < -64 || d >= 0 {
		t.Fatalf("fixture misplaced: header not straddling (delta %d)", d)
	}
	if got := Check(p, size); got == Unknown {
		t.Fatalf("truncated volume with straddling proof header + dying in-window copy returned Unknown (stability path would ingest a half-container); want Incomplete")
	}
}
