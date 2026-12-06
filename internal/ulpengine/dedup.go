package ulpengine

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"unsafe"

	"github.com/klauspost/compress/zstd"
	"github.com/snowx-dev/SnowFastULP/internal/atomicfs"
)

// unsafeString views b as a string without copying. The caller must not
// retain the result beyond b's lifetime.
func unsafeString(b []byte) string {
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// phase 2: read each bucket file, hash-set dedup, append first-sights to
// the shared output. bucket files deleted after a clean drain.

const (
	defaultOutputBufBytes = 8 * 1024 * 1024
	dedupWorkerBatchBytes = 1 * 1024 * 1024
	maxRecordLineLen      = maxParsedLineLen // mirrors parse() guard
)

// final output writer, mutex-guarded for parallel dedup workers.
// when compress=true: bufio.Writer -> zstd.Encoder -> os.File. bufio sits
// on the uncompressed side so workers feed the encoder in ~MiB chunks.
// close order matters: flush bw, close enc (emits zstd EOF), close f.
//
// Publication is transactional: the archive is written to a unique
// same-directory temp file (".<base>.tmp-*") and both sidecar types stage
// their own temps. Nothing under the final name is touched until commit()
// renames the staged files into place, so a failed or cancelled run leaves
// any pre-existing output byte-for-byte intact. Lifecycle:
//
//	seal()   flush/close the archive + finish staged sidecars (publishes nothing)
//	commit() atomically rename staged archive + sidecars to their final names
//	abort()  close + remove only the unique staged temps
//
// All three are idempotent.
type outputSink struct {
	mu             sync.Mutex
	finalPath      string // abs, cleaned final archive path
	tempPath       string // unique staged archive temp in the same directory
	bw             *bufio.Writer
	enc            *zstd.Encoder // nil unless compress=true
	f              *os.File
	frames         *zstFrameTracker
	writeSearchIdx bool
	sidecar        *sidecarWriter // -od: hashes indexed during dedup, staged on seal
	deferDirSync   bool           // multipart: chunked sink batch-syncs dirs after the whole commit
	sealed         bool
	committed      bool
	aborted        bool
	sealErr        error  // first seal failure; surfaced by later seal/commit
	searchStaged   string // staged search-sidecar temp path ("" = none)
}

// parentDirs lists the immediate parent directories whose entries this sink's
// commit renames: the archive dir, the dedup sidecar dir, the search sidecar
// dir. The chunked sink dedupes these across parts and syncs each exactly
// once after the batch.
func (s *outputSink) parentDirs() []string {
	dirs := []string{filepath.Dir(s.finalPath)}
	if s.sidecar != nil {
		dirs = append(dirs, filepath.Dir(sidecarPathForArchive(s.finalPath)))
	}
	if s.searchStaged != "" {
		dirs = append(dirs, filepath.Dir(s.finalSearchSidecarPath()))
	}
	return dirs
}

// outputTempPattern builds the os.CreateTemp pattern for a staged archive:
// a hidden "<final base>.tmp-*" file in the archive's own directory.
func outputTempPattern(finalPath string) string {
	return "." + filepath.Base(finalPath) + ".tmp-*"
}

func absCleanPath(p string) string {
	c := filepath.Clean(p)
	if a, err := filepath.Abs(p); err == nil {
		c = filepath.Clean(a)
	}
	return c
}

func newOutputSink(path string, compress bool, writeSearchIdx bool) (*outputSink, error) {
	final := absCleanPath(path)
	f, err := os.CreateTemp(filepath.Dir(final), outputTempPattern(final))
	if err != nil {
		return nil, err
	}
	tempPath := f.Name()
	RegisterCleanupPath(tempPath)
	s := &outputSink{f: f, finalPath: final, tempPath: tempPath, writeSearchIdx: writeSearchIdx}
	if compress {
		// level 3 default, ~6-10x on ULP text, outpaces dedup writes
		enc, err := zstd.NewWriter(f)
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tempPath)
			UnregisterCleanupPath(tempPath)
			return nil, err
		}
		s.enc = enc
		s.bw = bufio.NewWriterSize(enc, defaultOutputBufBytes)
		s.frames = newZstFrameTracker()
	} else {
		s.bw = bufio.NewWriterSize(f, defaultOutputBufBytes)
	}
	return s, nil
}

