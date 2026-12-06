package sflog

// Buffered LZMA/LZMA2 decompressors for bodgit/sevenzip.
//
// Adapted from github.com/bodgit/sevenzip internal/lzma and internal/lzma2
// (BSD-3-Clause; Copyright (c) 2020, Matt Dainty). The only behavioral change
// is wrapping a non-ByteReader input in bufio so AES → LimitReadCloser →
// LZMA(2) does not fall into ulikunitz's 1-byte breader (one AES.Read +
// escaping block alloc per compressed byte).

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/bodgit/sevenzip"
	"github.com/ulikunitz/xz/lzma"
)

const sevenZipCoderBufSize = 64 << 10

var (
	errSevenZipLZMANeedOneReader           = errors.New("lzma: need exactly one reader")
	errSevenZipLZMA2NeedOneReader          = errors.New("lzma2: need exactly one reader")
	errSevenZipLZMA2InsufficientProperties = errors.New("lzma2: not enough properties")
	errSevenZipLZMA2InvalidProperties      = errors.New("lzma2: invalid properties")
)

func init() {
	sevenzip.RegisterDecompressor([]byte{0x21}, sevenZipBufferedLZMA2)
	sevenzip.RegisterDecompressor([]byte{0x03, 0x01, 0x01}, sevenZipBufferedLZMA)
}

type sevenZipLZMAReadCloser struct {
	c io.Closer
	r io.Reader
}

func (rc *sevenZipLZMAReadCloser) Close() error {
	if rc.c == nil {
		return nil
	}
	err := rc.c.Close()
	rc.c, rc.r = nil, nil
	return err
}

func (rc *sevenZipLZMAReadCloser) Read(p []byte) (int, error) {
	return rc.r.Read(p)
}

// sevenZipBufferCoderInput returns r, or a 64 KiB bufio.Reader when r is not
// already an io.ByteReader (the case for AES → plumbing.LimitReadCloser).
func sevenZipBufferCoderInput(r io.Reader) io.Reader {
	if _, ok := r.(io.ByteReader); ok {
		return r
	}
	return bufio.NewReaderSize(r, sevenZipCoderBufSize)
}

// sevenZipBufferedLZMA2 mirrors bodgit's lzma2.NewReader with buffered input.
func sevenZipBufferedLZMA2(p []byte, _ uint64, readers []io.ReadCloser) (io.ReadCloser, error) {
	if len(readers) != 1 {
		return nil, errSevenZipLZMA2NeedOneReader
	}
	if len(p) != 1 {
		return nil, errSevenZipLZMA2InsufficientProperties
	}
	if p[0] > 40 {
		return nil, errSevenZipLZMA2InvalidProperties
	}

	config := lzma.Reader2Config{
		DictCap: (2 | (int(p[0]) & 1)) << (p[0]/2 + 11),
	}
	if err := config.Verify(); err != nil {
		return nil, fmt.Errorf("lzma2: error verifying config: %w", err)
	}

	lr, err := config.NewReader2(sevenZipBufferCoderInput(readers[0]))
	if err != nil {
		return nil, fmt.Errorf("lzma2: error creating reader: %w", err)
	}
	return &sevenZipLZMAReadCloser{c: readers[0], r: lr}, nil
}

// sevenZipBufferedLZMA mirrors bodgit's lzma.NewReader with buffered input.
func sevenZipBufferedLZMA(p []byte, s uint64, readers []io.ReadCloser) (io.ReadCloser, error) {
	if len(readers) != 1 {
		return nil, errSevenZipLZMANeedOneReader
	}

	h := bytes.NewBuffer(p)
	_ = binary.Write(h, binary.LittleEndian, s)

	lr, err := lzma.NewReader(sevenZipLZMAMultiReader(h, sevenZipBufferCoderInput(readers[0])))
	if err != nil {
		return nil, fmt.Errorf("lzma: error creating reader: %w", err)
	}
	return &sevenZipLZMAReadCloser{c: readers[0], r: lr}, nil
}

func sevenZipLZMAMultiReader(b *bytes.Buffer, r io.Reader) io.Reader {
	mr := io.MultiReader(b, r)
	br, ok := r.(io.ByteReader)
	if !ok {
		return mr
	}
	return &sevenZipLZMAMultiByteReader{b: b, br: br, mr: mr}
}

type sevenZipLZMAMultiByteReader struct {
	b  *bytes.Buffer
	br io.ByteReader
	mr io.Reader
}

func (m *sevenZipLZMAMultiByteReader) ReadByte() (byte, error) {
	if m.b.Len() > 0 {
		return m.b.ReadByte()
	}
	return m.br.ReadByte()
}

func (m *sevenZipLZMAMultiByteReader) Read(p []byte) (int, error) {
	return m.mr.Read(p)
}
