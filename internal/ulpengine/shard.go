package ulpengine

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math/bits"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// bucketIndex maps a hash to its bucket. For power-of-two bucket counts it uses
// the TOP bits of the hash (a range partition) rather than the low bits, so a
// hash-sorted key file (the .idx sidecars) groups every bucket into a single
// contiguous, seekable range — which is what lets -od read a bucket's library
// keys without re-routing them. Falls back to modulo for the non-pow2 case
// (unused in practice: bucket counts are always rounded up to a power of two).
//
// mask must be numBuckets-1; usePow2 says whether numBuckets is a power of two.
func bucketIndex(h, mask uint64, usePow2 bool, numBuckets int) uint64 {
	if usePow2 {
		return h >> bucketShiftFromMask(mask)
	}
	return h % uint64(numBuckets)
}

// bucketShiftFromMask is the single source of truth for the top-bits partition:
// a pow2 bucket count B (mask = B-1) splits the 64-bit hash space into B equal
// ranges, and a key's bucket is its top log2(B) bits. The dest-side range math
// (bucketKeyRange) derives from the same shift so shard and dedup never diverge.
func bucketShiftFromMask(mask uint64) uint { return uint(64 - bits.Len64(mask)) }

// bucketKeyRange returns the half-open hash range [lo, hi) owned by bucketIdx
// for a pow2 bucket count — the inverse of bucketIndex. toEnd is true for the
// last bucket, whose hi would be 1<<64 (overflow): callers read to EOF instead.
func bucketKeyRange(bucketIdx, numBuckets int) (lo, hi uint64, toEnd bool) {
	shift := bucketShiftFromMask(uint64(numBuckets - 1))
	lo = uint64(bucketIdx) << shift
	if bucketIdx+1 >= numBuckets {
		return lo, 0, true
	}
	return lo, uint64(bucketIdx+1) << shift, false
}

// shardChunkBytes sizes the shard phase's read chunks: aim for ~4 jobs per
// worker so every worker stays busy to the end, clamped to [8 MiB, 100 MiB].
// On this host's 8C/16T shape the crossover lands at 16 MiB per 1 GiB of
// input — 16 MiB chunks kept 16 workers busy on a 680 MB input where
// 100 MiB chunks left them idle (shard phase 9.55 -> 7.26 s). The floor
// avoids degenerate tiny chunks on small inputs, the cap bounds per-chunk
// reader buffers.
func shardChunkBytes(total int64, workers int) int64 {
	const (
		minChunkBytes = 8 << 20
		maxChunkBytes = 100 << 20
	)
	if workers < 1 {
		workers = 1
	}
	c := total / int64(workers*4)
	if c < minChunkBytes {
		c = minChunkBytes
	}
	if c > maxChunkBytes {
		c = maxChunkBytes
	}
	return c
}

// bucket record LE: [u64 hash][u32 line_len][line bytes, no \n]
//
// phase 1 (shard): N parser goroutines split each input into chunkBytes
// chunks, parse() each line, append valid records to bucket file at hash mod B.

const (
	// shard()'s defense fallback when a caller bypasses resolve() (tests,
	// direct shardConfig users); the production default comes from
	// shardChunkBytes (adaptive clamp, ~4 jobs/worker).
	defaultChunkBytes   = 16 * 1024 * 1024
	defaultReadBufBytes = 4 * 1024 * 1024
	// [u64 hash][u32 len][16B strong id] + line body. The id is the credential
	// preimage's SHA-256 condensation (HashKeyStrong), carried so the dedup
	// phase never re-parses the stored line to re-derive it (perf round W2).
	bucketRecordHeaderBytes = 28

	// total RAM budget for bucket write buffers. bucketBufBytes(B) returns
	// totalBytes/B clamped to [floor, ceil] so write-buf footprint is
	// near-constant regardless of B
	bucketWriterBufTotalBytes = 256 * 1024 * 1024
	bucketWriterBufFloorBytes = 64 * 1024
	bucketWriterBufCeilBytes  = 1024 * 1024
)

