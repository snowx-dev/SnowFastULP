package sflog

import (
	"bytes"
	"io"
	"sync/atomic"
	"testing"

	"github.com/ulikunitz/xz/lzma"
)

// countedRC is intentionally not an io.ByteReader (AES→LimitReadCloser shape).
type countedRC struct {
	r     io.Reader
	reads atomic.Int64
}

func (c *countedRC) Read(p []byte) (int, error) {
	c.reads.Add(1)
	return c.r.Read(p)
}

func (c *countedRC) Close() error { return nil }

func TestSevenZipBufferCoderInput_wrapsNonByteReader(t *testing.T) {
	raw := &countedRC{r: bytes.NewReader([]byte("x"))}
	got := sevenZipBufferCoderInput(raw)
	if _, ok := got.(*bytes.Reader); ok {
		t.Fatal("non-ByteReader must be wrapped")
	}
	if _, ok := got.(io.ByteReader); !ok {
		t.Fatal("wrapper must be a ByteReader")
	}
	// Already a ByteReader: leave alone.
	br := bytes.NewReader([]byte("y"))
	if sevenZipBufferCoderInput(br) != br {
		t.Fatal("ByteReader input must not be re-wrapped")
	}
}

func TestSevenZipBufferedLZMA2_batchesUnderlyingReads(t *testing.T) {
	const dictCap = 4096
	// Property byte 0 → DictCap 4096 (bodgit Lzma2Dec formula).
	prop := []byte{0}

	// Mixed entropy so LZMA2 does not collapse to a tiny stream; still well
	// under one 64 KiB bufio fill, so buffered Reads stay single-digit.
	plain := make([]byte, 64<<10)
	for i := range plain {
		plain[i] = byte(i) ^ byte(i>>8) ^ 0x5a
	}
	var compressed bytes.Buffer
	w, err := lzma.Writer2Config{DictCap: dictCap}.NewWriter2(&compressed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	comp := compressed.Bytes()
	if len(comp) < 1024 {
		t.Fatalf("expected non-trivial compressed size, got %d", len(comp))
	}

	// Unbuffered path (bodgit default for AES): 1-byte breader → ~1 Read/byte.
	unbuf := &countedRC{r: bytes.NewReader(comp)}
	ur, err := lzma.Reader2Config{DictCap: dictCap}.NewReader2(unbuf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, ur); err != nil {
		t.Fatal(err)
	}
	unbufReads := unbuf.reads.Load()
	if unbufReads < int64(len(comp)/2) {
		t.Fatalf("control: expected near-per-byte reads without buffer, got %d for %d bytes", unbufReads, len(comp))
	}

	// Registered decompressor: bufio batches into 64 KiB fills.
	buf := &countedRC{r: bytes.NewReader(comp)}
	rc, err := sevenZipBufferedLZMA2(prop, 0, []io.ReadCloser{buf})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	out, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, plain) {
		t.Fatalf("decoded mismatch: got %d bytes, want %d", len(out), len(plain))
	}
	bufReads := buf.reads.Load()
	// One 64 KiB fill covers this member; allow a small handful of refills.
	if bufReads >= unbufReads/8 {
		t.Fatalf("buffered reads %d not far below unbuffered %d (comp=%d)", bufReads, unbufReads, len(comp))
	}
	if bufReads > 8 {
		t.Fatalf("expected ≤8 underlying Reads with 64KiB buffer, got %d", bufReads)
	}
}
