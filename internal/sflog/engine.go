package sflog

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"crypto/sha256"

	"github.com/cespare/xxhash/v2"
	"github.com/snowx-dev/SnowFastULP/internal/discover"
	"github.com/snowx-dev/SnowFastULP/internal/fileabort"
	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// errPasswordNotFound marks an archive that no password candidate could open.
var errPasswordNotFound = errors.New("password not found")

// errMissingFirstVolume marks an orphaned multi-volume part (a RAR continuation
// or a raw byte-split ".NNN"/".part.NN" part) whose set head is absent.
var errMissingFirstVolume = errors.New("first part of the set not found (.zip/.7z .001 or .part.00 head / name.part1.rar)")

// callbackGuard converts a panic inside an integration callback (Engine Debug,
// Engine OnIssue, EnvCopier error handler) into a run error. Untrusted hooks
// must never take down a worker goroutine: the first panic is recorded once as
// a wrapped error and the cancel func fires so the run stops producing output;
// every later callback invocation becomes a no-op. A non-nil error is a RUN
// failure — never an archive parse issue — so callers keep all sources out of
// -del.
type callbackGuard struct {
	mu     sync.Mutex
	runErr error
	cancel func()
}

func newCallbackGuard(cancel func()) *callbackGuard {
	return &callbackGuard{cancel: cancel}
}

// failed reports whether a callback already panicked.
func (g *callbackGuard) failed() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runErr != nil
}

// callbackErr returns the recorded callback panic error, or nil.
func (g *callbackGuard) callbackErr() error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runErr
}

// run invokes fn under panic recovery. When the guard already failed, fn is
// not invoked at all. The first panic records "sflog: <name> callback panic:
// <value>" and fires the cancel func.
func (g *callbackGuard) run(name string, fn func()) {
	if g == nil || fn == nil || g.failed() {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			g.mu.Lock()
			if g.runErr == nil {
				g.runErr = fmt.Errorf("sflog: %s callback panic: %v", name, r)
				if g.cancel != nil {
					g.cancel()
				}
			}
			g.mu.Unlock()
		}
	}()
	fn()
}

// perKindIssueCap bounds how many concrete example paths we keep per issue kind
// for the summary; the integer counters stay exact regardless. Keeping a budget
// per kind ensures important kinds (e.g. password-not-found) always get
// examples even when another kind is far more frequent.
const perKindIssueCap = 10

// Engine streams credentials from a discovered worklist through a worker pool
// into a single fan-in writer that deduplicates and writes ULP lines. Memory is
// bounded: workers parse in parallel, the writer keeps only a uint64 hash set.
type Engine struct {
	Workers   int
	NoURI     bool
	Loose     bool // select the shared high-recall parser for raw and emitted records
	Passwords []string
	// winner is the run-shared sticky password slot: the last password that
	// opened an archive is tried first by every later archive. Zero value is
	// ready to use; shared by all workers through extractCtx.winner.
	winner   runWinner
	Progress *Progress
	Debug    func(format string, args ...any)
	// OnIssue, when set, is called once for every issue as it happens — before
	// the summary's per-kind cap — so a caller can stream a complete,
	// untruncated issue log. Invoked concurrently from workers; the sink guards
	// its own state.
	OnIssue func(path string, kind IssueKind, err error)
	// DedupKey (optional) maps a formatted ULP line to the canonical library
	// dedup key (host:login:password) plus the strong 128-bit identity of the
	// same preimage. When set, the writer dedups on it instead of the whole
	// line, so sfl's "unique" count means the same thing the library (and
	// sfu) mean — path-only variants of the same credential collapse here
	// instead of surviving extraction only to be merged at ingest. The
	// identity rides each key so an exact 64-bit collision between two
	// distinct credentials no longer silently drops one (review C-06): a
	// repeat of any retained identity dedups, a distinct identity under a
	// collided key is emitted. nil hashes the whole line (path-sensitive),
	// used by direct/test callers with no library.
	DedupKey func(line string) (uint64, [16]byte, bool)
	// TempDir is where nested archive members are spilled before being recursed
	// into. "" falls back to the system temp dir.
	TempDir string
	// EnvCopier (optional) copies allowlisted env/key files to a side directory.
	// nil disables -env entirely.
	EnvCopier *EnvCopier
	// CookieFilter (optional) turns on -cookies sidecar collection: cookie TSV
	// members whose domain column matches are accumulated in a shared sink,
	// readable after Run via CookieRows/CookieVictims. nil disables the
	// feature entirely (cookie members are ignored). Set BEFORE Run.
	CookieFilter *CookieDomainFilter
	// cookieSink is allocated by Run when CookieFilter is set; the pointer
	// rides extractCtx so nested levels aggregate into the same sink.
	cookieSink *cookieSink
	EnvMaxLen  int64
	// FollowedByIngest tells Run to leave the tracker in the extract phase
	// instead of flipping to Done, so an -od caller can hand straight off to the
	// ingest phase without a transient "COMPLETE" frame.
	FollowedByIngest bool
	History          history.Store
	// DeferDownloads (monitor units only, 2026-12-01 owner ruling) defers a
	// unit whose file is still being written: its failure is not recorded at
	// all — no issue (so neither issues surface carries a line that a
	// completed download would contradict), no counters, no UnitIssue — and
	// OK stays false so the monitor loop still treats the unit as
	// un-ingested and re-approves it once the file stops changing. One-shot
	// runs keep reporting the failure.
	DeferDownloads bool

	// extractSem is the engine-wide extraction budget (cap = worker count),
	// allocated in Run. Every worker holds one slot while processing an item;
	// when a worker parks to fan a big zip's members out through the same
	// semaphore it releases its slot first, so the members reuse that freed core
	// and total in-flight extraction work never exceeds the worker count (no 2x
	// oversubscription). nil until Run sets it.
	extractSem chan struct{}

	// cb guards this run's integration callbacks against panics; nil outside
	// Run (nil-safe methods).
	cb *callbackGuard
}

// cbDebug routes an integration debug callback through the run's panic guard:
// a panicking hook becomes a run error instead of killing the worker goroutine.
func (e *Engine) cbDebug(format string, args ...any) {
	dbg := e.Debug
	if dbg == nil {
		return
	}
	e.cb.run("debug", func() { dbg(format, args...) })
}

type workKind int

const (
	kindFile workKind = iota
	kindArchive
	// kindEnvCopy is a loose env/key file discovered under -env: copied to the
	// side directory, never ULP-parsed.
	kindEnvCopy
	// kindTelegramCopy is a loose Telegram tdata folder discovered under -env:
	// copied whole into the side directory, never ULP-parsed.
	kindTelegramCopy
)

// assemblyKind tells processArchive how a multi-part archive item's volumes
// combine into one logical archive.
type assemblyKind int

const (
	assemblySingle     assemblyKind = iota // path is the whole archive (volumes unused)
	assemblyRarVolumes                     // .partN.rar set, read via rardecode.OpenReader
	assemblySplitParts                     // raw byte-split (.zip.NNN/.7z.NNN), read via a concatenated reader
)