func newOutputSinkWithSidecar(path string, compress bool, writeSearchIdx bool) (*outputSink, error) {
	s, err := newOutputSink(path, compress, writeSearchIdx)
	if err != nil {
		return nil, err
	}
	sw, err := newSidecarWriter(path)
	if err != nil {
		_ = s.abort()
		return nil, err
	}
	s.sidecar = sw
	return s, nil
}

// retargetFinal re-points the staged archive (and its .idx sidecar writer) at
// a new final name. Valid only before seal: the chunked sink uses it to apply
// the _part1 suffix to part 1 once a second part opens. The staged temps are
// name-independent and stay untouched.
func (s *outputSink) retargetFinal(newFinal string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed || s.committed || s.aborted {
		return
	}
	s.finalPath = absCleanPath(newFinal)
	if s.sidecar != nil {
		s.sidecar.finalPath = sidecarPathForArchive(s.finalPath)
	}
}

// finalSearchSidecarPath returns the final search-sidecar path for this sink's
// current final archive name.
func (s *outputSink) finalSearchSidecarPath() string {
	if s.finalPath == "" {
		return ""
	}
	return searchSidecarPathForArchive(s.finalPath)
}

func (s *outputSink) noteCompressedWrite(n int64) error {
	if s.frames == nil || n <= 0 {
		return nil
	}
	s.frames.noteUncompressed(n)
	if s.frames.needsRotate() {
		return s.rotateZstFrameLocked()
	}
	return nil
}

func (s *outputSink) rotateZstFrameLocked() error {
	if s.enc == nil || s.frames == nil {
		return nil
	}
	if err := s.bw.Flush(); err != nil {
		return err
	}
	if err := s.enc.Close(); err != nil {
		return err
	}
	s.enc = nil
	if err := s.frames.recordFrame(s.f); err != nil {
		return err
	}
	enc, err := zstd.NewWriter(s.f)
	if err != nil {
		return err
	}
	s.enc = enc
	s.bw.Reset(s.enc)
	return nil
}

// pre-formatted block of N \n-terminated lines under one mutex acquire.
// caller must ensure every line ends with '\n'
func (s *outputSink) writeBatch(buf []byte, lineCount int, m *Metrics) error {
	if len(buf) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.bw.Write(buf); err != nil {
		return err
	}
	if err := s.noteCompressedWrite(int64(len(buf))); err != nil {
		return err
	}
	if m != nil {
		if lineCount > 0 {
			m.LinesUnique.Add(int64(lineCount))
		}
		m.BytesWritten.Add(int64(len(buf)))
	}
	return nil
}