// per-bucket buf size for B buckets, total ~bucketWriterBufTotalBytes
func bucketBufBytes(B int) int {
	if B <= 0 {
		return bucketWriterBufCeilBytes
	}
	n := bucketWriterBufTotalBytes / B
	if n > bucketWriterBufCeilBytes {
		return bucketWriterBufCeilBytes
	}
	if n < bucketWriterBufFloorBytes {
		return bucketWriterBufFloorBytes
	}
	return n
}

// [start, end) byte range of one input. readers seek to start, drop a
// partial first line if start > 0, stop after the line crossing end.
// enc/bomBytes come from a one-time head sniff. utf-16 = single whole-file
// job (stateful decoder, no safe mid-stream resume)
type chunkJob struct {
	path     string
	start    int64
	end      int64
	enc      fileEncoding
	bomBytes int // BOM len to discard when reading from offset 0
}

// slices inputs into chunkBytes-sized jobs in input order. utf-16 = one
// job per file. noEncodingSniff=true treats every file as UTF-8 no-BOM.
// Each UTF-8 desired chunk end is aligned forward to the next '\n' (RR-3.6):
// jobs become exact line-boundary ranges, so a record spanning N nominal
// chunks is drained once instead of once per chunk. ctx is polled during
// alignment so cancellation stops job construction promptly.
func buildChunkJobs(ctx context.Context, inputs []string, chunkBytes int64, noEncodingSniff bool) ([]chunkJob, error) {
	if chunkBytes <= 0 {
		return nil, fmt.Errorf("chunkBytes must be > 0")
	}
	jobs := make([]chunkJob, 0, len(inputs))
	for _, p := range inputs {
		info, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		size := info.Size()
		// shared .zst input (opt-in): compressed stream, one whole-file
		// job, no text sniff (zstd magic is not text), decode at the
		// reader wrap site (zst_input.go). A zero-byte candidate is
		// refused, never silently skipped — the size<=0 skip below is a
		// .txt-only convenience.
		if isZstInput(p) {
			if size == 0 {
				return nil, &zstRefusal{msg: fmt.Sprintf("%s: corrupt archive: zstd reader: %v", p, io.ErrUnexpectedEOF)}
			}
			jobs = append(jobs, chunkJob{
				path: p, start: 0, end: size,
				enc: encZstd,
			})
			continue
		}
		if size <= 0 {
			continue
		}
		enc, bomBytes := encUTF8, 0
		if !noEncodingSniff {
			var err error
			enc, bomBytes, err = sniffEncoding(p)
			if err != nil {
				return nil, err
			}
		}
		if enc == encUTF16LE || enc == encUTF16BE {
			jobs = append(jobs, chunkJob{
				path: p, start: 0, end: size,
				enc: enc, bomBytes: bomBytes,
			})
			continue
		}
		// one open file per input for all boundary alignments (RR-3.6)
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		fileJobs, err := buildFileChunkJobs(ctx, f, p, size, chunkBytes, bomBytes)
		closeErr := f.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		jobs = append(jobs, fileJobs...)
	}
	return jobs, nil
}

// alignBufBytes bounds the buffered scan that walks a desired chunk end
// forward to the next '\n'. The scan never buffers the record itself; a
// record longer than the buffer is drained in refills (bufio.ErrBufferFull).
const alignBufBytes = 1 << 20

// buildFileChunkJobs slices one UTF-8 file into jobs over [start,end) ranges
// that end exactly on '\n' boundaries (or at EOF). Each desired end
// start+chunkBytes is aligned forward to the next newline with a bounded
// buffered scan of src; after a newline is found, start jumps past that
// aligned position, so a record spanning N nominal chunks is drained from src
// exactly once (O(record bytes) total, not O(N x record)). ctx is polled
// between scan refills.
func buildFileChunkJobs(ctx context.Context, src io.ReadSeeker, path string, size int64, chunkBytes int64, bomBytes int) ([]chunkJob, error) {
	br := bufio.NewReaderSize(src, alignBufBytes)
	jobs := make([]chunkJob, 0, size/chunkBytes+1)
	start := int64(0)
	for start < size {
		end := start + chunkBytes
		if end >= size {
			end = size
		} else {
			aligned, err := alignForward(ctx, src, br, end, size)
			if err != nil {
				return nil, err
			}
			end = aligned
		}
		jobs = append(jobs, chunkJob{
			path: path, start: start, end: end,
			enc: encUTF8, bomBytes: bomBytes,
		})
		start = end
	}
	return jobs, nil
}