type workItem struct {
	path   string
	kind   workKind
	weight int64
	logKey string // identifies the parent "log" unit this item belongs to
	// volumes, when len > 1, holds the ordered on-disk parts of a multi-part
	// set (path is volumes[0]); assembly says how to combine them. Empty for
	// ordinary single-file archives.
	volumes  []string
	assembly assemblyKind
	// missingFirstVolume marks an orphaned continuation part (e.g. a stray
	// .part2.rar with no .part1.rar, or an incomplete .zip.NNN set); it is
	// reported as a skip rather than opened. Its volumes carry the exact
	// parts present on disk so the history fingerprint covers the full
	// on-disk membership — never for extraction (the skip guard fires
	// first), so completing the set changes the identity and the completed
	// set is processed normally.
	missingFirstVolume bool
	// missingParts, set alongside missingFirstVolume for a GAPPED split set
	// (the head exists, a middle part is gone), names the exact missing
	// files so the issue can say which part to restore; empty for the
	// orphan case, which keeps the generic missing-head wording.
	missingParts []string
	// duplicateParts, set alongside missingFirstVolume for a split set whose
	// membership carries TWO spellings of one part index (01.4: ".zip.01"
	// and ".zip.001" both parse as index 1), names the colliding files so
	// the issue can say the membership is ambiguous instead of missing.
	duplicateParts   []string
	historyCandidate history.Candidate
}

// accum holds the concurrent-safe counters and result/issue lists shared by the
// worker goroutines. The writer owns emitted/duplicate/credential counts.
type accum struct {
	filesScanned      atomic.Int64
	archivesScanned   atomic.Int64
	skippedFiles      atomic.Int64
	skippedArchives   atomic.Int64
	passwordNotFound  atomic.Int64
	parseErrors       atomic.Int64
	credentialRejects atomic.Int64
	openErrors        atomic.Int64
	readErrors        atomic.Int64
	noULP             atomic.Int64
	missingVolumes    atomic.Int64
	ambiguityTotal    atomic.Int64
	ambiguityPath     atomic.Int64
	ambiguityPort     atomic.Int64

	mu      sync.Mutex
	issues  []Issue
	results []SourceResult
	// rejects counts per-credential emit-gate rejections per source member
	// (path → reason → count). DEBUG material only — populated when
	// Engine.Debug != nil and summarized as ONE line per member at run end
	// (2026-11-30 owner ruling: per-credential rejects never reach the
	// issues stream).
	rejects map[string]map[string]int64
	// onIssue mirrors Engine.OnIssue: an uncapped per-issue tee (may be nil).
	onIssue func(path string, kind IssueKind, err error)

	// logRemaining counts unprocessed items per log unit; when a log's last
	// item finishes, the log is counted done. Guarded by logMu.
	logMu        sync.Mutex
	logRemaining map[string]int
}

func (a *accum) addAmbiguityCounts(c AmbiguityCounts) {
	a.ambiguityTotal.Add(int64(c.Total))
	a.ambiguityPath.Add(int64(c.PathOrPassword))
	a.ambiguityPort.Add(int64(c.PortOrLogin))
}
func (a *accum) ambiguityCallback(enabled bool) func(AmbiguityCounts) {
	if !enabled {
		return nil
	}
	return a.addAmbiguityCounts
}

// finishLog decrements the item count for a log unit and reports whether that
// was the unit's final item (so the caller can bump the completed-log count).
func (a *accum) finishLog(key string) bool {
	a.logMu.Lock()
	n := a.logRemaining[key] - 1
	a.logRemaining[key] = n
	a.logMu.Unlock()
	return n == 0
}

func (a *accum) addIssue(path string, kind IssueKind, err error) {
	a.mu.Lock()
	n := 0
	for i := range a.issues {
		if a.issues[i].Kind == kind {
			n++
		}
	}
	if n < perKindIssueCap {
		a.issues = append(a.issues, Issue{Path: path, Kind: kind, Err: err})
	}
	a.mu.Unlock()
	// Tee every issue (not just the capped examples) to the streaming sink,
	// outside the lock so file I/O never serializes the workers on a.mu.
	if a.onIssue != nil {
		a.onIssue(path, kind, err)
	}
}

// addCredentialReject counts one emit-gate rejection for its source member.
// reason comes from the reject error's stable suffix ("password>64" vs
// "malformed", engine.go formatCredentialWith).
func (a *accum) addCredentialReject(path string, reason string) {
	a.mu.Lock()
	if a.rejects == nil {
		a.rejects = make(map[string]map[string]int64)
	}
	if a.rejects[path] == nil {
		a.rejects[path] = make(map[string]int64)
	}
	a.rejects[path][reason]++
	a.mu.Unlock()
}

// emitRejectSummary writes ONE aggregated line per member with rejected
// credentials (2026-11-30 owner ruling: "N credentials rejected:
// malformed=X, password>64=Y" — the rejects themselves are debug material,
// never issue-stream lines). Sorted for reproducible logs.
func (a *accum) emitRejectSummary(cbDebug func(format string, args ...any)) {
	a.mu.Lock()
	paths := make([]string, 0, len(a.rejects))
	for p := range a.rejects {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	type row struct {
		path    string
		reasons map[string]int64
	}
	rows := make([]row, len(paths))
	for i, p := range paths {
		rows[i] = row{p, a.rejects[p]}
	}
	a.rejects = nil
	a.mu.Unlock()
	for _, r := range rows {
		cbDebug("member %s: %d credentials rejected: malformed=%d, password>64=%d",
			r.path,
			r.reasons["malformed"]+r.reasons["password>64"],
			r.reasons["malformed"], r.reasons["password>64"])
	}
}

func (a *accum) addResult(path string, isArchive, ok, hadIssue, hadStorage, historyComplete bool, unitIssue *Issue) {
	// Scan-time identity anchor (07.6): captured outside the lock; zero when
	// the stat fails, which simply leaves the source on its candidate anchor.
	id := newSourceID(path)
	a.mu.Lock()
	a.results = append(a.results, SourceResult{Path: path, IsArchive: isArchive, OK: ok, HadIssue: hadIssue, HadStorageIssue: hadStorage, HistoryComplete: historyComplete, ScanID: id, UnitIssue: unitIssue})
	a.mu.Unlock()
}

// addDeferredResult records a still-downloading deferral (2026-12-01 owner
// ruling): OK=false so the unit stays un-ingested, no issue, and
// DownloadDeferred set so the cmd layer drops the stale prepare-time
// candidate from the history commit's validation (the file changed mid-run;
// validating it would abort the whole commit) while HistoryComplete=false
// records no seen-only row. Re-approval happens next poll.
func (a *accum) addDeferredResult(path string, isArchive bool) {
	id := newSourceID(path)
	a.mu.Lock()
	a.results = append(a.results, SourceResult{Path: path, IsArchive: isArchive, DownloadDeferred: true, ScanID: id})
	a.mu.Unlock()
}

// addGateRejectedResult records the M01-equivalent lane (owner ruling 2
// harmonize): the parse ran and every line was gate-rejected — the result
// carries AllGateRejected so the cmd layer records rejected-seen, never
// completed.
func (a *accum) addGateRejectedResult(path string, historyComplete bool) {
	id := newSourceID(path)
	a.mu.Lock()
	a.results = append(a.results, SourceResult{Path: path, OK: true, HadIssue: true, HistoryComplete: historyComplete, ScanID: id, AllGateRejected: true})
	a.mu.Unlock()
}

func (a *accum) snapshotResults() []SourceResult {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]SourceResult, len(a.results))
	copy(out, a.results)
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// HistoryPreparation is the precomputed result of an engine run's discovery
// and history check: the pending work list, the history hits, and the check
// counters. It is produced by PrepareHistory and consumed by RunPrepared, so
// a frontend can render the checking phase on the inline pre-pass bar before
// its live monitor starts. The zero value is not usable; always come from
// PrepareHistory.
type HistoryPreparation struct {
	items      []workItem
	hits       []SourceResult
	checked    int
	skipped    int
	identities []history.Identity // fingerprinted unit identities (ruling-2 lane)
}

