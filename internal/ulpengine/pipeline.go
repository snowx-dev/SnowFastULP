package ulpengine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/discover"
	"github.com/snowx-dev/SnowFastULP/internal/fdlimit"
	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/pathident"
)

// user-facing knobs threaded into shard/dedup
type Config struct {
	Inputs        []string
	Output        string
	TempDir       string // shard temp, defaults to outDir
	Workers       int    // phase 1, 0=auto
	DedupWorkers  int    // phase 2, 0=auto
	Buckets       int    // 0=adaptive
	ChunkBytes    int64  // 0=defaultChunkBytes
	FastPathOff   bool
	Compress      bool
	ZstChunkLines int64 // 0=single .zst, N=split every N unique lines
	RunStarted    time.Time
	// shared per-run id, "<YYYYMMDD>_<runID>". empty in tests that
	// bypass main, chunkedZstdSink then falls back to date-only
	RunStamp     string
	DeleteInputs bool
	NoURI        bool
	Loose        bool
	// Parser, when set, replaces the built-in strict/loose parser for input
	// interpretation (custom delimiters or a rules file). Loose is ignored.
	// Nil = builtin behavior. Stored output stays canonical colon ULP either
	// way; sidecar regen uses parseStored (same as FormatRecordStable verify).
	Parser          LineParser
	NoEncodingSniff bool // -no-encoding-sniff, forces UTF-8 path
	// BestEffort enables the silent fallback lanes (t.me ad-strip + gated
	// anchor) behind the builtin parser's byte-0 rejects — the sfu ingest
	// default. Never set for sfl's Ingest or when Cfg.Parser is set (the
	// custom parser replaces the builtin wholesale, so its nil check
	// short-circuits the lanes).
	BestEffort   bool
	DestDedup    bool // -od
	DestDedupDir string
	// DryRun (-odr): library mode runs the full parse/dedup/compress pipeline
	// but writes nothing to the library. The would-be archive + sidecars land
	// in the per-run temp dir (auto-cleaned); od_scan reads existing sidecars
	// for dedup and regenerates dirty ones into the same temp dir instead of
	// the library (the run's -od would-be writes never land); -del is
	// suppressed. Stats are identical to a real -od run.
	DryRun bool
	Debug  *DebugLog
	Reject *RejectRecorder
}

// default -zst split granularity, lands ~1.2-1.8 GB compressed/part
// on typical ULP text. -split-zst 0 disables splitting
const defaultZstChunkLines int64 = 100_000_000

const (
	minBuckets         = 64
	maxBuckets         = 4096
	fastPathRAMRatio   = 8     // input < MemAvail/8 enables fast path
	fastPathMinAvailMB = 1_024 // need 1 GiB MemAvail to try
	// small-input fast path only: the single-goroutine loop loses to the
	// worker/bucket pipeline past a few worker-chunks (680 MB: 48.5 s fast
	// path vs 13.9 s bucketed), so bigger jobs go bucketed. 16 MiB keeps
	// tiny inputs on the no-temp-files path.
	maxFastPathInputBytes = 16 * 1024 * 1024

	// FDs reserved for stdio, walks, current input, sink, runtime.
	// effective bucket cap = soft_limit - fdReserve - workers (one input fd
	// per concurrent parser worker, M-07), floored to pow2
	fdReserve = 32
)

// Resolved pipeline params after defaults filled. surfaced to TUI
type Resolved struct {
	Cfg            Config
	TotalInputs    int64
	InputFileCount int
	mem            memInfo
	UseFastPath    bool
	chunkBytes     int64
	BucketCount    int
	// how bucketCount was decided, eg "user (rounded up) (fd-clamped)"
	bucketsSource     string
	Workers           int
	DedupWorkers      int
	TempDir           string
	OutputPaths       []string
	DeletedInputPaths []string
	// Source-history recap metadata is populated by command integration after
	// Resolve so parsed input totals remain scoped to pending files only.
	HistoryChecked int
	HistorySkipped int
	// live phase 0 / sidecar counters, populated when -od set
	OdMetrics *ODMetrics
	// immutable phase 0 outcome for end-of-run recap, nil w/o -od
	OdResult *ODResult
	// OdFailed records a LIBRARY-LOAD failure (dest stat, lock, sidecar
	// scan): the item-64 (a) `Library loaded` badge must sticky-off only on
	// real load failures. Unrelated parse/extract failures cancel the od
	// goroutine and return before these arms are read, so they never set
	// this — a member failing to parse must not hide a loaded library.
	OdFailed bool
	// custom-parser badge text for the TUI header ("" = builtin parser), e.g.
	// "delims '|'" or "rules (12)". LooseIgnored flips a discreet warning.
	ParserDesc   string
	LooseIgnored bool
}