// alignForward returns the offset just past the first '\n' at or after pos,
// or size when no newline remains (the rest of the file is one record).
// Scans src through br in buffer-size refills so memory stays bounded no
// matter how long the record is, polling ctx between refills.
func alignForward(ctx context.Context, src io.ReadSeeker, br *bufio.Reader, pos, size int64) (int64, error) {
	if _, err := src.Seek(pos, io.SeekStart); err != nil {
		return 0, err
	}
	br.Reset(src)
	off := pos
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		// ReadSlice returns the delimiter included when it finds '\n'
		frag, rerr := br.ReadSlice('\n')
		off += int64(len(frag))
		switch rerr {
		case nil:
			return off, nil
		case bufio.ErrBufferFull:
			continue // record longer than the scan buffer; keep draining
		case io.EOF:
			return size, nil
		default:
			return 0, rerr
		}
	}
}

// bufio.Writer + mutex so any reader can push records to the same bucket.
// 1 MiB write batches, mutex held only across one record append
type bucketWriter struct {
	mu   sync.Mutex
	bw   *bufio.Writer
	file *os.File
}

func newBucketWriter(path string, bufBytes int) (*bucketWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &bucketWriter{file: f, bw: bufio.NewWriterSize(f, bufBytes)}, nil
}

// appends one record, mutex held only across the append. `line` is copied
// by bufio.Write so caller can reuse the backing array immediately
func (w *bucketWriter) writeBytes(hash uint64, id [16]byte, line []byte) error {
	var hdr [bucketRecordHeaderBytes]byte
	binary.LittleEndian.PutUint64(hdr[0:8], hash)
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(line)))
	copy(hdr[12:28], id[:])

	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := w.bw.Write(hdr[:]); err != nil {
		return err
	}
	if _, err := w.bw.Write(line); err != nil {
		return err
	}
	return nil
}

func (w *bucketWriter) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.bw.Flush(); err != nil {
		_ = w.file.Close()
		return err
	}
	return w.file.Close()
}

type shardConfig struct {
	inputs     []string
	jobs       []chunkJob // optional, shard builds from inputs+chunkBytes if nil
	tempDir    string
	bucketName func(i int) string // tests override, default "shard_%05d.bin"
	buckets    int
	workers    int
	chunkBytes int64
	bufBytes   int
	noURI      bool
	parser     LineParser
	reject     *RejectRecorder
}

type shardResult struct {
	bucketPaths []string
}

func defaultBucketName(i int) string {
	return fmt.Sprintf("shard_%05d.bin", i)
}