// Skipped reports how many sources history marked complete at prepare time
// (frontend-facing: the ingest TUI shows the count in the header badge slot).
func (p HistoryPreparation) Skipped() int { return p.skipped }

// HitResults returns a copy of the history-hit SourceResults from prepare
// (each carrying HistoryCandidate.Paths for exact-source deletion). The
// returned slice is safe for the caller to retain; mutating it does not
// affect the preparation.
func (p HistoryPreparation) HitResults() []SourceResult {
	if len(p.hits) == 0 {
		return nil
	}
	out := make([]SourceResult, len(p.hits))
	copy(out, p.hits)
	return out
}

// RejectedBefore reports whether the preparation's fingerprinted identity
// is recorded rejected-seen (owner ruling 2 harmonize): the parse ran and
// every line was rejected. The monitor's pre-check uses it to skip with
// retention — the unit must not re-run every poll, but a CHANGED file
// re-fingerprints to a new identity and runs normally. A store without the
// OutcomeStore capability, or a lookup error, reports false (fail-safe:
// the unit runs; its next record re-writes the class).
func (p HistoryPreparation) RejectedBefore(ctx context.Context, store history.EntryStore) bool {
	outcomeStore, ok := store.(history.OutcomeStore)
	if !ok || len(p.identities) == 0 {
		return false
	}
	outcomes, err := outcomeStore.LookupOutcomes(ctx, p.identities)
	if err != nil {
		return false
	}
	if len(outcomes) < len(p.identities) {
		return false // some identity unrecorded: not fully rejected
	}
	for _, outcome := range outcomes {
		if outcome != history.OutcomeRejectedSeen {
			return false
		}
	}
	return true
}

// PrepareHistory discovers the input's sources and runs the history
// prehash/lookup — the prefix of Run that reads source files. Nothing here
// writes outputs, so a frontend can run it before its live monitor starts.
func (e *Engine) PrepareHistory(ctx context.Context, input string) (HistoryPreparation, error) {
	envCap := e.EnvMaxLen
	if envCap <= 0 {
		envCap = EnvCopyMaxLen
	}
	envExtra := e.EnvCopier != nil
	items, err := buildWorklist(input, envExtra, envCap, e.Progress)
	if err != nil {
		return HistoryPreparation{}, err
	}
	prep := HistoryPreparation{items: items}
	if e.History != nil {
		prep.items, prep.hits, prep.checked, prep.skipped, err = e.selectHistory(ctx, items)
		if err != nil {
			return HistoryPreparation{}, err
		}
		// The fingerprinted unit identities (pending included) back the
		// RejectedBefore classification (owner ruling 2 harmonize).
		for _, it := range prep.items {
			if len(it.historyCandidate.Paths) > 0 {
				prep.identities = append(prep.identities, it.historyCandidate.ID)
			}
		}
	}
	return prep, nil
}

// Run discovers sources under input, extracts credentials concurrently, and
// writes deduplicated ULP lines to w. It returns aggregate stats and per-source
// results (used by callers to decide -del eligibility).
func (e *Engine) Run(ctx context.Context, input string, w io.Writer) (ExtractStats, []SourceResult, error) {
	prep, err := e.PrepareHistory(ctx, input)
	if err != nil {
		return ExtractStats{}, nil, err
	}
	return e.RunPrepared(ctx, w, prep)
}

// RunPrepared continues a run whose discovery and history check already
// happened through PrepareHistory.
func (e *Engine) RunPrepared(ctx context.Context, w io.Writer, prep HistoryPreparation) (ExtractStats, []SourceResult, error) {
	if e.CookieFilter != nil && e.cookieSink == nil {
		e.cookieSink = newCookieSink(e.CookieFilter, e.Progress)
		if e.Progress != nil {
			e.Progress.EnableCookies()
		}
	}
	items, historyHits, historyChecked, historySkipped := prep.items, prep.hits, prep.checked, prep.skipped
	var total int64
	var nFiles, nArchives int
	logRemaining := make(map[string]int, len(items))
	for _, it := range items {
		total += it.weight
		logRemaining[it.logKey]++
		switch it.kind {
		case kindArchive:
			nArchives++
		case kindEnvCopy:
			// Flat env files are not a separate debug bucket.
		case kindTelegramCopy:
			// Loose tdata dirs are paced as unit-weight items, not files.
		default:
			nFiles++
		}
	}
	// runCtx lets the writer abort the workers: if the output write fails, the
	// writer stops draining `lines`, so without cancellation workers would
	// block forever on a full channel. Cancelling unblocks emitAll/feed.
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	// Guard every integration callback for the whole run (including the
	// pre-worker discovery debug below): the first panic cancels runCtx and is
	// returned as a run error; later callbacks become no-ops.
	e.cb = newCallbackGuard(runCancel)
	// Engine cancellation (and the deferred runCancel on any return path) must
	// cancel the copier so a full copy queue can never block worker shutdown.
	// The direct defer makes exit-cancellation visible before Run returns; the
	// watcher covers mid-run cancellation while workers are still alive.
	if e.EnvCopier != nil {
		defer e.EnvCopier.cancelRun()
		go func() {
			<-runCtx.Done()
			e.EnvCopier.cancelRun()
		}()
	}

	if e.Debug != nil {
		e.cbDebug("discovered %d source(s): %d file(s), %d archive(s), %d log unit(s), %d byte(s)",
			len(items), nFiles, nArchives, len(logRemaining), total)
	}
	if e.Progress != nil {
		e.Progress.setTotal(total)
		e.Progress.setLogsTotal(int64(len(logRemaining)))
		e.Progress.setPhase(phaseExtract)
	}

	workers := e.Workers
	if workers < 1 {
		workers = 1
	}
	if e.Progress != nil {
		e.Progress.SetWorkers(workers)
	}
	// Shared extraction budget: workers hold a slot per item and lend it to a
	// big zip's member pool while parked, so total in-flight extraction work
	// stays bounded by the worker count. Pre-set only by tests that sample
	// occupancy; production always allocates it here.
	if e.extractSem == nil {
		e.extractSem = make(chan struct{}, workers)
	}

	var acc accum
	acc.logRemaining = logRemaining
	if e.OnIssue != nil {
		acc.onIssue = func(path string, kind IssueKind, err error) {
			e.cb.run("issue", func() { e.OnIssue(path, kind, err) })
		}
	}
	acc.results = append(acc.results, historyHits...)
	jobs := make(chan workItem)
	lines := make(chan keyedLine, 4096)

	var writeStats WriteStats
	var writeErr error
	var writerWG sync.WaitGroup
	writerWG.Add(1)
	go func() {
		defer writerWG.Done()
		writeStats, writeErr = runWriterKeyed(lines, w, e.Progress)
		if writeErr != nil {
			runCancel()
		}
	}()

	var workerWG sync.WaitGroup
	for i := 0; i < workers; i++ {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for it := range jobs {
				if runCtx.Err() != nil {
					continue
				}
				// Hold one extraction slot for this item; a parallel zip lends
				// it to its member pool (see readZipFiles) so the budget is
				// global, not additive. The matching live-status slot is leased
				// per item (not pinned to this goroutine) so dispatched members
				// and password probes get their own rows in the panel.
				e.extractSem <- struct{}{}
				slot := e.Progress.acquireSlot()
				e.process(runCtx, slot, it, lines, &acc)
				e.Progress.releaseSlot(slot)
				<-e.extractSem
			}
		}()
	}