func (r *Resolved) lineParser(m *Metrics) LineParser {
	if r.Cfg.Parser != nil {
		return r.Cfg.Parser
	}
	be := r.Cfg.BestEffort
	if r.Cfg.Debug != nil {
		return diagnosticParser{loose: r.Cfg.Loose, metrics: m, bestEffort: be}
	}
	if be {
		return bestEffortParser{loose: r.Cfg.Loose, metrics: m}
	}
	return defaultParser(r.Cfg.Loose)
}

// fills defaults, decides fast-path eligibility. no I/O beyond stat+meminfo
func Resolve(cfg Config) (*Resolved, error) {
	if len(cfg.Inputs) == 0 {
		return nil, fmt.Errorf("no input files")
	}
	if cfg.Output == "" {
		return nil, fmt.Errorf("output path is required")
	}

	total, err := totalInputBytes(cfg.Inputs)
	if err != nil {
		return nil, err
	}

	mem := readMemInfo()
	cpuCap := runtime.NumCPU()
	if cpuCap < 1 {
		cpuCap = 1
	}

	workers := resolveParserWorkers(cfg.Workers, cpuCap)
	dedup := resolveDedupWorkers(cfg.DedupWorkers, cpuCap)

	chunk := cfg.ChunkBytes
	if chunk <= 0 {
		chunk = shardChunkBytes(total, workers)
	}

	tmp := strings.TrimSpace(cfg.TempDir)
	if tmp == "" {
		absOut, err := filepath.Abs(cfg.Output)
		if err != nil {
			return nil, err
		}
		tmp = filepath.Dir(absOut)
	}

	buckets := cfg.Buckets
	var bucketsSource string
	if buckets <= 0 {
		// -od loads per-bucket dest set into RAM (8 B/key), so
		// feed auxKeyBytes to keep per-worker footprint bounded
		var auxKeyBytes int64
		if cfg.DestDedup {
			auxKeyBytes = EstimateDestKeyBytes(cfg.DestDedupDir, archiveRunID(cfg.RunStamp))
		}
		buckets = chooseBucketCount(total, auxKeyBytes, mem, dedup, minBuckets, maxBuckets)
		bucketsSource = "auto"
	} else {
		bucketsSource = "user"
		// round up to pow2 so worker hot path can mask instead of mod
		if p := int(nextPow2(uint64(buckets))); p > buckets {
			buckets = p
			bucketsSource = "user (rounded up)"
		}
		if buckets > maxBuckets {
			buckets = maxBuckets
		}
		if buckets < 1 {
			buckets = 1
		}
	}

	// FD cap. phase 1 holds B bucket files + one input fd per concurrent
	// parser worker + stdio/inputs/output/reject (~fdReserve). macOS default
	// soft is 256, linux 1024. floor at minBuckets.
	//
	// The worker descriptors are part of the budget (M-07): each of the W
	// parser workers holds its chunk's input file open for the duration of a
	// job, so a setup with B buckets and W > reserve workers needs
	// B + W + reserve descriptors. Subtracting only the fixed reserve let
	// Resolve accept setups (eg 64 buckets, 80 workers under RLIMIT 96) that
	// sharding then failed late with "too many open files". Workers are
	// clamped jointly with buckets so a tight-but-feasible budget keeps
	// running instead of erroring.
	fdClamped := false
	if maxFD, ok := fdlimit.MaxOpenFiles(); ok && maxFD > 0 {
		fdCap := maxFD - fdReserve - workers
		if fdCap < minBuckets {
			// trade parser parallelism for bucket headroom before giving up
			if w := maxFD - fdReserve - minBuckets; w >= 1 && w < workers {
				workers = w
				fdCap = minBuckets
			}
		}
		if fdCap < minBuckets {
			return nil, fmt.Errorf(
				"file descriptor ulimit (%d) is too low; need at least %d. Raise it with `ulimit -n %d` and retry",
				maxFD, minBuckets+fdReserve+1, 1024)
		}
		if buckets > fdCap {
			clamped := largestPow2AtMost(fdCap)
			if clamped < minBuckets {
				clamped = minBuckets
			}
			buckets = clamped
			bucketsSource += " (fd-clamped)"
			fdClamped = true
		}
	}

	// -od safety: if fd-clamp forced B below aux-key floor, trade
	// parallelism for memory so per-worker dest set stays ~256 MiB
	if fdClamped && cfg.DestDedup {
		const perWorkerDestSetCap = int64(256 << 20)
		auxKeyBytes := EstimateDestKeyBytes(cfg.DestDedupDir, archiveRunID(cfg.RunStamp))
		if auxKeyBytes > 0 && buckets > 0 {
			perBucket := auxKeyBytes / int64(buckets)
			if perBucket > 0 {
				workersThatFit := int(perWorkerDestSetCap / perBucket)
				if workersThatFit < 1 {
					workersThatFit = 1
				}
				if workersThatFit < dedup {
					if cfg.Debug != nil {
						cfg.Debug.Event(
							"[od] dedup workers reduced from %d to %d: fd-clamped B=%d × library would exceed per-worker dest-set budget (~%d MiB per bucket)",
							dedup, workersThatFit, buckets, perBucket>>20)
					}
					dedup = workersThatFit
				}
			}
		}
	}

	if err := ensureNoOutputCollision(cfg.Output, cfg.Inputs); err != nil {
		return nil, err
	}

	// -od forces bucketed path, fast path has no notion of per-bucket dest sets
	useFast := !cfg.FastPathOff && !cfg.DestDedup && shouldUseFastPath(total, mem)

	return &Resolved{
		Cfg:            cfg,
		TotalInputs:    total,
		InputFileCount: len(cfg.Inputs),
		mem:            mem,
		UseFastPath:    useFast,
		chunkBytes:     chunk,
		BucketCount:    buckets,
		bucketsSource:  bucketsSource,
		Workers:        workers,
		DedupWorkers:   dedup,
		TempDir:        tmp,
	}, nil
}