// pre-formatted lines + parallel dedup hashes. hashes and lineCount must match.
// Per batch, archive bytes are written before sidecar keys, all under one mutex,
// so worker interleaving stays aligned with the part each line lands in. (A
// failed *run* discards both archive and sidecar temps together via abort —
// see pipeline cleanup.)
func (s *outputSink) writeBatchIndexed(buf []byte, hashes []uint64, lineCount int, m *Metrics) error {
	if len(buf) == 0 {
		return nil
	}
	if lineCount > 0 && len(hashes) != lineCount {
		return fmt.Errorf("writeBatchIndexed: %d hashes != %d lines", len(hashes), lineCount)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.bw.Write(buf); err != nil {
		return err
	}
	if err := s.noteCompressedWrite(int64(len(buf))); err != nil {
		return err
	}
	if s.sidecar != nil {
		for _, h := range hashes {
			if err := s.sidecar.WriteHash(h); err != nil {
				return err
			}
		}
	}
	if m != nil {
		if lineCount > 0 {
			m.LinesUnique.Add(int64(lineCount))
		}
		m.BytesWritten.Add(int64(len(buf)))
	}
	return nil
}

// sealLocked flushes the encoder/buffer, closes the archive temp, and stages
// the sidecars (finishing the .idx writer's temp and writing the staged search
// sidecar). It publishes nothing under any final name. On error the sink stays
// unsealed and abort() still removes every staged temp.
func (s *outputSink) sealLocked() error {
	if s.sealed || s.committed {
		return nil
	}
	if s.sealErr != nil {
		return s.sealErr
	}
	flushErr := s.bw.Flush()
	var encErr error
	if s.enc != nil {
		if s.frames != nil {
			encErr = s.enc.Close()
			s.enc = nil
			if encErr == nil {
				encErr = s.frames.recordFrame(s.f)
			}
		} else {
			encErr = s.enc.Close()
			s.enc = nil
		}
	}
	// durability: fsync the archive temp before close so the renamed final
	// never exposes unwritten bytes
	syncErr := durableSyncFile(s.tempPath)
	closeErr := s.f.Close()
	var chunks []searchFrameChunk
	if s.frames != nil {
		chunks = s.frames.chunksCopy()
	}
	writeSearch := s.writeSearchIdx
	failing := flushErr != nil || encErr != nil || syncErr != nil || closeErr != nil
	var sidecarErr, searchErr error
	if !failing {
		if s.sidecar != nil {
			// bind the sidecar to the staged temp: commit renames it to the
			// final archive unchanged, so size/mtime/inode/digest describe
			// both (same principle as the search sidecar identity).
			s.sidecar.SetArchiveSource(s.tempPath)
			if _, err := s.sidecar.finish(); err != nil {
				sidecarErr = fmt.Errorf("sidecar stage %s: %w", s.finalPath, err)
			}
		}
		if sidecarErr == nil && writeSearch && len(chunks) > 0 {
			// identity is taken from the staged temp: commit renames it to the
			// final path unchanged, so size/mtime/digest describe both.
			staged, err := stageSearchSidecar(s.finalPath, s.tempPath, chunks)
			if err != nil {
				searchErr = err
			} else {
				s.searchStaged = staged
			}
		}
	}
	s.f = nil
	for _, err := range []error{flushErr, encErr, syncErr, closeErr, sidecarErr, searchErr} {
		if err != nil {
			s.sealErr = err
			return err
		}
	}
	s.sealed = true
	return nil
}

// seal finalizes the staged archive bytes and staged sidecars. Idempotent;
// publishes nothing. Once sealing has failed it keeps reporting the same error
// instead of re-attempting half-flushed state. Seal after abort reports an
// error: the staged temps are gone, there is nothing left to seal.
func (s *outputSink) seal() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.aborted {
		return fmt.Errorf("output sink: seal after abort for %s", s.finalPath)
	}
	return s.sealLocked()
}

