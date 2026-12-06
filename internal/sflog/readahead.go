package sflog

import (
	"io"
	"sync"
)

const (
	aheadChunkSize = 256 << 10
	aheadDepth     = 4
)

// readAheadDisabledForTest lets pins compare ahead vs passthrough in-process.
var readAheadDisabledForTest bool

var aheadBufPool = sync.Pool{New: func() any {
	b := make([]byte, aheadChunkSize)
	return &b
}}

type aheadChunk struct {
	owned *[]byte
	n     int
	err   error
}

type aheadReader struct {
	ch       <-chan aheadChunk
	cur      []byte
	owned    *[]byte
	chunkErr error
	sticky   error
}

// readAhead overlaps decoding with parsing: a producer fills 256 KiB chunks
// (depth 4) ahead of the consumer. stop() joins the producer and must run
// before the caller Closes the underlying reader.
func readAhead(r io.Reader) (io.Reader, func()) {
	if readAheadDisabledForTest {
		return r, func() {}
	}
	ch := make(chan aheadChunk, aheadDepth)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(ch)
		for {
			owned := aheadBufPool.Get().(*[]byte)
			n, err := io.ReadFull(r, (*owned)[:aheadChunkSize])
			if err == io.ErrUnexpectedEOF {
				err = io.EOF
			}
			select {
			case ch <- aheadChunk{owned: owned, n: n, err: err}:
				if err != nil {
					return
				}
			case <-done:
				aheadBufPool.Put(owned)
				return
			}
		}
	}()
	a := &aheadReader{ch: ch}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(done)
			for c := range ch {
				aheadBufPool.Put(c.owned)
			}
			wg.Wait()
			if a.owned != nil {
				aheadBufPool.Put(a.owned)
				a.owned = nil
				a.cur = nil
			}
		})
	}
	return a, stop
}

func (a *aheadReader) Read(p []byte) (int, error) {
	if len(a.cur) == 0 {
		if a.sticky != nil {
			return 0, a.sticky
		}
		c, ok := <-a.ch
		if !ok {
			return 0, io.EOF
		}
		a.cur = (*c.owned)[:c.n]
		a.owned = c.owned
		a.chunkErr = c.err
	}
	n := copy(p, a.cur)
	a.cur = a.cur[n:]
	if len(a.cur) > 0 {
		return n, nil
	}
	if a.owned != nil {
		aheadBufPool.Put(a.owned)
		a.owned = nil
	}
	err := a.chunkErr
	a.chunkErr = nil
	if err != nil {
		a.sticky = err
	}
	return n, err
}