// fast path = single in-RAM hashset, when inputs fit comfortably in MemAvail
func shouldUseFastPath(inputBytes int64, mem memInfo) bool {
	avail := mem.effectiveAvailable()
	if inputBytes <= 0 || avail == 0 {
		return false
	}
	if inputBytes > maxFastPathInputBytes {
		return false
	}
	if avail < uint64(fastPathMinAvailMB)*1024*1024 {
		return false
	}
	return uint64(inputBytes) < avail/uint64(fastPathRAMRatio)
}

// AllRejected reports whether parsing rejected input without accepting any.
// Read it only after parsing completes.
func (m *Metrics) AllRejected() bool {
	return m.LinesAccepted.Load() == 0 && m.LinesRejected.Load() > 0
}

// dispatches to fast path or bucketed pipeline
func Run(ctx context.Context, r *Resolved, m *Metrics) error {
	// RR-3.7: every selected input is empty → the run is a no-op. Return
	// before any library interaction (lock acquisition, sidecar scan, dest-key
	// gather) or bucket/sink creation, so a no-op ingest costs nothing
	// regardless of library size. Preserves "no output for zero unique lines".
	// inputsAllEmpty re-verifies sizes so a hand-built Resolved (TotalInputs
	// zero-value with a missing file) falls through to the real error paths.
	if r.TotalInputs == 0 && inputsAllEmpty(r.Cfg.Inputs) {
		return completeEmptyRun(r, m)
	}
	if r.UseFastPath {
		return runFastPath(ctx, r, m)
	}
	return runBucketed(ctx, r, m)
}

// completeEmptyRun finishes a run whose every selected input is empty:
// phases/counters marked complete, no output, no library interaction.
func completeEmptyRun(r *Resolved, m *Metrics) error {
	EnsureDestDedupMetrics(r)
	r.OutputPaths = nil
	if m != nil {
		m.Phase.Store(phaseDone)
	}
	return nil
}

// inputsAllEmpty reports whether every input exists and is zero bytes. Any
// stat failure (missing/unreadable file) reports false so the normal shard
// error paths surface the real problem.
func inputsAllEmpty(inputs []string) bool {
	if len(inputs) == 0 {
		return false
	}
	for _, p := range inputs {
		info, err := os.Stat(p)
		if err != nil || info.Size() != 0 {
			return false
		}
	}
	return true
}