// phase 1: read inputs in parallel, parse + validate, write to bucket
// at xxhash64(host:login:password) mod B. blocks until all chunks consumed
// and all buckets flushed
func shard(ctx context.Context, cfg shardConfig, m *Metrics) (*shardResult, error) {
	if cfg.buckets <= 0 || cfg.buckets > 1<<16 {
		return nil, fmt.Errorf("buckets must be in (0, 65536]")
	}
	if cfg.workers <= 0 {
		return nil, fmt.Errorf("workers must be > 0")
	}
	if cfg.chunkBytes <= 0 {
		cfg.chunkBytes = defaultChunkBytes
	}
	if cfg.bufBytes <= 0 {
		cfg.bufBytes = bucketBufBytes(cfg.buckets)
	}
	if cfg.parser == nil {
		cfg.parser = defaultParser(false)
	}
	nameFn := cfg.bucketName
	if nameFn == nil {
		nameFn = defaultBucketName
	}

	var jobs []chunkJob
	var err error
	if cfg.jobs != nil {
		jobs = cfg.jobs
	} else {
		jobs, err = buildChunkJobs(ctx, cfg.inputs, cfg.chunkBytes, false)
		if err != nil {
			return nil, err
		}
		if m != nil {
			m.ChunksTotal.Store(int64(len(jobs)))
		}
	}

	if err := os.MkdirAll(cfg.tempDir, 0o755); err != nil {
		return nil, err
	}

	writers := make([]*bucketWriter, cfg.buckets)
	paths := make([]string, cfg.buckets)
	for i := 0; i < cfg.buckets; i++ {
		paths[i] = filepath.Join(cfg.tempDir, nameFn(i))
		w, err := newBucketWriter(paths[i], cfg.bufBytes)
		if err != nil {
			closeAndRemoveBuckets(writers[:i], paths[:i])
			return nil, err
		}
		writers[i] = w
	}
	// publish bucketsTotal early so TUI + -debug [progress] report N/N
	// from phase 1 onwards instead of 0/0
	if m != nil {
		m.BucketsTotal.Store(int64(cfg.buckets))
	}

	jobCh := make(chan chunkJob, min(64, len(jobs)+1))
	errCh := make(chan error, cfg.workers)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	for i := 0; i < cfg.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runShardWorker(ctx, jobCh, writers, cfg.noURI, cfg.parser, cfg.reject, m); err != nil {
				select {
				case errCh <- err:
					cancel()
				default:
				}
			}
		}()
	}

	go func() {
		defer close(jobCh)
		for _, j := range jobs {
			select {
			case jobCh <- j:
			case <-ctx.Done():
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)
	if e, ok := <-errCh; ok && e != nil {
		closeAndRemoveBuckets(writers, paths)
		return nil, e
	}

	for _, w := range writers {
		if err := w.close(); err != nil {
			return nil, err
		}
	}
	return &shardResult{bucketPaths: paths}, nil
}

func closeAndRemoveBuckets(writers []*bucketWriter, paths []string) {
	for _, w := range writers {
		if w != nil {
			_ = w.close()
		}
	}
	for _, p := range paths {
		if p != "" {
			_ = os.Remove(p)
		}
	}
}

// per-goroutine reusable buffers. one bufio.Reader (Reset between chunks),
// one lineFormatter (output buf + xxhash digest)
type shardWorkState struct {
	reader *bufio.Reader
	fmt    *lineFormatter
}

func newShardWorkState() *shardWorkState {
	return &shardWorkState{
		reader: bufio.NewReaderSize(nil, defaultReadBufBytes),
		fmt:    newLineFormatter(),
	}
}

// pulls chunks off jobCh, scans + parses + appends. any err returns
// immediately, caller cancels ctx to drain peers
func runShardWorker(ctx context.Context, jobCh <-chan chunkJob, writers []*bucketWriter, noURI bool, p LineParser, rr *RejectRecorder, m *Metrics) error {
	mask := uint64(len(writers) - 1)
	usePow2 := mask != 0 && (uint64(len(writers))&(uint64(len(writers))-1)) == 0
	if m != nil {
		m.ActiveWorkers.Add(1)
		defer m.ActiveWorkers.Add(-1)
	}
	ws := newShardWorkState()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case job, ok := <-jobCh:
			if !ok {
				// closed ch may mean cancel, propagate so shard() doesnt
				// report success on a partial run
				return ctx.Err()
			}
			if m != nil {
				m.BusyWorkers.Add(1)
			}
			err := scanChunk(ws, job, writers, usePow2, mask, noURI, p, rr, m)
			if m != nil {
				m.BusyWorkers.Add(-1)
				if err == nil {
					m.ChunksDone.Add(1)
				}
			}
			if err != nil {
				return err
			}
		}
	}
}