// commit publishes the staged archive and sidecars to their final names via
// atomic rename. Idempotent. The archive rename lands first; if a sidecar
// publish then fails, the archive stays committed and the error propagates
// (a later -od run regenerates a missing sidecar). Commit after abort reports
// an error: the staged temps are gone, nothing can be published.
func (s *outputSink) commit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.committed {
		return nil
	}
	if s.aborted {
		return fmt.Errorf("output sink: commit after abort for %s", s.finalPath)
	}
	if err := s.sealLocked(); err != nil {
		return err
	}
	if err := atomicfs.Rename(s.tempPath, s.finalPath); err != nil {
		return fmt.Errorf("publish %s: %w", filepath.Base(s.finalPath), err)
	}
	// the staged temp is now the final archive, not a deletable scratch file
	UnregisterCleanupPath(s.tempPath)
	if !s.deferDirSync {
		// durability: flush the archive's directory entry after its final rename
		if err := durableSyncDir(filepath.Dir(s.finalPath)); err != nil {
			return fmt.Errorf("sync %s dir: %w", filepath.Base(s.finalPath), err)
		}
	}
	if s.sidecar != nil {
		if err := s.sidecar.publish(); err != nil {
			return fmt.Errorf("publish sidecar %s: %w", filepath.Base(s.finalPath), err)
		}
		if !s.deferDirSync {
			if err := durableSyncDir(filepath.Dir(sidecarPathForArchive(s.finalPath))); err != nil {
				return fmt.Errorf("sync %s sidecar dir: %w", filepath.Base(s.finalPath), err)
			}
		}
	}
	if s.searchStaged != "" {
		finalSearch := s.finalSearchSidecarPath()
		if err := publishSearchSidecar(s.searchStaged, s.finalPath); err != nil {
			return fmt.Errorf("publish search sidecar %s: %w", filepath.Base(finalSearch), err)
		}
		s.searchStaged = ""
		if !s.deferDirSync {
			if err := durableSyncDir(filepath.Dir(finalSearch)); err != nil {
				return fmt.Errorf("sync %s search sidecar dir: %w", filepath.Base(s.finalPath), err)
			}
		}
	}
	s.committed = true
	return nil
}

// abort closes the archive (if still open) and removes only this sink's unique
// staged temps: archive, .idx, and search sidecar. Final names are never
// touched. Idempotent; a no-op after commit and after abort.
func (s *outputSink) abort() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.aborted || s.committed {
		return nil
	}
	s.aborted = true
	if s.f != nil {
		_ = s.f.Close()
		s.f = nil
	}
	var firstErr error
	keep := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.tempPath != "" {
		keep(removeStagedTemp(s.tempPath))
	}
	if s.sidecar != nil {
		keep(s.sidecar.Abort())
	}
	if s.searchStaged != "" {
		keep(removeStagedTemp(s.searchStaged))
		s.searchStaged = ""
	}
	return firstErr
}

type dedupConfig struct {
	bucketPaths []string
	// sorted (v3) library sidecars for -od. each bucket's dest keys are read
	// from these via top-bits range reads (sidecarReader.bucketKeys). nil/empty
	// disables dest dedup. numBuckets is derived from len(bucketPaths).
	destSidecars []string
	odMetrics    *ODMetrics // optional: ticks keysLoaded as buckets gather
	workers      int
	keepBuckets  bool // debug aid
}

// one bucket of work
type dedupJob struct {
	bucketIdx int
	inputPath string
}

