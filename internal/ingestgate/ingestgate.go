// Package ingestgate is the -monitor ready-check's structural-completeness
// layer: for the container formats downloads actually arrive in (zip, 7z,
// RAR5, zstd) it returns a cheap verdict — tail bytes and header CRCs only,
// never a decode — so a PAUSED mid-download file (perfectly still, the size
// stability window cannot tell it from "finished") is never ingested as a
// half-container. Verdicts:
//
//	Complete   — structurally done: ready to ingest, no stability wait needed
//	Incomplete — truncated container: not ready this poll, silently (the same
//	             not-ready path as a growing file — no FAILED row, no history
//	             record, and -del never touches it)
//	Unknown    — no structural opinion: not a known container (magic or name
//	             maps nowhere), a truncated tail is unprovable (e.g. zstd
//	             frames without a Frame_Content_Size), or a multi-volume
//	             member whose ENDARC legitimately lives in another volume.
//	             Falls through to the stability timer + growth veto, unchanged.
package ingestgate

import (
	"encoding/binary"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// Verdict is the structural-completeness opinion about one file.
type Verdict uint8

const (
	Unknown Verdict = iota
	Complete
	Incomplete
)

const (
	zipEOCDsig   = "PK\x05\x06"
	zipLocator64 = "PK\x06\x07"
	sevenZsig    = "\x37\x7A\xBC\xAF\x27\x1C"
	rar5sig      = "Rar!\x1A\x07\x01\x00"
	zstdsig      = "\x28\xB5\x2F\xFD"
)

// Check opens path and returns its structural verdict. size is the stat's
// file size (the value the ready-check is already holding); an I/O error
// degrades to Unknown — an unreadable file is an environment problem, not
// proof of truncation.
//
// Container verdicts are memoized per (path, size, mtime): a re-poll of an
// unchanged file never re-probes (2026-11-30 tail-gate round). The map is
// bounded; on overflow it is dropped wholesale (the next poll re-probes —
// bounded memory wins over clever eviction). Keying on size+mtime covers
// every change a monitor can re-gate on; entries for files that left the
// watch tree age out through the same bound.
func Check(path string, size int64) Verdict {
	f, err := os.Open(path)
	if err != nil {
		return Unknown
	}
	defer f.Close()
	var magic [8]byte
	n, rerr := f.ReadAt(magic[:], 0)
	if rerr != nil && rerr != io.EOF {
		return Unknown
	}
	// A raw byte-split part (.zip.001 / .zip.part.00) carries the head
	// container's magic but is one raw SLICE of a container, not one: its
	// tail is never an EOCD/end header. No verdict, ever.
	if sflog.IsSplitPart(path) {
		return Unknown
	}
	var kind uint8 // 0 = no container, then the switch's formats
	switch {
	case n >= 8 && string(magic[:8]) == rar5sig:
		kind = 1
	case n >= 6 && string(magic[:6]) == sevenZsig:
		kind = 2
	case n >= 4 && string(magic[:4]) == zstdsig:
		kind = 3
	case n >= 4 && (string(magic[:4]) == "PK\x03\x04" ||
		string(magic[:4]) == zipEOCDsig || // empty zip: EOCD only
		string(magic[:4]) == "PK\x07\x08"):
		kind = 4
	}
	if kind == 0 {
		return Unknown
	}
	if fi, serr := f.Stat(); serr == nil {
		key := memoKey{path, size, fi.ModTime().UnixNano()}
		if v, ok := memoGet(key); ok {
			return v
		}
		probes.Add(1)
		v := kindVerdict(f, size, kind)
		memoPut(key, v)
		return v
	}
	return kindVerdict(f, size, kind)
}

func kindVerdict(f *os.File, size int64, kind uint8) Verdict {
	switch kind {
	case 1:
		return rar5Check(f, size)
	case 2:
		return sevenZCheck(f, size)
	case 3:
		return zstdCheck(f, size)
	default:
		return zipCheck(f, size)
	}
}

// memoKey identifies one probed file state: path + the ready-check's size +
// the open handle's mtime.
type memoKey struct {
	path  string
	size  int64
	mtime int64
}

const memoCap = 4096

var (
	memoMu sync.Mutex
	memo   = make(map[memoKey]Verdict, 64)
	probes atomic.Int64 // test hook: actual container scans since process start
)

func memoGet(k memoKey) (Verdict, bool) {
	memoMu.Lock()
	defer memoMu.Unlock()
	v, ok := memo[k]
	return v, ok
}

func memoPut(k memoKey, v Verdict) {
	memoMu.Lock()
	defer memoMu.Unlock()
	if len(memo) >= memoCap {
		memo = make(map[memoKey]Verdict, 64)
	}
	memo[k] = v
}

// InFlightName reports whether path carries a downloader's in-progress
// spelling (Chrome .crdownload, Firefox .part). The owner's hands-on check
// (2026-11-30) found Telegram writing plain final names — this overrides the
// other verdicts as belt-and-braces for downloaders that do use one.
func InFlightName(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return strings.HasSuffix(base, ".crdownload") || strings.HasSuffix(base, ".part")
}

// zipCheck searches the last 64KB+22 for a plausible EOCD: the backward
// scan accepts the last-plausible record whose comment length reaches EOF
// EXACTLY (zip spec ordering — a magic INSIDE a real comment must not mask
// the true EOCD), and the central-directory offset+size must point inside
// the file, before the EOCD. Zip64 sentinels (0xFFFFFFFF) fall back to the
// locator signature 20 bytes ahead. No acceptable EOCD at the tail =
// truncated download.
func zipCheck(f *os.File, size int64) Verdict {
	if size < 22 {
		return Incomplete
	}
	tailLen := size
	const maxTail = 65536 + 22
	if tailLen > maxTail {
		tailLen = maxTail
	}
	buf := make([]byte, tailLen)
	if _, err := f.ReadAt(buf, size-tailLen); err != nil && err != io.EOF {
		return Unknown
	}
	idx := -1
	for i := len(buf) - 22; i >= 0; i-- {
		if string(buf[i:i+4]) != zipEOCDsig {
			continue
		}
		// The EOCD's own comment length must reach EOF exactly; a
		// record failing that is a magic inside a comment (or junk),
		// never the archive's end.
		if int64(len(buf))-int64(i)-22 == int64(binary.LittleEndian.Uint16(buf[i+20:i+22])) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return Incomplete
	}
	cdOff := int64(binary.LittleEndian.Uint32(buf[idx+16 : idx+20]))
	cdSize := int64(binary.LittleEndian.Uint32(buf[idx+12 : idx+16]))
	eocdAbs := size - int64(len(buf)) + int64(idx)
	if cdOff == 0xFFFFFFFF || cdSize == 0xFFFFFFFF {
		// Zip64: the plain EOCD holds sentinels; the 20-byte locator
		// must sit immediately before it. A truncated download cannot
		// have an EOCD at all, so signature presence is enough here.
		if idx < 20 || string(buf[idx-20:idx-16]) != zipLocator64 {
			return Incomplete
		}
		return Complete
	}
	if cdOff < 0 || cdSize < 0 || cdOff+cdSize > eocdAbs {
		return Incomplete
	}
	return Complete
}

// sevenZCheck validates the 32-byte start header: its CRC must verify, and
// SignatureHeaderOffset+NextHeaderSize must land inside the file with
// NextHeaderCRC verifying over the bytes actually read. Truncated → no
// valid end header → Incomplete.
func sevenZCheck(f *os.File, size int64) Verdict {
	if size < 32 {
		return Incomplete
	}
	var start [20]byte // NextHeaderOffset(8) NextHeaderSize(8) NextHeaderCRC(4)
	if _, err := f.ReadAt(start[:], 12); err != nil {
		return Unknown
	}
	var crc [4]byte
	if _, err := f.ReadAt(crc[:], 8); err != nil {
		return Unknown
	}
	if binary.LittleEndian.Uint32(crc[:]) != crc32.ChecksumIEEE(start[:]) {
		return Incomplete
	}
	nhOff := int64(binary.LittleEndian.Uint64(start[0:8]))
	nhSize := int64(binary.LittleEndian.Uint64(start[8:16]))
	nhCRC := binary.LittleEndian.Uint32(start[16:20])
	if nhOff < 0 || nhSize < 0 || nhOff > size || nhSize > size || 32+nhOff+nhSize > size {
		return Incomplete
	}
	buf := make([]byte, nhSize)
	if _, err := f.ReadAt(buf, 32+nhOff); err != nil {
		return Incomplete
	}
	if crc32.ChecksumIEEE(buf) != nhCRC {
		return Incomplete
	}
	return Complete
}

// rar5Check is a bounded tail scan, not a walk (2026-11-30 owner round: the
// block-by-block walk from offset 8 turned every 11 GB archive into ~70 GB
// of per-header seeks before any history/hash decision — a 10-minute silent
// hold across the whole candidate set). Only the last rar5WindowFirst bytes
// are read; if a CRC-verified header straddles the window's leading edge,
// the window grows ONCE (rar5WindowGrown). Verdicts:
//
//	Complete   — a CRC-verifying ENDARC whose block end lands exactly at EOF
//	             and whose own flags vint does not carry 0x0001 (not-final
//	             volume → Unknown, the set continues — preserved from the walk).
//	Incomplete — proven truncation: a CRC-verified header (fully in-window)
//	             whose declared block runs past EOF, or — anchored on the
//	             last verified header — a trailing header that is cut
//	             mid-header or declares an overrun. A cut mid-DATA with no
//	             header in-window is NOT provable and rides the stability
//	             path (the walk's sharpness is deliberately gone there; the
//	             owner accepted the trade).
//	Unknown    — everything else: clean end without ENDARC (non-final
//	             volume), no verified header in-window, or a parse anomaly.
//	             Falls through to the stability timer + growth veto.
//
// Residual false-positive stance: a verdict requires a CRC32 match over the
// declared header bytes (~2^-32 per offset scanned), type/flags/vint sanity,
// and — for Complete — the block landing exactly at EOF. A valid ENDARC
// shape inside packed data is effectively impossible; the worst case is one
// wrong Incomplete on an exotic-but-valid archive, which only defers it to
// the stability timer (never a permanent skip). Scan work is bounded: junk
// candidates are rejected before CRC (type 1..5, HEAD_SIZE ≤ 64 KB), so the
// window scan is O(window) byte ops with no per-block seeks.
func rar5Check(f *os.File, size int64) Verdict {
	if size < 8 {
		return Incomplete
	}
	winLen := int64(rar5WindowFirst)
	for {
		v, decisive := rar5TailScan(f, size, winLen)
		if decisive {
			return v
		}
		if winLen >= rar5WindowGrown || !rar5Straddles(f, size, winLen) {
			// No verdict in-window: mid-data cuts without an in-window
			// header ride the stability timer (pre-gate behavior).
			return Unknown
		}
		winLen = rar5WindowGrown
	}
}

const (
	rar5WindowFirst = 4 << 20
	rar5WindowGrown = 16 << 20
	// A real RAR5 header is at most a few KB (extra areas included); junk
	// "headers" declaring more are rejected before any CRC work.
	rar5MaxHeadSize = 64 << 10
	// Strip searched for a header straddling the window's leading edge: a
	// real block header starts within ~64 bytes of it (its own body ≤ 128).
	rar5StraddleBefore = 64
	rar5StraddleAfter  = 64
	// HEAD_SIZE cap for CRC-verifying a scan candidate: bounds the scan's
	// CRC work over packed-data junk (rar5MaxHeadSize stays the parse cap).
	rar5CrcVerifyCap = 4 << 10
)

// rar5BlockHead is one parsed block header's common part, at buf[r]:
// CRC32(4) | HEAD_SIZE vint | TYPE | FLAGS | [ExtraAreaSize] [DataSize].
type rar5BlockHead struct {
	headSize uint64
	vintLen  int
	typ      byte
	flags    byte
	dataSize uint64
	pos      int // index just past the common part
}

const (
	headOK      = iota
	headBroken  // vint failed to parse (or junk shape): never truncation proof
	headShortOK // vint parsed but EOF cut the header before TYPE/FLAGS
)

// rar5ParseHead parses the common part of a header whose CRC field starts
// at buf[r]. Returns headOK (all fields parsed), headShortOK (the HEAD_SIZE
// vint parsed but the bytes run out before TYPE/FLAGS — truncation proof
// only with an anchor on the preceding block), or headBroken.
func rar5ParseHead(buf []byte, r int) (h rar5BlockHead, st int) {
	pos := r + 4
	hs, ok := readVint(buf, &pos)
	if !ok {
		return h, headBroken
	}
	h.headSize, h.vintLen = hs, pos-r-4
	if h.headSize < 2 || h.headSize > rar5MaxHeadSize {
		return h, headBroken
	}
	if pos+2 > len(buf) {
		return h, headShortOK
	}
	h.typ, h.flags = buf[pos], buf[pos+1]
	pos += 2
	if h.typ < 1 || h.typ > 5 {
		// No real RAR5 writer emits types outside 1..5.
		return h, headBroken
	}
	if h.flags&0x01 != 0 {
		if _, ok := readVint(buf, &pos); !ok {
			return h, headBroken
		}
	}
	if h.flags&0x02 != 0 {
		var ok bool
		h.dataSize, ok = readVint(buf, &pos)
		if !ok {
			return h, headBroken
		}
	}
	if int64(h.headSize) < int64(pos-r-4-h.vintLen) {
		// The parsed common header must fit inside HEAD_SIZE; less means
		// this is a shape the scan does not understand.
		return h, headBroken
	}
	h.pos = pos
	return h, headOK
}

// rar5TailScan reads the last winLen bytes and decides what it can. decisive
// reports whether v is a final verdict (Unknown with the not-final ENDARC
// bit counts as decisive); false means the caller may grow the window.
//
// The scan first finds CRC-verified header candidates, then follows the REAL
// chain from the candidate nearest EOF (block-end arithmetic, rardecode's
// readBlockHeader) to EOF, CRC-verifying at every chain position; a chain
// that dies before EOF is discarded and the next candidate tried. Only a
// chain that reaches EOF can produce a verdict: rar5 service records
// (quickopen/recovery) and stored member content can hold byte-identical
// copies of real headers — a copy CRC-verifies but its chain dies in the
// bytes after it, so it can never prove a false overrun the way the walk's
// per-block arithmetic never saw one. Its own position can still make it
// LOOK like an overrun: an unanchored candidate whose declared data passes
// EOF is provisional (skipped as a chain start, decisive only when no chain
// reaches EOF).
func rar5TailScan(f *os.File, size int64, winLen int64) (Verdict, bool) {
	if winLen > size {
		winLen = size
	}
	buf := make([]byte, winLen)
	if _, err := f.ReadAt(buf, size-winLen); err != nil && err != io.EOF {
		return Unknown, true // unreadable tail is an environment problem
	}
	abs0 := size - winLen
	// Collect every CRC-verified header in the window. Verdicts come only
	// from a chain that walks cleanly to EOF, so copies and junk first:
	// rar5 service records (quickopen/recovery) and STORED member content
	// can hold byte-identical copies of real headers (hands-on: the
	// owner's 2.7 GB "Logs_29 October" archive embeds one inside its last
	// data block) — a copy CRC-verifies but its chain dies in the bytes
	// after it, so only the real chain can reach EOF.
	var starts []int
	var overrun []bool // parallel to starts: candidate's own declared data overruns EOF
	for i := 0; i+6 <= len(buf); i++ {
		// Inline prefilter (hot loop, up to 4M offsets on a full window):
		// a 1-byte HEAD_SIZE vint with a type in 1..5 is the only shape
		// worth a full parse; everything else keeps scanning.
		if b0 := buf[i+4]; b0 < 0x80 {
			if b0 < 2 {
				continue
			}
			if t := buf[i+5]; t < 1 || t > 5 {
				continue
			}
		}
		h, st := rar5ParseHead(buf, i)
		if st != headOK {
			continue
		}
		hdrEnd := i + 4 + h.vintLen + int(h.headSize)
		if hdrEnd > len(buf) {
			continue // header not fully in-window: CRC unverifiable here
		}
		// crcVerifyCap: candidates declaring more than this are not
		// CRC-verified (junk CRC work in packed data is the scan's only
		// measurable cost). A real RAR5 header is KB-scale; an exotic
		// larger one simply gets no verdict here.
		if h.headSize > rar5CrcVerifyCap {
			continue
		}
		if binary.LittleEndian.Uint32(buf[i:i+4]) == crc32.ChecksumIEEE(buf[i+4:hdrEnd]) {
			starts = append(starts, i)
			// An UNANCHORED (step-1) overrun — the candidate's own
			// declared data running past EOF — is provisional, never
			// proof on its own: a service-record or stored copy near
			// EOF overruns by position alone (audit HIGH, 2026-12-01).
			// Such a candidate is skipped as a chain start below; it
			// proves Incomplete only if no candidate chain reaches EOF.
			overrun = append(overrun, h.typ != 4 &&
				abs0+int64(hdrEnd)+int64(h.dataSize) > size)
		}
	}
	if len(starts) == 0 {
		return Unknown, false // no verified header in-window
	}
	// Try chains from the candidate nearest EOF backward (the verdicts all
	// live at the tail); a chain that dies before EOF is not trustworthy.
	const maxChainStarts = 64
	anyOverrun := false
	for k := len(starts) - 1; k >= 0 && len(starts)-k <= maxChainStarts; k-- {
		if overrun[k] {
			anyOverrun = true // provisional: give the next chain the verdict
			continue
		}
		switch v, dead := rar5ChainWalk(buf, abs0, size, starts[k]); {
		case dead:
			continue
		default:
			return v, true
		}
	}
	if anyOverrun {
		// No chain reached EOF and some candidate overran unanchored:
		// with the real chain excluded, the cut is inside that block's
		// data area — decisive Incomplete (anchored overruns have
		// already been tried above).
		return Incomplete, true
	}
	// Every candidate chain died: the tail is copies/junk the scan cannot
	// chain through — no verdict from here. Growth must still run: the
	// real chain's header may start in the straddle band before the
	// window's leading edge, and the grown window both reveals it and
	// lets its chain reach EOF (rar5Check terminates the growth: one
	// step, then winLen >= rar5WindowGrown returns Unknown).
	return Unknown, false
}

// rar5ChainWalk follows one header chain from start toward EOF. dead reports
// a chain that died before reaching EOF (parse anomaly / CRC mismatch) — no
// verdict may come from it.
func rar5ChainWalk(buf []byte, abs0, size int64, start int) (Verdict, bool) {
	for off := start; ; {
		h, st := rar5ParseHead(buf, off)
		hdrEnd := off + 4 + h.vintLen + int(h.headSize)
		if st == headShortOK {
			// Anchored on the chain: EOF cut the next header mid-way.
			return Incomplete, false
		}
		if st != headOK {
			return Unknown, true // chain died: never truncation proof
		}
		if hdrEnd > len(buf) {
			// Anchored on the chain: the declared header runs past EOF.
			return Incomplete, false
		}
		if h.headSize > rar5CrcVerifyCap ||
			binary.LittleEndian.Uint32(buf[off:off+4]) != crc32.ChecksumIEEE(buf[off+4:hdrEnd]) {
			// A chain step whose CRC does not verify: not a trustworthy
			// chain (the walk returned Unknown here too).
			return Unknown, true
		}
		absEnd := abs0 + int64(hdrEnd) + int64(h.dataSize)
		if h.typ == 4 {
			// Walk parity: the headers after an ENCRYPTION block are
			// opaque — they must never be parsed into a (false)
			// truncation proof.
			return Unknown, false
		}
		if absEnd > size {
			// A real chain block whose declared sizes run past EOF: the
			// cut is inside its data area — sharp truncation proof.
			return Incomplete, false
		}
		if h.typ == 5 && absEnd == size {
			// ENDARC at EOF. Its own flags vint opens the type-specific
			// area: bit 0x0001 marks a NOT-final volume (rardecode's
			// endArc5NotLast) — the archive continues in the next one.
			// Absent, clear, or unparseable → final volume → done.
			if h.pos < hdrEnd {
				if ef, ok := readVint(buf, &h.pos); ok && h.pos <= hdrEnd && ef&0x0001 != 0 {
					return Unknown, false // member complete, set continues
				}
			}
			return Complete, false
		}
		if absEnd == size {
			// Clean end at a block boundary, no ENDARC: legitimate for
			// every non-final volume of a multi-volume set — no verdict.
			return Unknown, false
		}
		off = hdrEnd + int(h.dataSize)
	}
}

// rar5Straddles reports whether a CRC-verified header starts just before the
// window's leading edge — worth one growth step, since the last real block's
// header may lie across it and hold the only truncation proof.
func rar5Straddles(f *os.File, size int64, winLen int64) bool {
	edge := size - winLen
	start := edge - rar5StraddleBefore
	if start < 0 {
		start = 0
	}
	strip := make([]byte, rar5StraddleBefore+rar5StraddleAfter)
	if _, err := f.ReadAt(strip, start); err != nil && err != io.EOF {
		return false
	}
	limit := rar5StraddleBefore // candidates start before the leading edge
	if int64(limit) > edge {
		limit = int(edge)
	}
	for i := 0; i < limit; i++ {
		h, st := rar5ParseHead(strip, i)
		if st != headOK {
			continue
		}
		hdrEnd := i + 4 + h.vintLen + int(h.headSize)
		if hdrEnd > len(strip) {
			continue
		}
		if binary.LittleEndian.Uint32(strip[i:i+4]) == crc32.ChecksumIEEE(strip[i+4:hdrEnd]) {
			return true
		}
	}
	return false
}

// readVint parses one RAR5 variable-length integer at *pos inside win,
// advancing past it. Continuation-bit runs longer than 8 bytes are malformed.
func readVint(win []byte, pos *int) (uint64, bool) {
	var v uint64
	var shift uint
	for i := 0; i < 8; i++ {
		if *pos >= len(win) {
			return 0, false
		}
		b := win[*pos]
		*pos++
		v |= uint64(b&0x7F) << shift
		if b&0x80 == 0 {
			return v, true
		}
		shift += 7
	}
	return 0, false
}

// zstdCheck reads the frame header only. Frame_Content_Size is the
// UNCOMPRESSED size — a well-compressed complete file is much shorter than
// its FCS — so "truncated" is only provable in the degenerate directions:
// an FCS that exactly matches the file size (stored/incompressible frame),
// or an FCS that ends before the file with no second frame's magic (junk
// tail). Anything else gets no verdict: FCS-less frames say nothing, and
// size < FCS is indistinguishable from good compression.
func zstdCheck(f *os.File, size int64) Verdict {
	var h [5]byte
	if _, err := f.ReadAt(h[:], 0); err != nil {
		return Unknown
	}
	fhd := h[4]
	single := fhd&0x20 != 0
	didSize := []int64{0, 1, 2, 4}[fhd&0x03]
	var fcsLen int64
	switch fhd >> 6 {
	case 0:
		if single {
			fcsLen = 1
		}
	case 1:
		fcsLen = 2
	case 2:
		fcsLen = 4
	case 3:
		fcsLen = 8
	}
	winSize := int64(0)
	if !single {
		winSize = 1
	}
	headEnd := 5 + winSize + didSize + fcsLen
	if size < headEnd {
		return Incomplete
	}
	var field [8]byte
	if fcsLen > 0 {
		if _, err := f.ReadAt(field[:fcsLen], 5+winSize+didSize); err != nil {
			return Incomplete
		}
	}
	var fcs uint64
	switch fcsLen {
	case 0:
		return Unknown
	case 1:
		fcs = uint64(field[0])
	case 2:
		fcs = uint64(binary.LittleEndian.Uint16(field[:2])) + 256 // RFC 8878: LE16 + 256
	case 4:
		fcs = uint64(binary.LittleEndian.Uint32(field[:4]))
	case 8:
		fcs = binary.LittleEndian.Uint64(field[:8])
	}
	checksum := int64(0)
	if fhd&0x04 != 0 {
		checksum = 4
	}
	frameEnd := headEnd + int64(fcs) + checksum
	switch {
	case frameEnd == size:
		return Complete
	case frameEnd > size:
		return Unknown // the frame's compressed data may end well before its FCS
	}
	// File larger than the frame: a concatenated second frame is a legal
	// complete file — no cheap verdict; anything else is appended junk.
	var next [4]byte
	if _, err := f.ReadAt(next[:], frameEnd); err == nil && string(next[:]) == zstdsig {
		return Unknown
	}
	return Incomplete
}