// reads [job.start, job.end) of job.path, parses each complete line.
// memory-bounded: one bufio.Reader per worker reused via Reset,
// shared lineFormatter, no per-line allocs on success
func scanChunk(ws *shardWorkState, job chunkJob, writers []*bucketWriter, usePow2 bool, mask uint64, noURI bool, p LineParser, rr *RejectRecorder, m *Metrics) error {
	// a shared .zst input always parses as stored credential lines with the
	// trusted-archive decoder — custom parsers and -loose are raw-.txt
	// concerns and must not reinterpret another library's records
	if job.enc == encZstd {
		p = storedLineParser{}
	}
	f, err := os.Open(job.path)
	if err != nil {
		return err
	}
	defer f.Close()

	absPath, aerr := filepath.Abs(job.path)
	if aerr != nil {
		absPath = job.path
	}
	// M01 per-source outcome: resolve this chunk's evidence entry once,
	// outside the per-line hot loop (the map lookup locks once per source,
	// not per line).
	var srcOut *sourceOutcome
	if m != nil {
		srcOut = m.sourceOutcomeFor(absPath)
	}

	// if prev chunk ended on '\n', job.start is a line boundary and we
	// own the first line. otherwise skip the partial first read
	skipPartial := false
	if job.start > 0 {
		var prev [1]byte
		n, perr := f.ReadAt(prev[:], job.start-1)
		if perr != nil || n != 1 {
			skipPartial = true
		} else {
			skipPartial = prev[0] != '\n'
		}
	}

	if _, err := f.Seek(job.start, io.SeekStart); err != nil {
		return err
	}

	// first-chunk BOM discard. utf-16 jobs are always whole-file so
	// chunks at offset > 0 are utf-8 and never see a BOM
	if job.start == 0 && job.bomBytes > 0 {
		if _, err := io.CopyN(io.Discard, f, int64(job.bomBytes)); err != nil {
			return err
		}
	}

	// utf-16: wrap w/ transform.Reader so bufio sees normal \n-terminated
	// utf-8. counter sits between file and decoder so bytesRead reflects
	// raw source bytes (decoded utf-8 is ~half utf-16 LE for ASCII)
	var src io.Reader = f
	var counter *countingReader
	if job.enc == encUTF16LE || job.enc == encUTF16BE {
		counter = &countingReader{r: f}
		src = wrapReader(counter, job.enc)
	}
	if job.enc == encZstd {
		// shared .zst input: decode at the reader wrap site (raw source
		// bytes are counted, the regen path's documented denominator)
		counter = &countingReader{r: f}
		dec, derr := newZstInputReader(counter, job.path)
		if derr != nil {
			return derr
		}
		defer dec.Close()
		src = dec
	}
	ws.reader.Reset(src)
	reader := ws.reader
	currentOffset := job.start
	if job.start == 0 && job.bomBytes > 0 {
		// The BOM bytes were consumed above; count them so currentOffset
		// stays a RAW file offset like the job windows (L-02). Otherwise the
		// first chunk's offsets lag job.end by bomBytes, it reads one
		// aligned record past its window, and the next chunk reads that
		// record again (lines/accepted double-count; BytesRead stays right
		// only because of the in-range credit clamp). UTF-16 termination is
		// EOF-only and unaffected; its reject pos refs gain the correct raw
		// BOM offset.
		currentOffset += int64(job.bomBytes)
	}

	for {
		lineStart := currentOffset
		var rawBefore int64
		if counter != nil {
			rawBefore = counter.n.Load()
		}
		line, consumed, tooLong, rerr := readBoundedLine(reader, maxInputLineBytes)
		if consumed > 0 {
			// utf-16: decoded line is shorter than raw source bytes.
			// counter delta is bursty (bufio refills in 4 MiB) but
			// totals over the file are exact
			rawConsumed := consumed
			if counter != nil {
				rawConsumed = counter.n.Load() - rawBefore
			}
			// Credit only the in-range portion of this line to BytesRead so a
			// straddling last line (or a skipPartial tail that spans further
			// chunks) is counted exactly once, by the chunk that owns each
			// slice — not once per chunk it crosses. currentOffset is still the
			// line start here (moved to endOffset below), so job.end -
			// currentOffset is the in-range bytes and is always > 0. UTF-16
			// (counter != nil) is whole-file, no straddle, and uses raw-byte
			// deltas vs decoded offsets (unit mismatch) — left unclamped.
			endOffset := currentOffset + consumed
			credit := rawConsumed
			if counter == nil {
				if inRange := job.end - currentOffset; inRange < credit {
					credit = inRange
				}
			}
			if m != nil {
				m.BytesRead.Add(credit)
			}

			if skipPartial {
				if tooLong || strings.HasSuffix(line, "\n") {
					skipPartial = false
				}
			} else {
				if tooLong {
					if m != nil {
						m.LinesRead.Add(1)
						m.LinesRejected.Add(1)
						m.LinesTooLong.Add(1)
					}
					if srcOut != nil {
						srcOut.rejected.Store(true)
						srcOut.read.Add(1)
						srcOut.rejTooLong.Add(1)
					}
					if rr != nil {
						rr.Record(absPath, strconv.FormatInt(lineStart, 10), "<line too long>")
					}
				} else if err := processLine(ws, line, writers, usePow2, mask, noURI, p, m, srcOut, absPath, lineStart, rr); err != nil {
					return err
				}
			}

			currentOffset = endOffset
			// Only raw-byte chunk jobs are range-bounded. UTF-16 jobs are
			// whole-file jobs whose currentOffset counts DECODED bytes while
			// job.end is a RAW file size — different units. Comparing them
			// silently drops trailing records whenever wide (CJK) text
			// decodes past the raw bound before EOF; UTF-16 must terminate
			// on reader EOF only.
			if counter == nil && currentOffset >= job.end && !skipPartial {
				return nil
			}
		}

		if rerr != nil {
			if rerr == io.EOF {
				return zstRefuseIfForeign(job, srcOut)
			}
			// a .zst read err = mid-stream zstd failure = corruption (the
			// regen path's errCorruptArchive class, named for the input)
			if job.enc == encZstd {
				return zstReadError(job.path, rerr)
			}
			return rerr
		}
	}
}