// phase 1 -> phase 2 w/ on-disk shards
func runBucketed(ctx context.Context, r *Resolved, m *Metrics) error {
	EnsureDestDedupMetrics(r)
	// publish phase + chunk totals early so TUI shows non-zero progress
	// while prepareTempDir/bucket creation run. -od enters phase 0 first
	if r.Cfg.DestDedup {
		m.Phase.Store(phasePhase0)
	} else {
		m.Phase.Store(phaseShard)
	}
	chunk := r.chunkBytes
	if chunk <= 0 {
		chunk = defaultChunkBytes
	}
	jobs, err := buildChunkJobs(ctx, r.Cfg.Inputs, chunk, r.Cfg.NoEncodingSniff)
	if err != nil {
		return err
	}
	m.ChunksTotal.Store(int64(len(jobs)))

	// per-run subdir, removed on every return path. orphans from
	// prior crashed runs swept by main so fast path benefits too
	runDir, err := PrepareTempDir(r.TempDir, r.Cfg.RunStamp)
	if err != nil {
		return err
	}
	defer RemoveTreeLogged(runDir)
	// force-exit safety net: 2nd Ctrl-C bypasses deferred RemoveAll,
	// cleanup registry surfaces this path to the user
	RegisterCleanupPath(runDir)
	r.Cfg.Debug.Event("runDir: %s", runDir)

	// dry-run uses a discard sink (see newLineSink), so Cfg.Output is never
	// written and the library dir is never touched — no temp redirect needed.

	stopDbg := startDebugProgress(ctx, r.Cfg.Debug, m, r.OdMetrics)
	defer stopDbg()

	// phase 0 (-od): discover prior archives, regen missing/stale sidecars
	// (legacy v2/v3 sidecars regenerate too — they carry no archive-identity
	// binding, H-21; no in-place upgrade ever runs). dedup reads each
	// bucket's library keys directly from these sidecars (no per-run routing
	// into scratch).
	//
	// Runs CONCURRENTLY with shard so the cold-run regen cost overlaps
	// input parsing; we block on it only before dedup, the first step that needs
	// the sidecars. destSidecars / r.odResult / odErr are written by the
	// goroutine and read after <-odDone (channel close = happens-before).
	var destSidecars []string
	var odErr error
	// library lock: serialize phase-0 (orphan sweep, sidecar regen)
	// and the final output commit for this library directory. Acquired inside
	// the OD goroutine (before runODScan starts mutating), held until the
	// outputs commit; release is deferred below. Dry-run takes a shared lock
	// and never creates the lock file, so a preview stays fully non-mutating.
	//
	// libLock is written by the goroutine and read only after <-odDone
	// (channel close = happens-before).
	var libLock *libraryLock
	var libLockErr error
	odDone := make(chan struct{})
	odRunning := false
	odCtx, odCancel := context.WithCancel(ctx)
	defer odCancel()
	defer func() { libLock.release() }() // closure: reads libLock after <-odDone
	if r.Cfg.DestDedup {
		// fail fast on a bad dest dir BEFORE shard does work — the scan now runs
		// concurrently, so a missing/non-dir would otherwise surface only after
		// shard wasted effort. Dry-run relaxes this ONE case: a missing library
		// is treated as empty (everything the run produces is "new"), so a user
		// can preview against a not-yet-existing library path. Any other stat
		// failure (permission denied, I/O error) is a real error even under
		// dry-run — an inaccessible library is NOT an empty one, or the preview
		// would silently report "all new" over a library it never read.
		if fi, statErr := os.Stat(r.Cfg.DestDedupDir); statErr != nil {
			if !r.Cfg.DryRun || !errors.Is(statErr, fs.ErrNotExist) {
				r.OdFailed = true
				return fmt.Errorf("od-scan: dest dir: %w", statErr)
			}
			r.Cfg.Debug.Event("[odr] dry-run: dest dir absent, treating as empty library: %s", r.Cfg.DestDedupDir)
		} else if !fi.IsDir() {
			if !r.Cfg.DryRun {
				r.OdFailed = true
				return fmt.Errorf("od-scan: dest dir: %s is not a directory", r.Cfg.DestDedupDir)
			}
			r.Cfg.Debug.Event("[odr] dry-run: dest not a dir, treating as empty library: %s", r.Cfg.DestDedupDir)
		} else {
			odRunning = true
			m.Phase.Store(phaseShard) // OD frame stacks below the shard frame
			go func() {
				defer close(odDone)
				lk, err := acquireLibraryLock(odCtx, r.Cfg.DestDedupDir, r.Cfg.DryRun, !r.Cfg.DryRun, r.Cfg.Debug)
				if err != nil {
					libLockErr = fmt.Errorf("library lock: %w", err)
					return
				}
				libLock = lk
				odRes, err := runODScan(odCtx, odConfig{
					Dest:         r.Cfg.DestDedupDir,
					CurrentRunID: archiveRunID(r.Cfg.RunStamp),
					Buckets:      r.BucketCount,
					TempDir:      runDir,
					Workers:      r.Workers,
					DryRun:       r.Cfg.DryRun,
					Debug:        r.Cfg.Debug,
				}, r.OdMetrics)
				if err != nil {
					odErr = err
					return
				}
				r.OdResult = odRes
				destSidecars = odRes.DestSidecarPaths
			}()
		}
	}

	tShard := time.Now()
	if r.Cfg.Debug != nil {
		r.Cfg.Debug.Printf("PHASE shard START\n")
		r.Cfg.Debug.Flush()
	}
	res, err := shard(ctx, shardConfig{
		inputs:     r.Cfg.Inputs,
		jobs:       jobs,
		tempDir:    runDir,
		buckets:    r.BucketCount,
		workers:    r.Workers,
		chunkBytes: r.chunkBytes,
		noURI:      r.Cfg.NoURI,
		parser:     r.lineParser(m),
		reject:     r.Cfg.Reject,
	}, m)
	if err != nil {
		if odRunning { // stop the -od scan and drain before returning
			odCancel()
			<-odDone
		}
		return fmt.Errorf("shard: %w", err)
	}
	if r.Cfg.Debug != nil {
		r.Cfg.Debug.printfPhase("PHASE shard END", time.Since(tShard))
	}

	// block on phase 0 before dedup (first step that needs the library sidecars).
	// parsing done but library prep still running → switch to phasePhase0 so
	// the TUI shows LIBRARY PREP instead of a frozen [1/2 PARSING] bar.
	if odRunning {
		if odPhaseInFlight(r.OdMetrics) {
			m.Phase.Store(phasePhase0)
		}
		<-odDone
		if libLockErr != nil {
			r.OdFailed = true
			return fmt.Errorf("od-scan: %w", libLockErr)
		}
		if odErr != nil {
			r.OdFailed = true
			return fmt.Errorf("od-scan: %w", odErr)
		}
	}

	if m.AllRejected() {
		// There are no records to match. Preserve the final parser snapshot
		// for the caller's outcome without advertising dedup or success.
		r.OutputPaths = nil
		m.Phase.Store(phaseShard)
		return ctx.Err()
	}

	m.Phase.Store(phaseDedup)
	tDedup := time.Now()
	if r.Cfg.Debug != nil {
		r.Cfg.Debug.Printf("PHASE dedup START\n")
		r.Cfg.Debug.Flush()
	}

	sink, err := newLineSink(r)
	if err != nil {
		return err
	}
	// transactional output: temps are staged under unique same-directory
	// names; any failure after this point aborts them (pre-existing finals
	// stay untouched) and success commits via atomic rename.
	finalized := false
	defer func() {
		if !finalized {
			_ = sink.abort()
		}
	}()

	nBucket := len(res.bucketPaths)
	if nBucket == 0 {
		if r.Cfg.Debug != nil {
			r.Cfg.Debug.printfPhase("PHASE dedup END (no buckets to process)", time.Since(tDedup))
		}
		// zero buckets → zero unique lines: seal the staged temps (so a
		// sidecar writer mid-flight is closed) and abort. Nothing is
		// published, so a pre-existing output with the same name survives.
		if err := sink.seal(); err != nil {
			return fmt.Errorf("sink seal: %w", err)
		}
		if err := sink.abort(); err != nil {
			return fmt.Errorf("sink abort: %w", err)
		}
		finalized = true
		r.OutputPaths = nil
		m.Phase.Store(phaseDone)
		return nil
	}

	// sum bucket file sizes so dedup bar advances at byte granularity.
	// stat fail = bytesTotal stays 0, renderer falls back to bucketsDone ratio
	var bucketBytes int64
	for _, p := range res.bucketPaths {
		if fi, err := os.Stat(p); err == nil {
			bucketBytes += fi.Size()
		}
	}
	m.BucketsBytesTotal.Store(bucketBytes)

	if _, err := dedup(ctx, dedupConfig{
		bucketPaths:  res.bucketPaths,
		destSidecars: destSidecars,
		odMetrics:    r.OdMetrics,
		workers:      r.DedupWorkers,
	}, sink, m); err != nil {
		return fmt.Errorf("dedup: %w", err)
	}
	if r.Cfg.Debug != nil {
		r.Cfg.Debug.printfPhase("PHASE dedup END", time.Since(tDedup))
	}

	// seal the sink: archive bytes finalized + sidecars staged, nothing
	// published yet. sinkOutputPaths only authoritative post-commit
	if err := sink.seal(); err != nil {
		return fmt.Errorf("sink seal: %w", err)
	}
	// a 0-unique run publishes nothing: the staged temps are dropped and any
	// pre-existing output with the same name survives untouched.
	if m.LinesUnique.Load() == 0 {
		if err := sink.abort(); err != nil {
			return fmt.Errorf("sink abort: %w", err)
		}
		finalized = true
		r.OutputPaths = nil
		m.Phase.Store(phaseDone)
		return nil
	}
	// commit publishes archive + sidecars atomically; from here the run owns
	// the final outputs
	if err := sink.commit(); err != nil {
		return fmt.Errorf("sink commit: %w", err)
	}
	finalized = true
	r.OutputPaths = sinkOutputPaths(sink)

	if r.Cfg.DestDedup && r.Cfg.Debug != nil {
		for _, p := range r.OutputPaths {
			hdr, err := readSidecarHeader(sidecarPathForArchive(p))
			if err != nil {
				r.Cfg.Debug.Event("[od] inline sidecar: path=%s read err=%v", filepath.Base(p), err)
				continue
			}
			r.Cfg.Debug.Event("[od] inline sidecar: path=%s keys=%d", filepath.Base(p), hdr.keyCount)
		}
	}

	m.Phase.Store(phaseDone)
	return nil
}