feed:
	for _, it := range items {
		select {
		case <-runCtx.Done():
			break feed
		case jobs <- it:
		}
	}
	close(jobs)
	workerWG.Wait()
	close(lines)
	writerWG.Wait()

	// Per-member aggregated reject summary (2026-11-30 owner ruling): the
	// rejects were debug lines per credential; ONE line per member carries
	// the totals. Runs without -debug never paid the per-reject counting.
	if e.Debug != nil {
		acc.emitRejectSummary(e.cbDebug)
	}

	if e.Progress != nil && !e.FollowedByIngest {
		e.Progress.setPhase(phaseDone)
	}

	stats := ExtractStats{
		FilesScanned:            int(acc.filesScanned.Load()),
		ArchivesScanned:         int(acc.archivesScanned.Load()),
		Logs:                    len(logRemaining),
		Credentials:             writeStats.Seen,
		AmbiguityTotal:          int(acc.ambiguityTotal.Load()),
		AmbiguityPathOrPassword: int(acc.ambiguityPath.Load()),
		AmbiguityPortOrLogin:    int(acc.ambiguityPort.Load()),
		Emitted:                 writeStats.Emitted,
		Duplicates:              writeStats.Duplicates,
		SkippedFiles:            int(acc.skippedFiles.Load()),
		SkippedArchives:         int(acc.skippedArchives.Load()),
		PasswordNotFound:        int(acc.passwordNotFound.Load()),
		ParseErrors:             int(acc.parseErrors.Load()),
		CredentialRejects:       int(acc.credentialRejects.Load()),
		OpenErrors:              int(acc.openErrors.Load()),
		ReadErrors:              int(acc.readErrors.Load()),
		NoULP:                   int(acc.noULP.Load()),
		MissingVolumes:          int(acc.missingVolumes.Load()),
		HistoryChecked:          historyChecked,
		HistorySkipped:          historySkipped,
		Issues:                  acc.issues,
	}
	if e.cookieSink != nil {
		// 06.1: counts-only reader — the stats path reads scalars under the
		// sink lock without snapshot()'s name rendering and row/victim copies.
		files, entries, victims := e.cookieSink.counts()
		stats.CookieFiles = files
		stats.CookieEntries = entries
		// CookieVictims = DISTINCT victim folder names (base names) holding
		// ≥1 matched row (item-56 fix 2026-12-01), NOT the sysinfo map
		// size — sysinfo parses regardless of the domain filter, so
		// non-matched victims count neither in the recap nor in
		// victims.txt laziness.
		stats.CookieVictims = victims
	}
	results := acc.snapshotResults()
	candidates := make(map[string]history.Candidate, len(items))
	for _, it := range items {
		if len(it.historyCandidate.Paths) > 0 {
			candidates[it.path] = it.historyCandidate
		}
	}
	for i := range results {
		if c, ok := candidates[results[i].Path]; ok {
			results[i].HistoryCandidate = c
		}
	}
	if writeErr != nil {
		return stats, results, writeErr
	}
	// A panicked integration callback is a run error (never an archive parse
	// issue): the run stops and no source may be treated as -del eligible.
	if cerr := e.cb.callbackErr(); cerr != nil {
		return stats, results, cerr
	}
	if e.EnvCopier != nil {
		if cerr := e.EnvCopier.CallbackError(); cerr != nil {
			return stats, results, cerr
		}
	}
	if ctx.Err() != nil {
		return stats, results, ctx.Err()
	}
	return stats, results, nil
}

func (e *Engine) selectHistory(ctx context.Context, items []workItem) ([]workItem, []SourceResult, int, int, error) {
	// Incomplete sets ride the same denominator as everything they get
	// fingerprinted against: their weight is the sum of the parts present
	// on disk, which is exactly what selectHistory hashes below, so the
	// history bar still completes instead of rendering done > total = 0.
	var historyTotal int64
	for _, it := range items {
		if it.kind == kindFile || it.kind == kindArchive {
			historyTotal += it.weight
		}
	}
	e.Progress.BeginHistory(historyTotal)
	eligible := make([]int, 0, len(items))
	units := make([]history.FingerprintUnit, 0, len(items))
	for i := range items {
		it := &items[i]
		if it.kind != kindFile && it.kind != kindArchive {
			continue
		}
		// Incomplete sets (missingFirstVolume: an orphan part with no set
		// head, or a gapped set's head) fingerprint the parts that exist, so
		// the first run reports the issue and records the source and later
		// -history runs skip it instead of re-reporting a phantom archive
		// every time. Lockout-safe: the identity covers only the parts on
		// disk, so completing the set changes the fingerprint and the full
		// set is processed normally.
		if len(it.volumes) > 1 {
			label := "rar-volumes"
			if it.assembly == assemblySplitParts {
				label = "split-parts"
			}
			if it.missingFirstVolume {
				// A gapped/orphaned set records under its own assembly
				// label so its identity can never collide with a complete
				// set's (same label + part count + per-part bytes would
				// otherwise hash equal); completing the set later changes
				// the label and the full set is processed normally.
				label += "-incomplete"
			}
			// A multipart assembly is hashed internally sequentially (part
			// order defines the identity), but whole assemblies are
			// distributed across workers like single files.
			units = append(units, history.FingerprintUnit{Label: label, Volumes: it.volumes})
		} else {
			units = append(units, history.FingerprintUnit{Path: it.path})
		}
		eligible = append(eligible, i)
	}
	// FingerprintAll returns candidates indexed by input (eligible) order
	// whatever the completion order, so candidate order — and therefore hit
	// selection and pending order — is identical to the sequential pass. The
	// first failing unit cancels the rest; its error surfaces here.
	var lastReported atomic.Int64
	progress := func(_, _ int, bytesDone, _ int64) {
		e.Progress.addHistoryBytes(bytesDone - lastReported.Swap(bytesDone))
	}
	candidates, err := history.FingerprintAll(ctx, units, 0, progress)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	for j, c := range candidates {
		items[eligible[j]].historyCandidate = c
	}
	selection, err := history.Select(ctx, e.History, candidates)
	if err != nil {
		return nil, nil, 0, 0, err
	}
	hitIDs := make(map[history.Identity]struct{}, len(selection.Hits))
	for _, c := range selection.Hits {
		hitIDs[c.ID] = struct{}{}
	}
	pending := make([]workItem, 0, len(items)-len(selection.Hits))
	hits := make([]SourceResult, 0, len(selection.Hits))
	for i, it := range items {
		if _, ok := hitIDs[it.historyCandidate.ID]; ok && len(it.historyCandidate.Paths) > 0 {
			// OK means "processed successfully", and a hit was never
			// processed this run — it is SEEN ONLY (rec 1, owner decision
			// 2026-11-30). Consumers gate on HistoryHit: the recap's
			// failed-source count and password-miss attribution must not
			// read a hit's OK as a failure.
			hits = append(hits, SourceResult{Path: it.path, IsArchive: it.kind == kindArchive,
				OK: false, HistoryComplete: true, HistoryCandidate: it.historyCandidate, HistoryHit: true})
			continue
		}
		pending = append(pending, items[i])
	}
	return pending, hits, len(eligible), len(hits), nil
}

func (e *Engine) process(ctx context.Context, idx int, it workItem, lines chan<- keyedLine, acc *accum) {
	if e.Progress != nil {
		e.Progress.setCurrent(it.path)
		e.Progress.setActive(idx, it.path, StageOpening)
		// The slot is cleared and returned to the free-list by releaseSlot in
		// the worker loop once this item finishes, so no clearActive here.
	}
	switch it.kind {
	case kindArchive:
		e.processArchive(ctx, idx, it, lines, acc)
	case kindEnvCopy:
		e.processEnvFile(ctx, idx, it, acc)
	case kindTelegramCopy:
		e.processTelegramDir(ctx, idx, it, acc)
	default:
		e.processFile(ctx, idx, it, lines, acc)
	}
	if acc.finishLog(it.logKey) && e.Progress != nil {
		e.Progress.addLogDone()
	}
}