// validates one line, routes record to bucket. all consumed lines bump
// counters incl rejects. posBytes formatted lazily in reject branch
func processLine(ws *shardWorkState, line string, writers []*bucketWriter, usePow2 bool, mask uint64, noURI bool, p LineParser, m *Metrics, srcOut *sourceOutcome, srcAbs string, posBytes int64, rr *RejectRecorder) error {
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" {
		return nil
	}
	if m != nil {
		m.LinesRead.Add(1)
	}
	if srcOut != nil {
		srcOut.read.Add(1)
	}
	host, url, login, password, ok := p.Parse(trimmed)
	if !ok {
		if m != nil {
			m.LinesRejected.Add(1)
		}
		if srcOut != nil {
			srcOut.rejected.Store(true)
		}
		if tag := rejectTag(trimmed); tag != "" {
			// A named reject reason (password>64) gets its own counter and a
			// tagged -debug-reject line instead of generic malformed.
			if m != nil {
				m.LinesPasswordTooLong.Add(1)
			}
			if srcOut != nil {
				srcOut.rejTagged.Add(1)
			}
			if rr != nil {
				rr.RecordTagged(srcAbs, strconv.FormatInt(posBytes, 10), tag, trimmed)
			}
		} else {
			if m != nil {
				m.LinesMalformed.Add(1)
			}
			if srcOut != nil {
				srcOut.rejMalformed.Add(1)
			}
			if rr != nil {
				rr.Record(srcAbs, strconv.FormatInt(posBytes, 10), trimmed)
			}
		}
		return nil
	}
	out, repr := ws.fmt.FormatRecordStable(host, url, login, password, noURI)
	if !repr {
		// parsed, but no representation round-trips to its key: drop so a
		// later regen can't straggle on it. count it as rejected.
		if m != nil {
			m.LinesRejected.Add(1)
			m.LinesUnrepresentable.Add(1)
		}
		if srcOut != nil {
			srcOut.rejected.Store(true)
			srcOut.rejUnrepresentable.Add(1)
		}
		if rr != nil {
			rr.Record(srcAbs, strconv.FormatInt(posBytes, 10), trimmed)
		}
		return nil
	}
	h, id := ws.fmt.HashKeyStrong(host, login, password)
	idx := bucketIndex(h, mask, usePow2, len(writers))
	if err := writers[idx].writeBytes(h, id, out); err != nil {
		return err
	}
	if m != nil {
		m.LinesAccepted.Add(1)
		m.BytesShard.Add(int64(len(out)) + bucketRecordHeaderBytes)
	}
	if srcOut != nil {
		srcOut.accepted.Store(true)
	}
	return nil
}