// single-goroutine read+parse+dedup, in-RAM hashset, skips shards
func runFastPath(ctx context.Context, r *Resolved, m *Metrics) error {
	stopDbg := startDebugProgress(ctx, r.Cfg.Debug, m, nil)
	defer stopDbg()

	m.Phase.Store(phaseShard) // single phase, reuse SHARDING label
	if m != nil {
		m.ChunksTotal.Store(int64(len(r.Cfg.Inputs)))
		m.BucketsTotal.Store(1)
	}

	tFast := time.Now()
	if r.Cfg.Debug != nil {
		r.Cfg.Debug.Printf("PHASE fastpath START (single-phase read+dedup)\n")
		r.Cfg.Debug.Flush()
	}

	sink, err := newLineSink(r)
	if err != nil {
		return err
	}
	// transactional output: same staging lifecycle as the bucketed path.
	finalized := false
	defer func() {
		if !finalized {
			_ = sink.abort()
		}
	}()

	// seen maps each 64-bit dedup key to the strong identity of its first-seen
	// record; collided additionally holds EVERY strong identity seen under a
	// collided key (a 64-bit hit alone is not proof of duplication — exact
	// xxHash64 collisions are constructible, review C-02). A repeat of ANY
	// retained identity dedups; a genuinely new identity under a collided key
	// is emitted (an over-count, never a loss).
	seen := make(map[uint64][dedupStrongIDLen]byte, 1<<16)
	collided := map[uint64]map[[dedupStrongIDLen]byte]struct{}{}
	// shared per-run state, single goroutine = no sync needed
	br := bufio.NewReaderSize(nil, defaultReadBufBytes)
	lf := newLineFormatter()

	for _, p := range r.Cfg.Inputs {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if err := fastPathFile(ctx, p, seen, collided, sink, br, lf, r.Cfg.NoURI, r.lineParser(m), r.Cfg.NoEncodingSniff, m, r.Cfg.Reject); err != nil {
			return err
		}
		if m != nil {
			m.ChunksDone.Add(1)
		}
	}

	if m != nil {
		m.BucketsDone.Store(1)
	}
	if err := sink.seal(); err != nil {
		return fmt.Errorf("sink seal: %w", err)
	}
	// a 0-unique run publishes nothing; a pre-existing output survives.
	if m.LinesUnique.Load() == 0 {
		if err := sink.abort(); err != nil {
			return fmt.Errorf("sink abort: %w", err)
		}
		finalized = true
		r.OutputPaths = nil
	} else {
		if err := sink.commit(); err != nil {
			return fmt.Errorf("sink commit: %w", err)
		}
		finalized = true
		r.OutputPaths = sinkOutputPaths(sink)
	}
	if r.Cfg.Debug != nil {
		r.Cfg.Debug.printfPhase("PHASE fastpath END", time.Since(tFast))
	}
	m.Phase.Store(phaseDone)
	return nil
}