// phase 2 orchestrator. caller makes sink, calls dedup, closes sink.
// returns unique lines written.
func dedup(ctx context.Context, cfg dedupConfig, sink lineSink, m *Metrics) (int64, error) {
	if cfg.workers <= 0 {
		return 0, fmt.Errorf("workers must be > 0")
	}
	if len(cfg.bucketPaths) == 0 {
		return 0, nil
	}
	if sink == nil {
		return 0, fmt.Errorf("sink is nil")
	}

	numBuckets := len(cfg.bucketPaths)
	// fail fast: the sorted-sidecar range reads use a top-bits partition, which
	// requires a power-of-two bucket count. surface it here, not deep in a
	// per-bucket read, if bucket-count selection ever stops rounding to pow2.
	if len(cfg.destSidecars) > 0 && numBuckets&(numBuckets-1) != 0 {
		return 0, fmt.Errorf("dedup: -od needs a power-of-two bucket count, got %d", numBuckets)
	}
	jobCh := make(chan dedupJob, min(64, numBuckets+1))
	errCh := make(chan error, cfg.workers)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	for w := 0; w < cfg.workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runDedupWorker(ctx, jobCh, sink, cfg.keepBuckets, m, cfg.destSidecars, numBuckets, cfg.odMetrics); err != nil {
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
		for i, p := range cfg.bucketPaths {
			select {
			case jobCh <- dedupJob{bucketIdx: i, inputPath: p}:
			case <-ctx.Done():
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)
	if e, ok := <-errCh; ok && e != nil {
		return 0, e
	}
	if m != nil {
		return m.LinesUnique.Load(), nil
	}
	return 0, nil
}

// per-goroutine reusable buffers, reused across buckets
type dedupWorkState struct {
	reader      *bufio.Reader
	recBuf      []byte
	localBuf    bytes.Buffer
	localHashes []uint64
}

func newDedupWorkState() *dedupWorkState {
	ws := &dedupWorkState{
		reader: bufio.NewReaderSize(nil, 4*1024*1024),
		recBuf: make([]byte, 0, 256),
	}
	ws.localBuf.Grow(dedupWorkerBatchBytes + 4096)
	ws.localHashes = make([]uint64, 0, 4096)
	return ws
}

func runDedupWorker(ctx context.Context, jobCh <-chan dedupJob, sink lineSink, keepBuckets bool, m *Metrics, destSidecars []string, numBuckets int, odm *ODMetrics) error {
	if m != nil {
		m.ActiveWorkers.Add(1)
		defer m.ActiveWorkers.Add(-1)
	}
	ws := newDedupWorkState()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case j, ok := <-jobCh:
			if !ok {
				// closed ch could be natural drain or ctx cancel, surface the latter
				return ctx.Err()
			}
			if m != nil {
				m.BusyWorkers.Add(1)
			}
			err := dedupBucket(ctx, ws, j.inputPath, j.bucketIdx, numBuckets, destSidecars, sink, m, odm)
			if m != nil {
				m.BusyWorkers.Add(-1)
				if err == nil {
					m.BucketsDone.Add(1)
				}
			}
			if err != nil {
				return err
			}
			// input shard files are scratch; dest sidecars are the persistent
			// library and are never removed here.
			if !keepBuckets {
				_ = os.Remove(j.inputPath)
			}
		}
	}
}

// 1 GiB keys = 8 GiB/bucket of input-key slice + bitmap. defence-in-depth
// vs a pathological bucket that would otherwise materialize an unbounded
// input-key set in destBucketHits.
const maxDestBucketKeys = 1 << 30

// dedupRecordPollInterval bounds how often bucket scanning checks ctx, so the
// first Ctrl-C stops in-progress bucket work within one bounded batch of
// records instead of after an entire multi-GB bucket read.
const dedupRecordPollInterval = 4096

// test-only deterministic cancellation hooks (nil in production). Every ctx
// poll point in dedupBucket/destBucketHits fires its hook before
// checking ctx.Err(), so tests cancel at an exact point instead of racing
// wall-clock sleeps.
var (
	dedupPollHook  func()
	gatherPollHook func()
)

// pollCtx fires the test-only cancel hook (when set) and reports ctx.Err();
// nil means keep going.
func pollCtx(ctx context.Context, hook func()) error {
	if hook != nil {
		hook()
	}
	return ctx.Err()
}

