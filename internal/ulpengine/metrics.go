package ulpengine

import (
	"sync"
	"sync/atomic"
)

// shared progress counters for TUI + tests. all fields concurrency-safe.
type Metrics struct {
	BytesRead     atomic.Int64 // raw bytes from inputs (P1)
	BytesShard    atomic.Int64 // bytes written to bucket files (P1)
	BytesWritten  atomic.Int64 // bytes to final output (P2)
	LinesRead     atomic.Int64 // candidate lines parsed (P1)
	LinesAccepted atomic.Int64
	LinesRejected atomic.Int64
	// parsed cleanly but dropped because no colon-delimited representation
	// re-parses to the same dedup key (would straggle on regen). counted into
	// LinesRejected for the summary; tracked here for the debug breakdown.
	LinesUnrepresentable atomic.Int64
	// Debug-only raw ambiguity witnesses, counted before dedup.
	AmbiguityTotal        atomic.Int64
	AmbiguityPathPassword atomic.Int64
	AmbiguityPortLogin    atomic.Int64
	// best-effort fallback lane admissions (sfu silent default; lines the
	// byte-0 chain rejected that the t.me ad-strip / gated anchor lanes
	// recovered). Counted before dedup; 0 unless the run's builtin parser
	// carries the lanes (custom -parse-rules/-parse-delims never do).
	TmStrip atomic.Int64
	Anchor  atomic.Int64
	// per-reason reject tallies summing (with Unrepresentable) into
	// LinesRejected: oversized lines vs lines the parser refused vs lines
	// refused specifically by the 64-char password cap (a parser refusal
	// with its own tag, kept disjoint from Malformed so the tallies still
	// sum). Ticked at the reject sites only — the accept path stays
	// untouched.
	LinesTooLong         atomic.Int64
	LinesMalformed       atomic.Int64
	LinesPasswordTooLong atomic.Int64
	LinesUnique          atomic.Int64 // unique lines emitted (P2)
	// already-in-library credentials (-od P2). 0 when -od off.
	// sums into "Removed" alongside dups and rejects.
	LinesSkippedByDest atomic.Int64

	ChunksTotal atomic.Int64
	ChunksDone  atomic.Int64

	BucketsTotal atomic.Int64
	BucketsDone  atomic.Int64

	// byte-granular within-bucket progress so the dedup bar doesnt freeze
	// when N workers all start their first bucket simultaneously
	BucketsBytesTotal atomic.Int64
	BucketsBytesRead  atomic.Int64

	ActiveWorkers atomic.Int32 // in loop
	BusyWorkers   atomic.Int32 // inside a chunk/bucket

	// Per-source parse evidence (M01 per-source outcome, 2026-11-30 owner
	// decision): whether each input had at least one accepted line and at
	// least one rejected line. Ticked by the parse loops; read after Run
	// returns, so the run's outcome can gate per source instead of
	// RUN-wide.
	srcMu  sync.Mutex
	srcOut map[string]*sourceOutcome

	TotalInputBytes int64 // immutable
	Phase           atomic.Int32
}

// sourceOutcome is one input's parse evidence. Once ticked, a flag stays set.
type sourceOutcome struct {
	accepted atomic.Bool
	rejected atomic.Bool
	// Per-source line counters (park/mixed issues detail, 2026-12-03
	// owner round): read counts exactly what the run-wide LinesRead counts
	// (non-empty lines + too-long lines; blank lines excluded everywhere),
	// so the per-source read counters SUM to Metrics.LinesRead. The four
	// reject-tag counters split the rejected lines by the same classes the
	// run-wide counters use, and always sum to the source's rejected total.
	read               atomic.Int64
	rejMalformed       atomic.Int64
	rejTooLong         atomic.Int64
	rejTagged          atomic.Int64
	rejUnrepresentable atomic.Int64
}

// sourceOutcomeFor returns (creating) the evidence entry for an input,
// keyed by the engine's source spelling (filepath.Abs of the job path).
func (m *Metrics) sourceOutcomeFor(absSrc string) *sourceOutcome {
	m.srcMu.Lock()
	defer m.srcMu.Unlock()
	if m.srcOut == nil {
		m.srcOut = map[string]*sourceOutcome{}
	}
	o := m.srcOut[absSrc]
	if o == nil {
		o = &sourceOutcome{}
		m.srcOut[absSrc] = o
	}
	return o
}

// mark records one parse outcome for a source. Safe from concurrent
// chunk workers on the same file.
func (m *Metrics) markSource(absSrc string, accepted bool) {
	o := m.sourceOutcomeFor(absSrc)
	if accepted {
		o.accepted.Store(true)
	} else {
		o.rejected.Store(true)
	}
}

// SourceAllRejected reports whether the engine rejected at least one line
// of the source and accepted none — the per-source all-reject verdict the
// M01 middle path records as rejected-seen instead of completed. Read it
// only after parsing completes.
func (m *Metrics) SourceAllRejected(absSrc string) bool {
	m.srcMu.Lock()
	defer m.srcMu.Unlock()
	o := m.srcOut[absSrc]
	return o != nil && o.rejected.Load() && !o.accepted.Load()
}

// SourceAccepted reports whether the engine accepted at least one parsed
// line of the source — the per-source ingest verdict the monitor's
// signaled-stop arm reads to keep only actually-ingested members' names in
// the Ingested box (2026-12-03 owner ruling, item 28). An absent entry (the
// source never reached a parse loop) is not accepted. Entries only ever gain
// evidence, so this is safe to read any time, including mid-run after an
// interrupt.
func (m *Metrics) SourceAccepted(absSrc string) bool {
	m.srcMu.Lock()
	defer m.srcMu.Unlock()
	o := m.srcOut[absSrc]
	return o != nil && o.accepted.Load()
}

// SourceLineStats is one input's per-source line accounting (park/mixed
// issues detail, 2026-12-03 owner round): how many lines the parse read and
// how the rejected ones split across the four reject classes. Read is what
// Metrics.LinesRead counts for this source (blanks excluded); the tag
// counters always sum to Rejected. ok=false only when the engine created no
// evidence entry for the source; a parsed-but-lineless input (zero bytes)
// carries an all-zero entry (never all-rejected). Read only after parsing
// completes.
type SourceLineStats struct {
	Read            int64
	Rejected        int64
	Malformed       int64
	TooLong         int64
	Tagged          int64 // named-reason rejects (password>64)
	Unrepresentable int64
}

func (m *Metrics) SourceLineStats(absSrc string) (SourceLineStats, bool) {
	m.srcMu.Lock()
	o := m.srcOut[absSrc]
	m.srcMu.Unlock()
	if o == nil {
		return SourceLineStats{}, false
	}
	mal := o.rejMalformed.Load()
	tl := o.rejTooLong.Load()
	tag := o.rejTagged.Load()
	unrep := o.rejUnrepresentable.Load()
	read := o.read.Load()
	return SourceLineStats{
		Read:            read,
		Rejected:        mal + tl + tag + unrep,
		Malformed:       mal,
		TooLong:         tl,
		Tagged:          tag,
		Unrepresentable: unrep,
	}, true
}

const (
	phaseInit int32 = iota
	// -od only: discovery + sidecar regen + dest-key routing. without this
	// the TUI sat at "PARSING 0%" for tens of minutes on long regens
	phasePhase0
	phaseShard
	phaseDedup
	phaseDone
)