// streams one file, writes first-seen records. shared map/sink/reader/lf
// across files so hot loop is alloc-free after warmup. BOM sniff routes
// UTF-16 via transform.Reader so loop sees UTF-8
func fastPathFile(ctx context.Context, path string, seen map[uint64][dedupStrongIDLen]byte, collided map[uint64]map[[dedupStrongIDLen]byte]struct{}, sink lineSink, br *bufio.Reader, lf *lineFormatter, noURI bool, p LineParser, noEncodingSniff bool, m *Metrics, rr *RejectRecorder) error {
	absPath, aerr := filepath.Abs(path)
	if aerr != nil {
		absPath = path
	}
	// M01 per-source outcome: resolve once per file, outside the line loop.
	var srcOut *sourceOutcome
	if m != nil {
		srcOut = m.sourceOutcomeFor(absPath)
	}

	// a shared .zst input always parses as stored credential lines with the
	// trusted-archive decoder — custom parsers and -loose are raw-.txt
	// concerns and must not reinterpret another library's records
	if isZstInput(path) {
		p = storedLineParser{}
	}
	enc, bomBytes := encUTF8, 0
	if !noEncodingSniff && !isZstInput(path) {
		var err error
		enc, bomBytes, err = sniffEncoding(path)
		if err != nil {
			return err
		}
	}

	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	if bomBytes > 0 {
		if _, err := io.CopyN(io.Discard, f, int64(bomBytes)); err != nil {
			return err
		}
	}

	var src io.Reader = f
	var counter *countingReader
	if enc == encUTF16LE || enc == encUTF16BE {
		counter = &countingReader{r: f}
		src = wrapReader(counter, enc)
	}
	if isZstInput(path) {
		// shared .zst input: decode at the reader wrap site (raw source
		// bytes are counted, the regen path's documented denominator)
		counter = &countingReader{r: f}
		dec, derr := newZstInputReader(counter, path)
		if derr != nil {
			return derr
		}
		defer dec.Close()
		src = dec
	}
	br.Reset(src)
	var lineNum int64
	for {
		var rawBefore int64
		if counter != nil {
			rawBefore = counter.n.Load()
		}
		line, consumed, tooLong, rerr := readBoundedLine(br, maxInputLineBytes)
		if consumed > 0 {
			// lineNum references PHYSICAL source lines: every consumed
			// record — blank lines included — advances it, so a reject row
			// names the line a reader would count (LinesRead keeps its
			// non-empty semantics below).
			lineNum++
			// coarse cancel cadence (~every 256 consumed lines): a Ctrl+C
			// mid-parse aborts the run like the bucketed shard loop;
			// between-files checks in runFastPath already cover the gaps
			if lineNum&255 == 0 && ctx.Err() != nil {
				return ctx.Err()
			}
			if m != nil {
				if counter != nil {
					m.BytesRead.Add(counter.n.Load() - rawBefore)
				} else {
					m.BytesRead.Add(consumed)
				}
			}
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
					rr.Record(absPath, strconv.FormatInt(lineNum, 10), "<line too long>")
				}
			} else {
				trimmed := strings.TrimRight(line, "\r\n")
				if trimmed != "" {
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
							// A named reject reason (password>64) gets its own
							// counter and a tagged -debug-reject line instead
							// of generic malformed.
							if m != nil {
								m.LinesPasswordTooLong.Add(1)
							}
							if srcOut != nil {
								srcOut.rejTagged.Add(1)
							}
							if rr != nil {
								rr.RecordTagged(absPath, strconv.FormatInt(lineNum, 10), tag, trimmed)
							}
						} else {
							if m != nil {
								m.LinesMalformed.Add(1)
							}
							if srcOut != nil {
								srcOut.rejMalformed.Add(1)
							}
							if rr != nil {
								rr.Record(absPath, strconv.FormatInt(lineNum, 10), trimmed)
							}
						}
					} else {
						out, repr := lf.FormatRecordStableLine(host, url, login, password, noURI)
						if !repr {
							// Parsed, but no stored form round-trips to its
							// key: count as rejected BEFORE the accept tick
							// and the seen insert. Ticking accepted first
							// (and undoing it only on the first copy) let a
							// repeated key dodge the representability check
							// entirely, so an all-unrepresentable input
							// exited 0, recorded history, and -del destroyed
							// the only copy.
							if m != nil {
								m.LinesRejected.Add(1)
								m.LinesUnrepresentable.Add(1)
							}
							if srcOut != nil {
								srcOut.rejected.Store(true)
								srcOut.rejUnrepresentable.Add(1)
							}
							if rr != nil {
								rr.Record(absPath, strconv.FormatInt(lineNum, 10), trimmed)
							}
						} else {
							if m != nil {
								m.LinesAccepted.Add(1)
							}
							if srcOut != nil {
								srcOut.accepted.Store(true)
							}
							h, id := lf.HashKeyStrong(host, login, password)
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
								// A constructible xxHash64 collision between
								// distinct credentials: every distinct
								// identity under the key is emitted (never
								// dropped on hash alone), repeats dedup.
							} else {
								seen[h] = id
							}
							if err := sink.writeBatch(out, 1, m); err != nil {
								return err
							}
						}
					}
				}
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				// the foreign-archive validity gate is a .zst-only concern:
				// plain .txt sources keep their all-rejected exit-4 class
				if isZstInput(path) {
					return zstRefuseIfForeign(chunkJob{path: path, enc: encZstd}, srcOut)
				}
				return nil
			}
			if isZstInput(path) {
				return zstReadError(path, rerr)
			}
			return rerr
		}
	}
}