// destBucketHits merge-joins the bucket's INPUT keys against every library
// sidecar's sorted bucket range and returns only the hits, sorted ascending
// and unique (every h the caller tests is itself an input key, so a hits-only
// set answers Contains identically to the full library key set). Instead of
// gathering + pdqsort-ing every library key of the bucket — O(K_b log K_b) CPU
// and 8 B × library keys of RAM per bucket — it sorts the bucket's input keys
// once and streams each sidecar's range against them: RAM = input keys only,
// CPU = one pass over the ranges. Each sidecar is opened, range-read, and
// closed before the next is touched — the same one-fd-at-a-time bound as the
// gather it replaced (no EMFILE late in a big multi-part run). Cancellation is
// polled per input-read batch, per sidecar, and per read block; on cancel it
// returns ctx.Err() WITHOUT deleting the persistent sidecars. f is left at
// offset 0 so the caller's bufio reader starts fresh.
func destBucketHits(ctx context.Context, f *os.File, destSidecars []string, bucketIdx, numBuckets int, odm *ODMetrics) ([]uint64, error) {
	// pass 1: the bucket's own hashes, read once (bounded 1 MiB bufio),
	// then sorted + compacted in place.
	br := bufio.NewReaderSize(f, 1<<20)
	var in []uint64
	var hdr [bucketRecordHeaderBytes]byte
	records := 0
	for {
		if _, rerr := io.ReadFull(br, hdr[:]); rerr != nil {
			if rerr == io.EOF {
				break
			}
			if rerr == io.ErrUnexpectedEOF {
				return nil, fmt.Errorf("truncated record header")
			}
			return nil, rerr
		}
		records++
		if records%dedupRecordPollInterval == 0 {
			if perr := pollCtx(ctx, gatherPollHook); perr != nil {
				return nil, perr
			}
		}
		if _, err := br.Discard(int(binary.LittleEndian.Uint32(hdr[8:12]))); err != nil {
			if err == io.ErrUnexpectedEOF || err == io.EOF {
				return nil, fmt.Errorf("truncated record body")
			}
			return nil, err
		}
		in = append(in, binary.LittleEndian.Uint64(hdr[0:8]))
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	slices.Sort(in)
	in = slices.Compact(in)

	// defence-in-depth vs a pathological bucket (e.g. a tiny user -buckets
	// against a huge input, or a skewed distribution) that would otherwise
	// materialize an unbounded input-key slice. B auto-sizing keeps real
	// buckets far below this; hitting it means -buckets is too small for
	// the input. (The old gather guarded LIBRARY keys; dest state is now
	// input-key-bounded, so the guard follows the keys actually held.)
	if int64(len(in)) > maxDestBucketKeys {
		return nil, fmt.Errorf("dest bucket %d exceeds %d input keys; increase -buckets for this input size",
			bucketIdx, maxDestBucketKeys)
	}

	if serr := ctx.Err(); serr != nil {
		return nil, serr
	}
	if len(in) == 0 {
		return nil, nil
	}

	// pass 2: per sidecar, locate the bucket's sorted key range and merge it
	// against the input keys in bounded blocks, marking hits.
	const blockKeys = 1 << 13 // 8192 keys = 64 KiB of read scratch
	scratch := make([]byte, blockKeys*SidecarKeyBytes)
	hit := make([]bool, len(in))
	for _, path := range destSidecars {
		if perr := pollCtx(ctx, gatherPollHook); perr != nil {
			return nil, perr
		}
		sr, oerr := openSidecarReader(path)
		if oerr != nil {
			return nil, fmt.Errorf("open dest sidecar %s: %w", filepath.Base(path), oerr)
		}
		lo, hi, rerr := sr.bucketRange(ctx, bucketIdx, numBuckets)
		if rerr != nil {
			sr.close()
			return nil, fmt.Errorf("read dest bucket %d from %s: %w", bucketIdx, filepath.Base(path), rerr)
		}
		if odm != nil {
			odm.KeysLoaded.Add(int64(hi - lo))
		}
		// start each sidecar's merge at in's first key >= the range's first
		// key: correct even if the parts' ranges are not globally ascending,
		// and O(log len(in)) instead of walking from 0.
		j := len(in)
		if hi > lo {
			var b [SidecarKeyBytes]byte
			if _, kerr := sr.f.ReadAt(b[:], sidecarHeaderBytes+lo*SidecarKeyBytes); kerr != nil {
				sr.close()
				return nil, fmt.Errorf("read dest bucket %d from %s: %w", bucketIdx, filepath.Base(path), kerr)
			}
			j, _ = slices.BinarySearch(in, binary.LittleEndian.Uint64(b[:]))
		}
		for off := lo; off < hi && j < len(in); {
			n := min(int64(blockKeys), hi-off)
			want := int(n) * SidecarKeyBytes
			got, rerr := sr.f.ReadAt(scratch[:want], sidecarHeaderBytes+off*SidecarKeyBytes)
			if got != want {
				sr.close()
				if rerr == nil {
					rerr = io.ErrUnexpectedEOF
				}
				return nil, fmt.Errorf("read dest bucket %d from %s: short read of key range at %d (%d/%d bytes): %w",
					bucketIdx, filepath.Base(path), off, got, want, rerr)
			}
			for i := range int(n) {
				k := binary.LittleEndian.Uint64(scratch[i*SidecarKeyBytes:])
				for j < len(in) && in[j] < k {
					j++
				}
				if j < len(in) && in[j] == k {
					hit[j] = true
				}
			}
			off += n
		}
		sr.close()
	}

	out := in[:0]
	for i, k := range in {
		if hit[i] {
			out = append(out, k)
		}
	}
	return out, nil
}

// dedupStrongIDLen is the byte length of the strong identity kept beside each
// 64-bit dedup key: SHA-256 condensed to 128 bits. A 64-bit hit alone is no
// longer proof of duplication (chosen xxHash64 collisions are constructible);
// the strong identity is compared before a record is dropped.
const dedupStrongIDLen = 16

// strongKeyID condenses b into the 128-bit identity stored beside a dedup key.
func strongKeyID(b []byte) [dedupStrongIDLen]byte {
	sum := sha256.Sum256(b)
	var id [dedupStrongIDLen]byte
	copy(id[:], sum[:dedupStrongIDLen])
	return id
}

// The strong identity of one bucket record is carried in the record header
// (shard.go bucketRecordHeaderBytes): HashKeyStrong computed it from the
// credential PREIMAGE at shard time. The identity must describe the preimage
// (host, login, password), not the stored line: the line preserves the source
// URL, so two URL variants of one credential share a key but differ as lines
// and must still dedup. No re-parse happens here (perf round W2).

// dedups one bucket into sink. local batch flushes ~once per MiB so workers
// dont thrash the shared mutex. for -od, the bucket's dest keys are gathered
// from the library sidecars' sorted ranges into a sortedUint64Set; every input
// hash is tested first, hits go to linesSkippedByDest and skip output.
// Cancellation is polled before the bucket open, at bounded record intervals
// (dedupRecordPollInterval), and before every sink flush; on cancel it returns
// ctx.Err() WITHOUT deleting the bucket file or the persistent sidecars
// (bucket removal happens only after a clean drain in runDedupWorker).
func dedupBucket(ctx context.Context, ws *dedupWorkState, inputPath string, bucketIdx, numBuckets int, destSidecars []string, sink lineSink, m *Metrics, odm *ODMetrics) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(inputPath)
	if err != nil {
		return err
	}
	defer f.Close()

	var destSet sortedUint64Set
	if len(destSidecars) > 0 {
		keys, gerr := destBucketHits(ctx, f, destSidecars, bucketIdx, numBuckets, odm)
		if gerr != nil {
			return gerr
		}
		destSet.adoptSorted(keys) // the input keys that hit a library key: sorted ascending + unique
	}

	ws.reader.Reset(f)
	br := ws.reader
	// seen maps each 64-bit bucket key to the strong identity of its
	// first-seen record; collided additionally holds EVERY strong identity
	// seen under a collided key (see dedupStrongIDLen): a repeat of ANY
	// retained identity dedups, only a genuinely new identity under a
	// collided key is emitted.
	seen := make(map[uint64][dedupStrongIDLen]byte, 1<<14)
	collided := map[uint64]map[[dedupStrongIDLen]byte]struct{}{}
	var hdr [bucketRecordHeaderBytes]byte

	ws.localBuf.Reset()
	var localLines int
	var recs int

	flush := func() error {
		if ws.localBuf.Len() == 0 {
			return nil
		}
		// poll before every sink flush: a canceled run must not keep writing
		if ferr := ctx.Err(); ferr != nil {
			return ferr
		}
		var err error
		if ils, ok := sink.(indexedLineSink); ok {
			err = ils.writeBatchIndexed(ws.localBuf.Bytes(), ws.localHashes, localLines, m)
		} else {
			err = sink.writeBatch(ws.localBuf.Bytes(), localLines, m)
		}
		if err != nil {
			return err
		}
		ws.localBuf.Reset()
		ws.localHashes = ws.localHashes[:0]
		localLines = 0
		return nil
	}

	for {
		_, rerr := io.ReadFull(br, hdr[:])
		if rerr == io.EOF {
			return flush()
		}
		if rerr != nil {
			if rerr == io.ErrUnexpectedEOF {
				return fmt.Errorf("truncated record header in %s", inputPath)
			}
			return rerr
		}
		if m != nil {
			m.BucketsBytesRead.Add(int64(bucketRecordHeaderBytes))
		}
		h := binary.LittleEndian.Uint64(hdr[0:8])
		n := binary.LittleEndian.Uint32(hdr[8:12])
		// Poll per DECODED record BEFORE any continue below (zero-length,
		// dest hit, in-run dup): a duplicate- or library-dominated scan must
		// still reach the poll, or a canceled run reads a whole multi-GB
		// bucket (the poll only ever saw records that reached the output
		// path).
		recs++
		if recs%dedupRecordPollInterval == 0 {
			if perr := pollCtx(ctx, dedupPollHook); perr != nil {
				return perr
			}
		}
		if n == 0 {
			continue
		}
		if n > maxRecordLineLen {
			// corrupt shard or version-incompat leftover, refuse multi-GB malloc
			return fmt.Errorf("record length %d exceeds max %d in %s", n, maxRecordLineLen, inputPath)
		}
		// reuse recBuf, grows to bucket's longest record
		if cap(ws.recBuf) < int(n) {
			ws.recBuf = make([]byte, n)
		} else {
			ws.recBuf = ws.recBuf[:n]
		}
		if _, err := io.ReadFull(br, ws.recBuf); err != nil {
			return fmt.Errorf("truncated record body in %s: %w", inputPath, err)
		}
		if m != nil {
			m.BucketsBytesRead.Add(int64(n))
		}
		// dest check first so library hits skip the seen map entirely.
		// Residual risk (review C-02): dest keys come from library sidecars,
		// which persist only the 64-bit key — no record lines or preimages —
		// so a chosen 64-bit collision against a library key can still
		// suppress a credential that the library already holds. Closing that
		// gap needs a sidecar format migration; in-run dedup (below) is
		// collision-checked instead.
		if destSet.Len() > 0 && destSet.Contains(h) {
			if m != nil {
				m.LinesSkippedByDest.Add(1)
			}
			continue
		}
		var id [dedupStrongIDLen]byte
		copy(id[:], hdr[12:28])
		if prev, dup := seen[h]; dup {
			if prev == id {
				continue
			}
			ids := collided[h]
			if ids == nil {
				ids = map[[dedupStrongIDLen]byte]struct{}{prev: {}}
				collided[h] = ids
			}
			if _, was := ids[id]; was {
				continue
			}
			ids[id] = struct{}{}
			// 64-bit collision between distinct credentials: every distinct
			// identity under the key is emitted, repeats of any retained
			// identity dedup. Never a loss, and no over-count either.
		} else {
			seen[h] = id
		}
		ws.localHashes = append(ws.localHashes, h)
		ws.localBuf.Write(ws.recBuf)
		ws.localBuf.WriteByte('\n')
		localLines++
		if ws.localBuf.Len() >= dedupWorkerBatchBytes {
			if err := flush(); err != nil {
				return err
			}
		}
	}
}