func (e *Engine) processFile(ctx context.Context, idx int, it workItem, lines chan<- keyedLine, acc *accum) {
	acc.filesScanned.Add(1)
	if e.Progress != nil {
		e.Progress.addFile()
		e.Progress.setStage(idx, StageParsing)
	}
	cr := newCreditor(e.Progress, it.weight, 1)
	defer cr.finish()

	f, err := os.Open(it.path)
	if err != nil {
		if e.DeferDownloads && StillDownloading(it.path, DownloadProbeWindow) {
			if e.Debug != nil {
				e.cbDebug("file %s: still downloading (size changing); deferred, no issue recorded", it.path)
			}
			acc.addDeferredResult(it.path, false)
			return
		}
		acc.skippedFiles.Add(1)
		acc.openErrors.Add(1)
		acc.addIssue(it.path, IssueOpenError, err)
		// preservation disabled 2026-09-30 (user): this failure no longer withholds
		// history — when a source is done, it is done.
		// acc.addResult(it.path, false, false, false, false)
		acc.addResult(it.path, false, false, false, false, true, &Issue{Path: it.path, Kind: IssueOpenError, Err: err})
		if e.Debug != nil {
			e.cbDebug("file %s: open error: %v", it.path, err)
		}
		return
	}
	unreg := registerAbort(ctx, f)
	// Parse streams into a bounded sink and only replays to the writer after
	// the whole file parsed cleanly, so a parse failure mid-file emits nothing
	// (the same all-or-nothing contract the slice parse had) while a dense
	// file costs a bounded memory head plus a temp-file spill.
	sink := newCredSink(e.TempDir, it.path)
	mixed, tooLongSkipped, perr := parseCredentialsStream(countingReader{r: f, c: cr}, it.path, e.TempDir, e.Loose, e.Debug != nil, acc.ambiguityCallback(e.Debug != nil), sink.add, false)
	closeErr := f.Close()
	unreg()
	if perr != nil || closeErr != nil {
		sink.discard()
		if e.DeferDownloads && StillDownloading(it.path, DownloadProbeWindow) {
			if e.Debug != nil {
				e.cbDebug("file %s: still downloading (size changing); deferred, no issue recorded", it.path)
			}
			acc.addDeferredResult(it.path, false)
			return
		}
		acc.skippedFiles.Add(1)
		acc.parseErrors.Add(1)
		acc.addIssue(it.path, IssueParseError, unitParse{firstErr(perr, closeErr)})
		// preservation disabled 2026-09-30 (user): this failure no longer withholds
		// history — when a source is done, it is done.
		// acc.addResult(it.path, false, false, false, false)
		acc.addResult(it.path, false, false, false, false, true, &Issue{Path: it.path, Kind: IssueParseError, Err: firstErr(perr, closeErr)})
		if e.Debug != nil {
			e.cbDebug("file %s: parse error: %v", it.path, firstErr(perr, closeErr))
		}
		return
	}
	emitted, gateRejected := 0, 0
	if tooLongSkipped > 0 {
		// C-03: the skip is visible (count + issue + debug line); the source
		// is partially processed, so it stays done-with-warning but is NOT
		// fully processed (HistoryComplete=false → no history row → -del
		// never authorizes it; see SourceResult.HistoryComplete).
		acc.addIssue(it.path, IssueLineTooLong, fmt.Errorf("%d line(s) longer than %d bytes skipped", tooLongSkipped, maxScanLineLen))
		if e.Debug != nil {
			e.cbDebug("file %s: skipped %d line(s) over %d bytes", it.path, tooLongSkipped, maxScanLineLen)
		}
	}
	formatter := ulpengine.NewStableFormatter()
	if err := sink.replay(func(c Credential) error {
		line, err := e.formatCredentialWith(formatter, c)
		if err != nil {
			gateRejected++
			acc.credentialRejects.Add(1)
			acc.parseErrors.Add(1)
			path := c.Source
			if path == "" {
				path = it.path
			}
			acc.addIssue(path, IssueParseError, err)
			if e.Debug != nil {
				e.cbDebug("file %s: emitted credential rejected by shared parser: %v", path, err)
				acc.addCredentialReject(path, rejectReason(err))
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case lines <- e.keyLine(line):
			emitted++
			return nil
		}
	}); err != nil {
		sink.discard()
		acc.skippedFiles.Add(1)
		acc.parseErrors.Add(1)
		acc.addIssue(it.path, IssueParseError, err)
		// preservation disabled 2026-09-30 (user): this failure no longer withholds
		// history — when a source is done, it is done.
		// acc.addResult(it.path, false, false, false, false)
		acc.addResult(it.path, false, false, false, false, true, &Issue{Path: it.path, Kind: IssueParseError, Err: err})
		if e.Debug != nil {
			e.cbDebug("file %s: parse error: %v", it.path, err)
		}
		return
	}
	sink.discard()
	hadIssue := mixed || gateRejected > 0 || tooLongSkipped > 0
	if mixed {
		// Product decision (review H-20): labeled precedence is kept and the
		// output is unchanged, but the discarded colon lines are valid
		// credentials. Flag the source as an issue; since 2026-09-30 this is a
		// parse-quality outcome and no longer withholds history or blocks -del.
		acc.addIssue(it.path, IssueMixedFormat, nil)
		if e.Debug != nil {
			e.cbDebug("file %s: mixed labeled and colon formats; colon results discarded", it.path)
		}
	}
	if emitted == 0 {
		var noULP *Issue
		if gateRejected == 0 {
			acc.noULP.Add(1)
			acc.addIssue(it.path, IssueNoULP, nil)
			noULP = &Issue{Path: it.path, Kind: IssueNoULP}
			if e.Debug != nil {
				e.cbDebug("file %s: no ULP detected", it.path)
			}
			acc.addResult(it.path, false, true, true, false, tooLongSkipped == 0, noULP)
			return
		}
		// M01-equivalent lane (owner ruling 2 harmonize, 2026-12-01): the
		// parse ran and every line was gate-rejected — the class contract
		// records such a source rejected-seen, never completed.
		acc.addGateRejectedResult(it.path, tooLongSkipped == 0)
		return
	}
	// Parse-quality outcomes (mixed, gate rejects) surface as issues but the
	// source still records: since 2026-09-30 nothing reached above withholds
	// history — the only addResult here that passes historyComplete=false is
	// the C-03 partial source (over-cap lines skipped).
	acc.addResult(it.path, false, true, hadIssue, false, tooLongSkipped == 0, nil)
	if e.Debug != nil {
		e.cbDebug("file %s: %d credentials", it.path, emitted)
	}
}

// processEnvFile copies a loose env/key file under -env. Best-effort throughout.
func (e *Engine) processEnvFile(ctx context.Context, idx int, it workItem, acc *accum) {
	if e.EnvCopier == nil {
		return
	}
	cr := newCreditor(e.Progress, it.weight, 1)
	defer cr.finish()

	e.EnvCopier.EnqueueFile(it.path)
	// preservation disabled 2026-09-30 (user): env sources record like any other.
	// acc.addResult(it.path, false, true, false, false)
	acc.addResult(it.path, false, true, false, false, true, nil)
	if e.Debug != nil {
		e.cbDebug("env file %s: queued for copy", it.path)
	}
}

// processTelegramDir copies a loose Telegram tdata folder under -env.
// The copy is synchronous so OK reflects success and -del keeps the source
// on failure. Never ULP-parsed.
func (e *Engine) processTelegramDir(ctx context.Context, idx int, it workItem, acc *accum) {
	if e.EnvCopier == nil {
		return
	}
	cr := newCreditor(e.Progress, it.weight, 1)
	defer cr.finish()

	if ctx.Err() != nil {
		// preservation disabled 2026-09-30 (user).
		// acc.addResult(it.path, false, false, true, false)
		acc.addResult(it.path, false, false, true, true, true, nil)
		return
	}
	err := e.EnvCopier.CopyDir(it.path)
	// preservation disabled 2026-09-30 (user).
	// acc.addResult(it.path, false, err == nil, err != nil, false)
	acc.addResult(it.path, false, err == nil, err != nil, err != nil, true, nil)
	if e.Debug != nil {
		if err != nil {
			e.cbDebug("telegram tdata %s: copy error: %v", it.path, err)
		} else {
			e.cbDebug("telegram tdata %s: copied", it.path)
		}
	}
}

func (e *Engine) processArchive(ctx context.Context, idx int, it workItem, lines chan<- keyedLine, acc *accum) {
	acc.archivesScanned.Add(1)
	if e.Progress != nil {
		e.Progress.addArchive()
	}
	// missing-volume skip issue text: the orphan case keeps the generic
	// missing-head wording; a gapped split set (head present) says which
	// part to restore instead — "first part of the set not found" would be
	// factually wrong there.
	skipErr := errMissingFirstVolume
	if len(it.duplicateParts) > 0 {
		// 01.4 / item 5: the set carries two spellings of one part index —
		// nothing is missing; the membership itself is ambiguous.
		skipErr = fmt.Errorf("duplicate set part index: %s", strings.Join(it.duplicateParts, ", "))
	} else if len(it.missingParts) > 0 {
		skipErr = fmt.Errorf("incomplete split set: missing %s", strings.Join(it.missingParts, ", "))
	}
	if it.missingFirstVolume {
		// Orphaned multi-volume continuation part: report the gap (so the user
		// sees it) and credit its bytes so the progress bar still completes.
		newCreditor(e.Progress, it.weight, 1).finish()
		acc.skippedArchives.Add(1)
		acc.missingVolumes.Add(1)
		acc.addIssue(it.path, IssueMissingVolume, skipErr)
		// preservation disabled 2026-09-30 (user): orphaned volume parts no longer
		// withhold history.
		// acc.addResult(it.path, true, false, true, false)
		acc.addResult(it.path, true, false, true, true, true, &Issue{Path: it.path, Kind: IssueMissingVolume, Err: skipErr})
		if e.Debug != nil {
			e.cbDebug("archive %s: %v; skipped", it.path, skipErr)
		}
		return
	}
	// onIssue records a per-member problem without aborting the parent archive.
	// Called from this worker and parallel ZIP tasks, so the source flags are
	// atomic. hadIssue drives exit classification/summary; hadExtractIssue now
	// only feeds the NoULP double-report guard — since 2026-09-30 (user
	// decision) history completeness no longer depends on it. Mixed-format
	// members are parse-quality (deterministic discards): reported but not
	// completeness-blocking.
	var hadIssue, hadExtractIssue, hadStorageIssue atomic.Bool
	// hadStorageIssue tracks extraction/storage problem kinds (open/read/
	// password/missing-volume/env-copy/cookie-copy) as opposed to
	// parse-quality ones: exit classification clears only the latter on a
	// yielding run (2026-11-29 user lock).
	onIssue := func(path string, kind IssueKind, err error) {
		hadIssue.Store(true)
		if kind != IssueMixedFormat && kind != IssueCookieParse {
			hadExtractIssue.Store(true)
		}
		switch kind {
		case IssueParseError, IssueMixedFormat, IssueNoULP, IssueCookieParse:
			// parse-quality: yield-clearable at exit classification
			// (malformed cookie rows are dropped-but-reported data loss,
			// never a storage problem — verdict round rec 2)
		default:
			hadStorageIssue.Store(true)
		}
		switch kind {
		case IssuePasswordNotFound:
			acc.passwordNotFound.Add(1)
		case IssueOpenError:
			acc.openErrors.Add(1)
		case IssueReadError:
			acc.readErrors.Add(1)
		case IssueMissingVolume:
			acc.missingVolumes.Add(1)
		case IssueEnvCopy, IssueCookieCopy, IssueCookieParse:
			// EnvWriteErrors is counted on the copier; this only blocks -del.
			// Cookie-copy failures are their own kind (R2-F1): counting them
			// as parse errors inflated -json rejects.malformed. The
			// malformed-row drop carries its count in the issue text itself.
		default:
			acc.parseErrors.Add(1)
		}
		acc.addIssue(path, kind, err)
		if e.Debug != nil {
			if kind == IssueCookieCopy {
				// Every cookie read failure gets its own member-bounded line
				// (one per emission, central here — zip pendingIssues and the
				// rar path both funnel through onIssue) instead of the
				// generic per-kind member line.
				e.cbDebug("cookie %s: read failed: %v", path, err)
			} else {
				e.cbDebug("archive member %s: %s: %v", path, kind, err)
			}
		}
	}

	// Validated archive readers stream candidates directly, but every candidate
	// still crosses the shared-parser emit gate before output/library ingest.
	// Commit loops serialize emit, so emitted and gateRejected need no atomic
	// synchronization.
	//
	// Gate rejects set HadIssue for exit classification but are deterministic
	// parse-quality outcomes; they do not withhold a history record.
	var emitted, gateRejected int
	formatter := ulpengine.NewStableFormatter()
	emit := func(c Credential) {
		line, err := e.formatCredentialWith(formatter, c)
		if err != nil {
			path := c.Source
			if path == "" {
				path = it.path
			}
			gateRejected++
			// Reported as an issue (exit classification) but NOT an extraction
			// failure: the source still records in history.
			hadIssue.Store(true)
			acc.credentialRejects.Add(1)
			acc.parseErrors.Add(1)
			acc.addIssue(path, IssueParseError, err)
			if e.Debug != nil {
				e.cbDebug("archive member %s: %s: %v", path, IssueParseError, err)
				acc.addCredentialReject(path, rejectReason(err))
			}
			return
		}
		select {
		case <-ctx.Done():
		case lines <- e.keyLine(line):
			emitted++
		}
	}
	ec := extractCtx{
		passwords: e.Passwords,
		winner:    &e.winner,
		tempDir:   e.TempDir,
		display:   it.path,
		emit:      emit,
		onIssue:   onIssue,
		p:         e.Progress,
		setStage:  func(s WorkerStage) { e.Progress.setStage(idx, s) },
		setItem:   func(label string) { e.Progress.setWorkerPath(idx, label) },
		debug:     e.cbDebug,
		sem:       e.extractSem,
		processor: credentialParser{loose: e.Loose, diagnostics: e.Debug != nil, onAmbiguity: acc.ambiguityCallback(e.Debug != nil)},
		env:       e.EnvCopier,
		ck:        e.cookieSink,
		spill:     newSpillBudget(0, 0),
	}
	// One heartbeat throttle per top-level item, shared across the whole
	// recursion. Set here (not just in readArchiveCredentials) so the
	// multi-volume and split paths -- which dispatch directly below and are the
	// longest-running archives -- still emit "still extracting" lines.
	if e.Debug != nil {
		ec.hb = newDebugThrottle(5 * time.Second)
	}
	scan, err := func() (scan archiveScan, err error) {
		defer recoverAsError(&err, ec)
		switch it.assembly {
		case assemblyRarVolumes:
			return readRarVolumes(ctx, it.volumes, ec, it.weight)
		case assemblySplitParts:
			return readSplitArchive(ctx, it.volumes, ec, it.weight)
		default:
			return readArchiveCredentials(ctx, it.path, ec, it.weight)
		}
	}()
	acc.filesScanned.Add(int64(scan.files))
	acc.archivesScanned.Add(int64(scan.nestedArchives)) // top-level archive already counted above
	if e.Progress != nil {
		e.Progress.addArchives(int64(scan.nestedArchives)) // keep live count == summary
	}
	if err != nil {
		if e.DeferDownloads && StillDownloading(it.path, DownloadProbeWindow) {
			if e.Debug != nil {
				e.cbDebug("archive %s: still downloading (size changing); deferred, no issue recorded", it.path)
			}
			acc.addDeferredResult(it.path, true)
			return
		}
		acc.skippedArchives.Add(1)
		if errors.Is(err, errPasswordNotFound) {
			acc.passwordNotFound.Add(1)
			acc.addIssue(it.path, IssuePasswordNotFound, err)
			if e.Debug != nil {
				e.cbDebug("archive %s: password not found", it.path)
			}
		} else {
			acc.parseErrors.Add(1)
			acc.addIssue(it.path, IssueParseError, unitParse{err})
			if e.Debug != nil {
				e.cbDebug("archive %s: parse error: %v", it.path, err)
			}
		}
		// preservation disabled 2026-09-30 (user): archive scan failures no longer
		// withhold history.
		// acc.addResult(it.path, true, false, hadIssue.Load(), false)
		unitIssue := &Issue{Path: it.path, Kind: IssueParseError, Err: err}
		if errors.Is(err, errPasswordNotFound) {
			unitIssue.Kind = IssuePasswordNotFound
		}
		acc.addResult(it.path, true, false, hadIssue.Load(), hadStorageIssue.Load(), true, unitIssue)
		return
	}
	// preservation disabled 2026-09-30 (user): extraction failures (locked
	// members, missing volumes, corrupt data) no longer withhold history —
	// when an archive is done, anything inside it is considered done.
	// historyComplete := !hadExtractIssue.Load()
	historyComplete := true
	if emitted == 0 && gateRejected == 0 && !hadExtractIssue.Load() {
		// The archive streamed successfully and produced no credentials: a
		// genuine "no credential files found". An archive whose credential
		// members were found but failed (isolated parse/open issues already
		// recorded above) must NOT also claim no credentials were found —
		// that second message is factually false and doubles the report.
		if scan.encrypted {
			// Encrypted members, zero credentials: a wrong password that
			// slipped past the probe (ZipCrypto decodes to silent garbage;
			// members outside the credential buckets were never probed) or a
			// correct password with no credential content. The reason
			// vocabulary carries the doubt — classify a password miss so
			// history records the pw-file hash and a corrected password file
			// re-runs the unit, instead of a permanent no-ulp skip.
			acc.passwordNotFound.Add(1)
			acc.addIssue(it.path, IssuePasswordNotFound, errPasswordNotFound)
			hadStorageIssue.Store(true)
			if e.Debug != nil {
				e.cbDebug("archive %s: encrypted members yielded no credentials", it.path)
			}
		} else {
			acc.noULP.Add(1)
			acc.addIssue(it.path, IssueNoULP, nil)
			if e.Debug != nil {
				e.cbDebug("archive %s: no ULP detected", it.path)
			}
		}
		hadIssue.Store(true)
	}
	var unitIssue *Issue
	if hadIssue.Load() && emitted == 0 && gateRejected == 0 && !hadExtractIssue.Load() {
		// The unit's own zero-yield classification (no ULP / encrypted
		// members, no credentials) is a unit-level issue; member-level
		// noise leaves UnitIssue nil (row-level, debug only).
		kind := IssueNoULP
		if scan.encrypted {
			kind = IssuePasswordNotFound
		}
		unitIssue = &Issue{Path: it.path, Kind: kind}
	}
	// A zero-yield encrypted classification is a password miss (2026-12-01
	// Scrutizer audit fix 2): OK=false so the record stays seen-only —
	// never -del-eligible, a corrected password file re-runs the unit.
	ok := true
	if unitIssue != nil && unitIssue.Kind == IssuePasswordNotFound {
		ok = false
	}
	acc.addResult(it.path, true, ok, hadIssue.Load(), hadStorageIssue.Load(), historyComplete, unitIssue)
	if e.Debug != nil && emitted > 0 {
		e.cbDebug("archive %s: %d credentials across %d file(s), %d nested archive(s)",
			it.path, emitted, scan.files, scan.nestedArchives)
	}
}

// CookieRows returns the cookie rows collected during the last Run (-cookies).
// Nil-safe: an engine without a CookieFilter returns an empty slice.
func (e *Engine) CookieRows() []CookieRow {
	rows, _, _, _ := e.cookieSink.snapshot()
	return rows
}

// MatchedVictimRows returns one sysinfo-parsed CookieVictim per MATCHED
// victim base name, keyed by the bare base — the same unit the recap's
// victims count uses (item-56 D1, 2026-12-01: recap and victims.txt must
// agree). Nil-safe: an engine without a CookieFilter returns an empty map.
// A matched victim without sysinfo gets no row; a sysinfo-only victim with
// zero matched rows is excluded.
func (e *Engine) MatchedVictimRows() map[string]CookieVictim {
	return e.cookieSink.matchedVictimBases()
}

// rejectReason classifies an emit-gate rejection by its error's stable
// suffix (formatCredentialWith writes exactly these two).
func rejectReason(err error) string {
	if err != nil && strings.HasSuffix(err.Error(), "password>64") {
		return "password>64"
	}
	return "malformed"
}

func (e *Engine) formatCredentialWith(formatter *ulpengine.StableFormatter, c Credential) (string, error) {
	rawURL := credentialURL(c, e.NoURI)
	host, url, login, password, ok := ulpengine.ValidateFields(rawURL, c.Username, c.Password, e.Loose)
	if !ok {
		if len(strings.TrimSpace(c.Password)) > 64 {
			return "", fmt.Errorf("shared parser rejected credential: password>64")
		}
		return "", fmt.Errorf("shared parser rejected credential: malformed")
	}
	line, ok := formatter.FormatRecordStable(host, url, login, password, e.NoURI)
	// Lane gate: strict-lane admissions already satisfy the raw consumer's
	// strict rules by construction (the admission used ValidateFields' strict
	// predicate, shared with StrictLaneAdmitted), so re-running the raw
	// parser here only burns wall time. Loose-only-branch and android
	// admissions keep the full dual-fidelity check below.
	strictLane := ulpengine.StrictLaneAdmitted(rawURL, c.Username, c.Password)
	if ok && strictLane {
		return line, nil
	}
	if ok {
		// Dual-fidelity emission: the stored-stable line must also decode,
		// through the raw consumer used by DedupKeyForLine and downstream
		// ingest, to exactly the supplied tuple. This is a fidelity check on
		// generated output — never a way to select or mutate the known fields.
		if h, _, l, p, ok := ulpengine.ParseLine(line, e.Loose); ok &&
			h == host && l == login && p == password {
			return line, nil
		}
	}
	// One explicit host-only attempt, same expected tuple. FormatRecordStable
	// re-verifies the stored round trip; the raw check must agree too. This
	// fallback cannot rescue a credential the field validator already
	// rejected above.
	if !e.NoURI && !strictLane {
		if line, ok := formatter.FormatRecordStable(host, host, login, password, true); ok {
			if h, _, l, p, ok := ulpengine.ParseLine(line, e.Loose); ok &&
				h == host && l == login && p == password {
				return line, nil
			}
		}
	}
	return "", fmt.Errorf("shared parser rejected credential: malformed")
}

// runWriter is the single fan-in consumer. It deduplicates by a uint64 key so
// memory stays at ~8 bytes per unique line rather than the full string. keyOf
// (when non-nil) yields the library's canonical host:login:password key so the
// unique set matches what the library stores; lines it can't key (nil keyer, or
// a line the library would reject) fall back to the whole-line hash so distinct
// lines never merge.
// keyedLine carries the dedup key computed on the (parallel) worker, so the
// single fan-in writer no longer re-parses every line serially.
type keyedLine struct {
	line string
	key  uint64
	// id is the strong 16-byte identity of the key preimage (or of the whole
	// line on the fallback path): beside each 64-bit key it lets the writer
	// tell an exact repeat from a distinct record under a collided key (C-06).
	id [16]byte
}

func keyLineWith(keyOf func(string) (uint64, [16]byte, bool), line string) keyedLine {
	if keyOf != nil {
		if k, id, ok := keyOf(line); ok {
			return keyedLine{line: line, key: k, id: id}
		}
	}
	return keyedLine{line: line, key: xxhash.Sum64String(line), id: strongLineID(line)}
}

// strongLineID condenses a line into the 16-byte identity stored beside its
// key (the whole-line fallback path of keyLineWith) — the same shape as the
// library's record identity, so a 64-bit fallback collision can't silently
// drop a distinct line either.
func strongLineID(line string) [16]byte {
	sum := sha256.Sum256([]byte(line))
	var id [16]byte
	copy(id[:], sum[:16])
	return id
}

func (e *Engine) keyLine(line string) keyedLine { return keyLineWith(e.DedupKey, line) }

func runWriter(lines <-chan string, w io.Writer, p *Progress, keyOf func(string) (uint64, [16]byte, bool)) (WriteStats, error) {
	ch := make(chan keyedLine, 4096)
	go func() {
		for l := range lines {
			ch <- keyLineWith(keyOf, l)
		}
		close(ch)
	}()
	return runWriterKeyed(ch, w, p)
}

func runWriterKeyed(lines <-chan keyedLine, w io.Writer, p *Progress) (WriteStats, error) {
	bw := bufio.NewWriter(w)
	// seen maps each 64-bit key to the strong identity of its first-seen
	// record; collided additionally holds EVERY strong identity seen under a
	// collided key (C-06): a repeat of ANY retained identity dedups, only a
	// genuinely new identity under a collided key is emitted — never a
	// silent loss on hash alone.
	seen := make(map[uint64][16]byte, 1<<14)
	collided := map[uint64]map[[16]byte]struct{}{}
	var stats WriteStats
	for kl := range lines {
		line, h, id := kl.line, kl.key, kl.id
		stats.Seen++
		if prev, dup := seen[h]; dup {
			if prev == id {
				stats.Duplicates++
				p.addDup()
				continue
			}
			ids := collided[h]
			if ids == nil {
				ids = map[[16]byte]struct{}{prev: {}}
				collided[h] = ids
			}
			if _, was := ids[id]; was {
				stats.Duplicates++
				p.addDup()
				continue
			}
			ids[id] = struct{}{}
			// 64-bit collision between distinct records: every distinct
			// identity under the key is emitted, repeats of any retained
			// identity dedup. Never a loss, and no over-count either.
		} else {
			seen[h] = id
		}
		if _, err := bw.WriteString(line); err != nil {
			return stats, err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return stats, err
		}
		stats.Emitted++
		p.addEmitted()
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	return stats, nil
}

// buildWorklist scans input once, assigning each source its on-disk weight and
// log-group key. Progress is credited per discovered source so the SCANNING
// phase shows live motion instead of a frozen 0%.
// envExtra enqueues kindEnvCopy. envCap bounds progress weight for capped
// reads. It is inert when off.
func buildWorklist(input string, envExtra bool, envCap int64, prog *Progress) ([]workItem, error) {
	absRoot, rootIsDir, err := rootMeta(input)
	if err != nil {
		return nil, err
	}
	var filesP, archivesP, envP, tgP []string
	err = walkSources(input, envExtra, func(path string, kind sourceKind) {
		switch kind {
		case sourceArchive:
			archivesP = append(archivesP, path)
		case sourcePassword:
			filesP = append(filesP, path)
		case sourceEnv:
			envP = append(envP, path)
		case sourceTelegram:
			tgP = append(tgP, path)
		}
		prog.addDiscovered()
	})
	if err != nil {
		return nil, err
	}
	// A single-file input names only one part of a multi-volume / split set; the
	// walk never sees its siblings, so weight (bar pacing) and the "part N/M"
	// label would be wrong even though rardecode / the split reader follow the
	// chain on disk regardless. Expand to the full on-disk set so accounting is
	// correct. One ReadDir for the one named file -- no RDP fan-out, and the
	// directory-walk path (which already enqueues every part) is untouched.
	if !rootIsDir && len(archivesP) == 1 {
		archivesP = VolumeSet(archivesP[0])
	}
	sort.Strings(filesP)
	sort.Strings(archivesP)
	sort.Strings(envP)
	sort.Strings(tgP)

	items := make([]workItem, 0, len(filesP)+len(archivesP)+len(envP)+len(tgP))
	for _, f := range filesP {
		items = append(items, workItem{path: f, kind: kindFile, weight: fileWeight(f), logKey: logGroupKey(absRoot, rootIsDir, f)})
	}
	for _, f := range envP {
		items = append(items, workItem{path: f, kind: kindEnvCopy, weight: cappedWeight(f, envCap), logKey: logGroupKey(absRoot, rootIsDir, f)})
	}
	for _, f := range tgP {
		items = append(items, workItem{path: f, kind: kindTelegramCopy, weight: telegramDirWeight(f), logKey: logGroupKey(absRoot, rootIsDir, f)})
	}
	keyOf := func(a string) string { return logGroupKey(absRoot, rootIsDir, a) }
	items = append(items, groupArchiveVolumes(archivesP, fileWeight, keyOf)...)
	return items, nil
}

// cappedWeight is fileWeight bounded by cap (bar pacing only): an env file
// is read only up to the cap, so a multi-GB file shouldn't inflate
// the progress total by its full on-disk size.
func cappedWeight(path string, cap int64) int64 {
	w := fileWeight(path)
	if cap > 0 && w > cap {
		return cap
	}
	return w
}

func rootMeta(input string) (absRoot string, isDir bool, err error) {
	info, err := os.Stat(input)
	if err != nil {
		return "", false, err
	}
	abs, err := filepath.Abs(input)
	if err != nil {
		return "", false, err
	}
	// Match walkSources' spelling: a symlinked dir root discovers under
	// its referent, so the log-group base must resolve the same way.
	return filepath.Clean(discover.WalkRoot(abs, info)), info.IsDir(), nil
}

// registerAbort tracks f with the context's fileabort registry (if any) so a
// graceful Ctrl-C can close it and unstick a blocked read. The returned func
// unregisters once the read finishes normally.
func registerAbort(ctx context.Context, f *os.File) func() {
	if reg := fileabort.FromContext(ctx); reg != nil {
		return reg.Register(f)
	}
	return func() {}
}

func fileWeight(path string) int64 {
	if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
		return fi.Size()
	}
	return 1
}

// telegramDirWeight paces a loose tdata folder as one logical item. CopyDir
// runs synchronously on the engine worker; walking a large tree twice (weight
// then copy) would double I/O for no pacing benefit.
func telegramDirWeight(path string) int64 {
	return 1
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