// sum of file sizes, err if any stat fails
func totalInputBytes(inputs []string) (int64, error) {
	var total int64
	for _, p := range inputs {
		info, err := os.Stat(p)
		if err != nil {
			return 0, err
		}
		total += info.Size()
	}
	return total, nil
}

// resolves path to sorted list of .txt files. file = must end .txt,
// dir = recursive walk. stdin "-" rejected explicitly (no streaming path)
func CollectInputs(path string) ([]string, error) {
	return CollectInputsEx(path, false)
}

// CollectInputsExDangling is CollectInputsEx with the fail-open dangling
// symlink skip (qa-bench item 119 row 3): a candidate entry that is a
// symlink to a nonexistent target is DROPPED and reported in the dangling
// list instead of failing the whole run at the later totalInputBytes stat
// ("config: stat …: no such file or directory"). Only ENOENT drops; every
// other stat error on a symlink (ELOOP, unreadable ancestor) keeps today's
// fatal path, and non-symlink candidates are untouched. Valid out-of-tree
// symlinks still resolve and ingest (os.Stat succeeds), symlinked dirs and
// symlink loops keep their exact pre-change behavior.
func CollectInputsExDangling(path string, sharedZst bool) (files []string, dangling []string, err error) {
	files, err = CollectInputsEx(path, sharedZst)
	if err != nil {
		return nil, nil, err
	}
	kept := make([]string, 0, len(files))
	for _, p := range files {
		info, serr := os.Lstat(p)
		if serr == nil && info.Mode()&os.ModeSymlink != 0 {
			if _, reserr := os.Stat(p); reserr != nil && errors.Is(reserr, os.ErrNotExist) {
				dangling = append(dangling, p)
				continue
			}
		}
		kept = append(kept, p)
	}
	return kept, dangling, nil
}

// isCandidateInputExt reports whether p has an input-candidate extension for
// the given feature set: .txt always; .zst only when shared-zst ingest is
// enabled (opt-in sharing of another library's ingest archives).
func isCandidateInputExt(p string, sharedZst bool) bool {
	ext := strings.EqualFold
	switch {
	case ext(filepath.Ext(p), ".txt"):
		return true
	case sharedZst && ext(filepath.Ext(p), ".zst"):
		return true
	}
	return false
}

// CollectInputsEx is CollectInputs with the shared-zst opt-in. sharedZst
// false is byte-identical to CollectInputs (the .txt-only discovery, the
// exact error strings, and the sort order); true admits .zst entries as
// ingest candidates beside .txt (the enabled feature refuses a non-SnowFast
// .zst later, so nothing is silently ignored). stdin "-" is rejected the
// same way; dir = recursive walk with the quarantine-dir skip.
func CollectInputsEx(path string, sharedZst bool) ([]string, error) {
	if path == "-" {
		return nil, fmt.Errorf("stdin not supported; pass a file or directory")
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		if !isCandidateInputExt(path, sharedZst) {
			return nil, fmt.Errorf("input file must end in .txt: %s", path)
		}
		return []string{path}, nil
	}
	files := make([]string, 0, 64)
	// WalkDir does not descend into a symlinked root; resolve it once so
	// a dir symlink as the input root discovers. Walk entries untouched.
	err = filepath.WalkDir(discover.WalkRoot(path, info), func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if history.IsQuarantineDirName(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if isCandidateInputExt(p, sharedZst) {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no .txt files found under: %s", path)
	}
	sort.Strings(files)
	return files, nil
}

// resolveParserWorkers picks the phase-1 parser goroutine count. An explicit
// positive flag wins; otherwise it scales with the box's cores (no hard cap,
// so stronger machines aren't throttled to 8). cpu is the detected core count.
func resolveParserWorkers(flag, cpu int) int {
	if flag > 0 {
		return flag
	}
	return clampInt(cpu, 1, cpu)
}

// resolveDedupWorkers picks the phase-2 dedup goroutine count. Each dedup
// worker holds a bucket's dest set in RAM, so it keeps the half-cores ratio,
// but the ceiling grows with cores instead of a fixed 4.
func resolveDedupWorkers(flag, cpu int) int {
	if flag > 0 {
		return flag
	}
	return clampInt(cpu/2, 1, cpu)
}

func clampInt(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

// rejects output==input. dedup truncates the file mid-run otherwise,
// user loses data on re-run. pathident.SameFile catches symlinks/case folds
func ensureNoOutputCollision(output string, inputs []string) error {
	absOut, err := filepath.Abs(output)
	if err != nil {
		return err
	}
	absOut = filepath.Clean(absOut)
	for _, in := range inputs {
		absIn, err := filepath.Abs(in)
		if err != nil {
			return err
		}
		absIn = filepath.Clean(absIn)
		if absIn == absOut {
			return fmt.Errorf("output path collides with an input file: %s", absOut)
		}
		same, sErr := pathident.SameFile(absOut, absIn)
		if sErr == nil && same {
			return fmt.Errorf("output path collides with an input file: %s", absOut)
		}
	}
	return nil
}
