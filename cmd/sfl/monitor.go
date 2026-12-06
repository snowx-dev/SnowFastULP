package main

// -monitor mode (plan v6): watch the input folder and ingest anything new
// that matches the existing discovery filters (sflog.IsSourceCandidate —
// archive/split-part/password-file, env files under -env). One monitortable
// row per poll-batch; the batch is the approved stable-unit list, and each
// approved unit — a single source file or one multi-part set collapsed onto
// its head part — runs ONCE through the existing single-input run() path
// (exact inputs; the engine expands a set head to the full on-disk set).
// U/D/R sum across the batch's runs into the row (§II.11 adapters). The loop
// owns the session SignalContext and the interrupt exit (130); run()'s
// finishInterrupted returns instead of exiting while the loop is active.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/snowx-dev/SnowFastULP/internal/bell"
	"github.com/snowx-dev/SnowFastULP/internal/discover"
	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/ingestgate"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/pathdisp"
	"github.com/snowx-dev/SnowFastULP/internal/pathident"
	"github.com/snowx-dev/SnowFastULP/internal/plural"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
	"github.com/snowx-dev/SnowFastULP/internal/termctl"
	"github.com/snowx-dev/SnowFastULP/internal/tuiframe"
	"github.com/snowx-dev/SnowFastULP/internal/tuishiny"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// Loop knobs are vars so the in-process loop tests can shrink the real-time
// seams; the subprocess e2e (and every real invocation) runs the defaults.
var (
	// monitorStabilityWindow is the size+mtime stability a candidate must
	// hold before ingestion (plan: ~3s).
	monitorStabilityWindow = 3 * time.Second
	// monitorDownloadProbeWindow is the loop's still-downloading growth
	// watch for a failed unit (2026-12-01 owner ruling). Shorter than the
	// engine's defer probe: the loop must not stall the batch, and growth
	// during the run is already decided by the size fast path.
	monitorDownloadProbeWindow = 100 * time.Millisecond
	// monitorRenderEvery is the table frame cadence while rows are live.
	monitorRenderEvery = 500 * time.Millisecond
)

// monitorMaxRows caps the rendered table (no scrollback; newest rows win).
const monitorMaxRows = 20

// monitorIngestedSlots is the ingested box's file-line capacity: five, per
// the owner spec ("if more than 5 files, show + xx more") — the crop keeps
// the END four and spends the fifth slot on the muted `+ N more` line.
const monitorIngestedSlots = 5

// monitorIngestedBoxHeight is the second box's fixed physical height: the
// title + five slots inside, two gradient borders outside. Never grows or
// shrinks with content.
const monitorIngestedBoxHeight = monitorIngestedSlots + 3

// monitorFrameChrome is the monitor frame's fixed chrome in rows: the blank
// + header + one subtitle line + the muted title rule + blank above the box,
// the box's two borders, and the blank + footer taglines + ctrl+c hint below
// it. The table renders only what the terminal height leaves after the
// chrome — the footer is never clipped by the table (the subtitle line made
// the fixed-shape frame clip the hint on a 24-row terminal with a full
// table). A subtitle that wraps past one line shrinks the table budget
// further at composition time (monitorFrameLines), never the fixed chrome.
const monitorFrameChrome = 12

// monitorTermHeight is a test seam over termHeight(): frame-composition
// tests pin the ingested box's afford rule on a tall terminal without a
// real TTY.
var monitorTermHeight = termHeight

// monitorLoopActive gates run()'s exitInterrupted while the monitor loop
// owns the process: finishInterrupted performs its full cleanup but returns
// instead of exiting, so the loop can stop the row, print the final frame,
// and exit 130 itself (§II.5). Atomic: run() reads it on the loop's
// goroutine; nothing flips it elsewhere in production.
var monitorLoopActive atomic.Bool

// exitMonitorInterrupted is the loop's own graceful-interrupt exit; a test
// seam (like exitInterrupted) so in-process loop tests can record the exit
// without dying.
var exitMonitorInterrupted = func() { reg.ExitWithCode(termctl.InterruptExitCode()) }

// monitorRunResult carries one per-file run's facts back to the loop: its
// U/D/R line counts (summed into the batch row) and the exact artifacts it
// wrote (added to the session excluded set — never directories, §II.3
// blocker 4). Recorded reports an actual history commit; -del additionally
// requires a clean run.
// Results is the run's source results, handed back so the loop can reuse
// deleteParsedSources' exact-source file arm.
type monitorRunResult struct {
	Outputs                  []string
	U, D, R                  int64
	Env                      envStats
	Recorded                 bool
	RecordedWithPasswordHash bool
	ConditionalHit           bool
	Cookies                  int64    // the run's kept cookie rows (-cookies; ExtractStats.CookieEntries)
	CookieVictims            int64    // the run's distinct matched victims (ExtractStats.CookieVictims)
	CookieHits               []string // the run's -cookies list entries hit by ≥1 kept row (session coverage union)
	Results                  []sflog.SourceResult
	// LibLoaded/LibFailed feed the item-64 (a) `Library loaded` badge
	// latch: the ingest's library scan completed vs a real ingest-path
	// (library load) failure. Extract-phase failures error before ingest
	// and leave both false — nothing was learned about the library.
	LibLoaded bool
	LibFailed bool
	Reason    monitorFailure
	// UnitReason is the highest typed SOURCE-UNIT issue of the run
	// (password miss, bad/undecodable archive, open/read failure, missing
	// volume, no ULP) — the only issues that may tint a run row orange.
	// Member/nested/row-level issues stay in Reason (diagnostics/issue log)
	// but never appear here (2026-11-30 owner run-status UX).
	UnitReason monitorFailure
}

// envStats carries one run's secret-capture counts: copied env/key files,
// deduped copies, and whole tdata folders. The table's S: line shows
// copied + dirs; the exit recap's Envs row mirrors the one-shot shape.
type envStats struct{ copied, deduped, dirs int64 }

func (e *envStats) add(o envStats) {
	e.copied += o.copied
	e.deduped += o.deduped
	e.dirs += o.dirs
}

func (e envStats) secrets() int64 { return e.copied + e.dirs }

// cookieStats carries one run's -cookies rollup for the session summary and
// the DONE cell's C: line (entries only there — mirrors S:'s single count).
// hits is the run's matched list entries, unioned into the session Σ.
type cookieStats struct {
	entries, victims int64
	hits             []string
}

// historySkipped distinguishes a late all-hit result from a clean unit
// that did real work but produced no U/D/R (for example, an env copy).
func (r *monitorRunResult) historySkipped() bool {
	for _, result := range r.Results {
		if !result.HistoryHit {
			return false
		}
	}
	return len(r.Results) > 0
}

// The highest typed issue wins within an extraction, independently of
// callback order. Direct stage failures and batch order are handled separately.
type monitorFailure uint32

const (
	monitorNoFailure monitorFailure = iota
	monitorRunError
	monitorHistoryError
	monitorDeleteError
	monitorNoULP
	monitorParseError
	monitorMixedFormat
	monitorEnvError
	monitorReadError
	monitorOpenError
	monitorPasswordMiss
	monitorBadArchive
	monitorMissingPart
	// cookie copy: a cookie member read failed (isolated IssueCookieCopy;
	// the source still records).
	monitorCookieError
)

func (f monitorFailure) String() string {
	return [...]string{
		monitorNoFailure: "", monitorRunError: "run error", monitorHistoryError: "history error",
		monitorDeleteError: "delete failed", monitorNoULP: "no ULP", monitorParseError: "parse error",
		monitorMixedFormat: "mixed format", monitorEnvError: "env copy", monitorReadError: "read error",
		monitorOpenError: "open error", monitorPasswordMiss: "password?", monitorBadArchive: "bad archive",
		monitorMissingPart: "missing part", monitorCookieError: "cookie copy",
	}[f]
}

func monitorIssueReason(kind sflog.IssueKind, err error) monitorFailure {
	switch kind {
	case sflog.IssueMissingVolume:
		return monitorMissingPart
	case sflog.IssuePasswordNotFound:
		return monitorPasswordMiss
	case sflog.IssueOpenError:
		return monitorOpenError
	case sflog.IssueReadError:
		return monitorReadError
	case sflog.IssueEnvCopy:
		return monitorEnvError
	case sflog.IssueCookieCopy:
		return monitorCookieError
	case sflog.IssueMixedFormat:
		return monitorMixedFormat
	case sflog.IssueNoULP:
		return monitorNoULP
	case sflog.IssueParseError:
		if errors.Is(err, sflog.ErrNotAnArchive) {
			return monitorBadArchive
		}
		// The truncated-container EOF shape — which is NOT
		// io.ErrUnexpectedEOF at the zip container (the unreadable
		// directory surfaces as "zip: not a valid zip file") — classifies
		// as the read error it is, never "parse error" (2026-12-01 owner
		// ruling; a partial download is not a parse defect).
		if sflog.IsEOFShape(err) {
			return monitorReadError
		}
		return monitorParseError
	default:
		return monitorNoFailure
	}
}

// monitorUnitReason reduces a run's SOURCE-UNIT issues to the highest
// monitorFailure. A unit issue is the typed issue the unit itself hit
// (SourceResult.UnitIssue — stamped only by the engine's own unit-level
// classification); member/nested/row-level issues carry UnitIssue == nil and
// never enter this reduction, so they can never tint a run row (2026-11-30
// owner run-status UX: DONE is orange only for top-level archive issues).
func monitorUnitReason(results []sflog.SourceResult) monitorFailure {
	var m monitorFailure
	for _, r := range results {
		if r.HistoryHit || r.UnitIssue == nil {
			continue
		}
		if f := monitorIssueReason(r.UnitIssue.Kind, r.UnitIssue.Err); f > m {
			m = f
		}
	}
	return m
}

// monitorLineStats partitions processed credential records into U/D/R.
// Extraction uses the ingest key, so with -od/-odr its emitted uniques
// are replaced by library-added (or would-add) lines, not counted twice.
func monitorLineStats(stats sflog.ExtractStats, ingest *ulpengine.Metrics) (u, d, r int64) {
	u, d, r = int64(stats.Emitted), int64(stats.Duplicates), int64(stats.CredentialRejects)
	if ingest != nil {
		u = ingest.LinesUnique.Load()
		d += ingest.LinesSkippedByDest.Load()
		r += ingest.LinesRejected.Load()
	}
	return u, d, r
}

// noSourcesMsg is run()'s nothing-usable reason for an input the discovery
// filters did not match. Under -monitor it classifies the candidate as a
// non-source (marked seen, not retried) rather than a failure — a retry
// would fail identically every poll.
const noSourcesMsg = "no sources discovered in input"

// monitorNotASource reports whether a per-file run error is that
// non-matching outcome.
func monitorNotASource(err error) bool {
	var oc *runOutcome
	if !errors.As(err, &oc) {
		return false
	}
	return oc.code == exitcode.NothingUsable && oc.msg == noSourcesMsg
}

// monitorStillDownloading reports whether a failed unit's file changed size
// past its approved snapshot or keeps changing across the probe window — a
// partial download still being written (owner 2026-12-01). Such a unit is a
// not-ready source, never a failure.
func monitorStillDownloading(un monitorUnit) bool {
	return sflog.StillDownloadingSince(un.head.path, un.head.info.Size(), monitorDownloadProbeWindow)
}

// newMonitorDebugLogger opens the monitor loop's own session debug log — one
// file per -monitor invocation next to run()'s per-run debug logs (the -o
// dir convention) — or nil when -debug is off. -silent never gates it: -debug
// output is a file, not stdout prose.
func newMonitorDebugLogger(cfg runConfig, started time.Time, interval time.Duration) *debugLogger {
	if !cfg.Debug {
		return nil
	}
	dir := logDir(cfg)
	_ = os.MkdirAll(dir, 0o755)
	f, err := os.CreateTemp(dir, "sfl_monitor_debug_"+started.Format("20060102_150405")+"-*.log")
	if err != nil {
		fmt.Fprintf(os.Stderr, "sfl: monitor debug log disabled: %v\n", err)
		return nil
	}
	d := &debugLogger{f: f}
	d.Event("monitor: watching %q every %s", cfg.Input, interval)
	return d
}

// liveIssues is the monitor session's live issues file: ONE
// sfl_monitor_issues_<stamp>-*.log in the OS temp dir, created eagerly at
// launch (the frame advertises its path from the first draw and a user can
// tail it before the first issue lands), written by every per-unit run's
// issueLogger tee (runConfig.LiveIssues). The durable per-run
// sfl-issues-<stamp>.log files are untouched — this is the session's
// tailable stream, not their replacement. Best-effort: the first write
// error kills the stream (the path clears) and never disturbs the durable
// issueLogger. Nothing is unlinked at exit — a tail across session end
// must not lose the file; OS temp hygiene owns cleanup.
type liveIssues struct {
	mu   sync.Mutex
	f    *os.File
	dead bool
}

// newLiveIssuesFile is a seam for tests: production creates in the OS temp
// dir (the platform-temp fallback shape createIssueTemp already uses);
// tests point it at a scratch dir or inject a create failure.
var newLiveIssuesFile = func(pattern string) (*os.File, error) {
	return os.CreateTemp(os.TempDir(), pattern)
}

// newLiveIssues creates the session's live issues file with the per-run
// TSV header (one monitor word so tail readers see which stream they are
// in). A nil return (with one stderr diagnostic, the same launch-time
// spelling newMonitorDebugLogger's failure uses) degrades the session:
// no path line, durable logs unaffected.
func newLiveIssues(started time.Time) *liveIssues {
	f, err := newLiveIssuesFile("sfl_monitor_issues_" + started.Format("20060102_150405") + "-*.log")
	if err != nil {
		fmt.Fprintf(os.Stderr, "sfl: monitor live issues log disabled: %v\n", err)
		return nil
	}
	li := &liveIssues{f: f}
	if _, err := fmt.Fprintf(f, "# sfl monitor issues — %s\n# kind	path	detail\n", started.Format("2006-01-02 15:04:05")); err != nil {
		li.dead = true
	}
	return li
}

// path returns the file's path, "" when creation failed or the stream died.
func (li *liveIssues) path() string {
	if li == nil {
		return ""
	}
	li.mu.Lock()
	defer li.mu.Unlock()
	if li.dead || li.f == nil {
		return ""
	}
	return li.f.Name()
}

// Write tees one issue line. Errors stick locally: the stream goes dead
// (path clears, later writes no-op) — the tee must never surface an error
// into the durable issueLogger's sticky l.err.
func (li *liveIssues) Write(p []byte) (int, error) {
	li.mu.Lock()
	defer li.mu.Unlock()
	if li.dead || li.f == nil {
		return 0, io.ErrClosedPipe
	}
	n, err := li.f.Write(p)
	if err != nil {
		li.dead = true
	}
	return n, err
}

// Close closes the file once; the file itself stays behind.
func (li *liveIssues) Close() {
	if li == nil {
		return
	}
	li.mu.Lock()
	defer li.mu.Unlock()
	if li.f != nil {
		_ = li.f.Close()
		li.f = nil
	}
}

// monitorDiagnostics collects plain diagnostics written by the poll and unit
// on the same goroutine. Keep retries from turning exit into a transcript.
type monitorDiagnostics struct {
	dbg     *debugLogger
	lines   []string
	omitted int
}

func (d *monitorDiagnostics) Write(p []byte) (int, error) {
	line := strings.TrimSuffix(string(p), "\n")
	d.dbg.Event("diagnostic: %s", line)
	for _, seen := range d.lines {
		if line == seen {
			return len(p), nil
		}
	}
	if len(d.lines) == 20 {
		d.omitted++
	} else {
		d.lines = append(d.lines, line)
	}
	return len(p), nil
}

func (d *monitorDiagnostics) flush(w io.Writer) {
	for _, line := range d.lines {
		fmt.Fprintln(w, line)
	}
	if d.omitted > 0 {
		fmt.Fprintf(w, "sfl: %d more monitor diagnostics omitted\n", d.omitted)
	}
	d.lines, d.omitted = nil, 0
}

// monitorCandidate is one regular file the poll found, with the (size, mtime)
// pair the stability gate watches.
type monitorCandidate struct {
	path string
	key  string // canonical seen/excluded/gate key
	info os.FileInfo
}

// monitorStamp is the content-aware session-seen mark: the (size, mtime) pair
// the WALK observed when the unit was marked. The filter skips only a file
// that still matches both — a same-path replacement (either delta) re-runs.
// Residual blind spot (accepted, the rclone-documented one): a same-size
// rewrite that leaves mtime untouched stays hidden.
type monitorStamp struct {
	size  int64
	mtime time.Time
}

func monitorStampOf(info os.FileInfo) monitorStamp {
	return monitorStamp{size: info.Size(), mtime: info.ModTime()}
}

func (s monitorStamp) matches(info os.FileInfo) bool {
	if s.size < 0 {
		return true // blanket mark (absent VolumeSet sibling): any file hides
	}
	return s.size == info.Size() && s.mtime.Equal(info.ModTime())
}

// monitorCandidates walks the watched folder for fresh REGULAR FILES the
// normal discovery filters would accept (sflog.IsSourceCandidate: archive,
// split part, password file, or — with envExtra — env/key file) that are not
// yet ingested (seen) and not excluded (this session's exact generated
// artifacts). os.Stat (not the DirEntry) resolves symlinks the same way
// normal discovery accepts a symlinked source, and skips broken links and
// non-regular nodes; directories are never candidates — v1 ingests regular
// files only, so env/tdata dirs are skipped (§II.3; env captures inside
// archives still work). A non-matching file is not a candidate at all: no
// run, no row, no seen entry.
// monitorKey canonicalizes a path for the seen/excluded/gate sets: the loop
// compares discovered input paths (spelled relative to the watched directory)
// against run output paths (absolute, possibly written through a symlinked
// -o directory), so both sides fold to symlink-resolved canonical paths —
// a symlink alias between -o and the watched tree cannot slip an artifact
// past the exclusion (4th review fix 3).
func monitorKey(path string) (string, error) {
	if real, err := pathident.CanonicalProspective(path); err == nil {
		return real, nil
	}
	return absClean(path)
}

// onSkip (optional, at most one) hears every unreadable subtree the walk
// skipped: one unreadable subdirectory must not abort the whole walk —
// every poll would abort identically and nothing would ever ingest. An
// unreadable ROOT still returns its error (the poll reports it and keeps
// polling): SkipDir from the root callback would end the walk as a silent
// clean nil with zero candidates.
func monitorCandidates(root string, envExtra bool, seen map[string]monitorStamp, excluded map[string]struct{}, onSkip ...func(path string, err error)) ([]monitorCandidate, error) {
	var out []monitorCandidate
	// WalkDir does not descend into a symlinked root; resolve it once so
	// a dir symlink as the watched root discovers. A broken root falls
	// through to WalkDir's own root error — the same lstat diagnostic
	// the poll reports every (transient) failure.
	if info, serr := os.Stat(root); serr == nil {
		root = discover.WalkRoot(root, info)
	}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			for _, f := range onSkip {
				f(path, err)
			}
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		// os.Stat follows symlinks (WalkDir's entry type is the link
		// itself); an unresolvable or non-regular node is not a candidate.
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		if !sflog.IsSourceCandidate(path, envExtra) {
			return nil
		}
		key, err := monitorKey(path)
		if err != nil {
			return nil // unresolvable spelling: not a candidate this poll
		}
		if st, ok := seen[key]; ok && st.matches(info) {
			return nil
		}
		if _, ok := excluded[key]; ok {
			return nil
		}
		out = append(out, monitorCandidate{path: path, key: key, info: info})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	return out, nil
}

// monitorMarkSeen records a unit — the head and every on-disk multi-volume
// sibling its run ingested — as session-seen with the WALK-TIME (size, mtime)
// stamps (monitorStamp), so the next poll skips files that still match both;
// a same-path replacement re-discovers and re-runs. A VolumeSet sibling that
// was NOT on disk keeps the old blanket mark (a wildcard -1-size sentinel —
// its stamp matches every file, so it stays hidden like the old path-only
// mark): when it arrives later it joins its set with the head already
// seen/filtered, never approvable — a real stamp would only pend forever.
func monitorMarkSeen(seen map[string]monitorStamp, u monitorUnit) {
	marked := map[string]struct{}{u.head.key: {}}
	seen[u.head.key] = monitorStampOf(u.head.info)
	for _, p := range u.parts {
		if _, dup := marked[p.key]; dup {
			continue
		}
		marked[p.key] = struct{}{}
		seen[p.key] = monitorStampOf(p.info)
	}
	for _, p := range sflog.VolumeSet(u.head.path) {
		if k, err := monitorKey(p); err == nil {
			if _, ok := marked[k]; !ok {
				seen[k] = monitorStamp{size: -1}
			}
		}
	}
}

// monitorUnit is one approvable batch item: a single source file, or a
// multi-part archive set collapsed onto its head part (H2). A set is one
// unit — one run through the head (the engine expands it to the full
// on-disk set), one row slot, size summed over the set's present parts —
// and is approvable only when EVERY present part is a candidate (complete)
// and stable, so a stable .001 can no longer ingest a still-growing .002
// and stable sibling parts no longer schedule redundant runs.
type monitorUnit struct {
	head     monitorCandidate
	parts    []monitorCandidate
	complete bool // every on-disk part of the set is a candidate
}

func (u monitorUnit) size() int64 {
	var n int64
	for _, p := range u.parts {
		n += p.info.Size()
	}
	return n
}

// Recheck membership as well as snapshots: run expands the head to the
// current on-disk set, so a newly arrived part must go through the gate too.
func (u monitorUnit) unchanged() bool {
	paths := sflog.VolumeSet(u.head.path)
	if len(paths) != len(u.parts) {
		return false
	}
	for i, p := range u.parts {
		if paths[i] != p.path {
			return false
		}
		info, err := os.Stat(p.path)
		// Windows SameFile reopens both paths, not their Stat snapshots.
		if err != nil || !info.Mode().IsRegular() ||
			p.info.Size() != info.Size() || !p.info.ModTime().Equal(info.ModTime()) ||
			(runtime.GOOS != "windows" && !os.SameFile(p.info, info)) {
			return false
		}
	}
	return true
}

// monitorUnits groups the poll's candidates into ingestion units. Split and
// multi-volume parts of one logical set collapse into a single unit headed by
// the set's first on-disk part: a candidate naming a set carries the full
// set (sflog.VolumeSet), so sibling candidates join via the parts the head
// names; everything else (plain archives, password dumps, env files) is its
// own single-file unit.
func monitorUnits(cands []monitorCandidate) []monitorUnit {
	keyOf := func(p string) string {
		k, err := monitorKey(p)
		if err != nil {
			return ""
		}
		return k
	}
	// setKey -> ordered on-disk set (head first); part key -> its set's head
	// key. Only a set-head (or old-style continuation) candidate carries the
	// full set; other continuations name just themselves.
	sets := map[string][]string{}
	partHead := map[string]string{}
	for _, c := range cands {
		vs := sflog.VolumeSet(c.path)
		if len(vs) < 2 {
			continue
		}
		headKey := keyOf(vs[0])
		if headKey == "" {
			continue
		}
		if _, ok := sets[headKey]; !ok {
			sets[headKey] = vs
		}
		for _, p := range vs {
			if k := keyOf(p); k != "" {
				partHead[k] = headKey
			}
		}
	}
	byKey := make(map[string]monitorCandidate, len(cands))
	for _, c := range cands {
		// First wins: candidates are path-sorted, so the smallest
		// spelling of a path (a real file beats a symlink alias spelled
		// later) is the deterministic representative.
		if _, ok := byKey[c.key]; !ok {
			byKey[c.key] = c
		}
	}
	var units []monitorUnit
	headDone := map[string]bool{}
	// unitKeys dedupes STANDALONE units by canonical key: a source and
	// its symlink alias are two candidates sharing one key (monitorKey
	// canonicalizes through the link), and both would schedule identical
	// work. The first (path-sorted) spelling wins; the survivor's
	// outcome marks its canonical key seen (monitorMarkSeen), which
	// covers the dropped alias's spelling too — both fold to the same
	// key.
	unitKeys := map[string]struct{}{}
	for _, c := range cands {
		headKey, inSet := partHead[c.key]
		if !inSet {
			if _, dup := unitKeys[c.key]; dup {
				continue
			}
			unitKeys[c.key] = struct{}{}
			// Standalone source: its own single-file unit.
			units = append(units, monitorUnit{head: c, parts: []monitorCandidate{c}, complete: true})
			continue
		}
		// Set member: the set is emitted once, keyed by its head. A head
		// that is not itself a candidate (seen or excluded) leaves the set
		// incomplete — it never becomes approvable, so the set cannot run
		// half-seen.
		if headDone[headKey] {
			continue
		}
		headDone[headKey] = true
		u := monitorUnit{complete: true}
		if h, ok := byKey[headKey]; ok {
			u.head = h
			u.head.path = sets[headKey][0] // use the real set spelling, not an alias
		} else {
			u.head, u.complete = c, false
		}
		for _, p := range sets[headKey] {
			part, ok := byKey[keyOf(p)]
			if !ok {
				u.complete = false
				continue
			}
			part.path = p
			u.parts = append(u.parts, part)
		}
		units = append(units, u)
	}
	return units
}

// monitorBatch is the ticker-visible state of one poll-batch: the RUNNING
// row index, the batch's unit count, how many units completed cleanly, and
// the current unit's Progress the render ticker polls for a live fraction.
// Guarded by mu (the ticker polls concurrently with the loop).
type monitorBatch struct {
	mu    sync.Mutex
	row   int
	files int
	done  int
	prog  *sflog.Progress
	// names is the current batch's basenames (launch order): the second
	// box's content. Since item 22 (2026-12-02 owner ruling) a name
	// enters at its unit's LAUNCH (addIngested at the run:start site,
	// dry-run gated) and is trimmed by any arm that ends the unit
	// without ingestion (removeIngested). Item 64 (b), 2026-12-03 owner
	// ask: the batch-end flip RESETS the box to the idle state on every
	// batch-terminal outcome (the flipClear inside the status arm's
	// displayMu hold) — the names belong to the run in progress, no
	// leftover rows after it completes. The ONLY names that survive a
	// flip are the item-28 STOPPED-with-yield keep (2026-12-03 owner
	// ruling — the session exits right after, so no idle frame can
	// render a leftover). A real batch's begin(row, files) clears it
	// (a new batch is a fresh window); the idle form begin(-1, 0)
	// touches only the ticker feed.
	names []string
}

// begin sets the batch's ticker-visible state. A real batch (row >= 0)
// is a fresh window: it also clears names. The idle form begin(-1, 0)
// resets only the ticker feed (row -1 = SetPct no-op, prog nil = no live
// fraction) and leaves the box's names untouched — item 64 (b)'s idle
// reset is the flip arm's flipClear, not begin.
func (b *monitorBatch) begin(row, files int) {
	b.mu.Lock()
	b.row, b.files, b.done = row, files, 0
	b.prog = nil
	if row >= 0 {
		b.names = nil
	}
	b.mu.Unlock()
}

// addIngested records one unit's basename at its LAUNCH (item 22,
// 2026-12-02 owner ruling: the box lists the batch's staged units under
// the Ingesting title while each run is in flight), appended in launch
// order. The clean and salvage completion arms no longer add: a unit that
// ends without ingestion is TRIMMED by removeIngested, and the flip
// resets the box to idle on every batch-terminal outcome (item 64 b) —
// the 2026-11-25 glass-half-full lock survives in the ROW's data cells
// (a salvage-yield FAILED batch renders its U/D/R) and in the box WHILE
// the batch runs, never as leftover rows after it completes. Dry-run
// gates the call at the launch site: nothing is ingested, so nothing is
// listed.
func (b *monitorBatch) addIngested(name string) {
	b.mu.Lock()
	b.names = append(b.names, name)
	b.mu.Unlock()
}

// removeIngested trims the FIRST matching name (item 22): every arm that
// ends a LAUNCHED unit without ingestion calls it, so the box never
// advertises a unit the run did not keep. No-op when the name is absent.
func (b *monitorBatch) removeIngested(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, n := range b.names {
		if n == name {
			b.names = append(b.names[:i], b.names[i+1:]...)
			break
		}
	}
}

// clearIngested empties the box (names = nil): the batch-end flip calls
// it (flipClear) on every batch-terminal outcome (item 64 b, 2026-12-03
// owner ask) INSIDE the status arm's displayMu hold — a zero-yield
// FAILED, dropped still-downloading, interrupted-with-nothing, DONE or
// salvage-yield FAILED batch must never leave file rows behind the
// waiting line. The only keep is the item-28 STOPPED-with-yield frame
// (2026-12-03 owner ruling; the session exits right after).
func (b *monitorBatch) clearIngested() {
	b.mu.Lock()
	b.names = nil
	b.mu.Unlock()
}

// running reports whether a batch is live (row >= 0): the ingested box's
// title keys on it — Ingesting while a batch runs, Ingested otherwise
// (item 22, 2026-12-02 owner ruling; sfu's live.running twin). The
// countdown is deliberately not part of it.
func (b *monitorBatch) running() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.row >= 0
}

// ingested snapshots the current batch's names for the render ticker.
func (b *monitorBatch) ingested() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.names) == 0 {
		return nil
	}
	out := make([]string, len(b.names))
	copy(out, b.names)
	return out
}

func (b *monitorBatch) startFile(prog *sflog.Progress) {
	b.mu.Lock()
	b.prog = prog
	b.mu.Unlock()
}

func (b *monitorBatch) fileDone() {
	b.mu.Lock()
	b.done++
	b.mu.Unlock()
}

// tick is the ticker-visible RUNNING row state: the batch fraction —
// (units done so far + the current unit's live fraction) / batch count
// (§II.5) — and the current unit's phase label for the `pct% (step)` data
// cell. The fraction comes from TUIStatSnapshot, not the raw Fraction():
// the snapshot is per-phase and honest (it carries the phaseHistory and
// phaseIngest overrides), so an -od batch advances through the library
// ingest instead of freezing at the extract bar's 100% (#2/#3).
func (b *monitorBatch) tick() (row int, pct float64, step string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.files == 0 {
		return b.row, 0, ""
	}
	frac := 0.0
	if b.prog != nil {
		snap := b.prog.TUIStatSnapshot(0, time.Now())
		frac = snap.Fraction
		step = snap.Phase
	}
	return b.row, (float64(b.done) + frac) / float64(b.files), step
}

// monitorTotals accounts for every clean unit at exit, including one whose
// post-ingest deletion failed. The run-row count itself lives in the table
// (Table.Count — one row per poll-batch); the summary and badge read it
// there, never here. The live subtitle reads only published DONE batches.
// The ticker reads the subtitle and skip badge under mu.
type monitorTotals struct {
	mu        sync.Mutex
	u, d      int64
	r         int64
	env       envStats
	ck        cookieStats
	ckHit     map[string]struct{} // session union of matched -cookies entries
	skip      int64
	names     []string
	published monitorPublished
	// item-64 (a) `Library loaded` badge latch: libLoaded once an ingest
	// library scan completed; libFailed sticky — the first library-load
	// failure hides the badge for the REST of the session (no flicker
	// re-entry), elapsed color unchanged.
	libLoaded, libFailed bool
}

// observeLibrary folds one unit's library outcome into the session latch.
// A failure sticks (observeLibrary refuses to re-set libLoaded afterwards);
// a success shows the badge unless a failure already latched.
func (t *monitorTotals) observeLibrary(ok, failed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if failed {
		t.libFailed = true
		return
	}
	if ok && !t.libFailed {
		t.libLoaded = true
	}
}

// libraryBadge reports whether the header renders `Library loaded` (item 64 a).
func (t *monitorTotals) libraryBadge() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.libLoaded && !t.libFailed
}

type monitorPublished struct {
	// done counts BATCHES THAT PUBLISHED: DONE batches plus FAILED-with-data
	// ones (A1, 2026-11-29 owner). STOPPED and skip-only never publish; its
	// only consumer is the subtitle zero-gate.
	done, u, d, r int64
}

// publish adds one published batch (DONE, or FAILED with filesDone > 0 per
// A1); the display lock must cover Finish/Fail and this call.
func (t *monitorTotals) publish(u, d, r int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.published.done++
	t.published.u += u
	t.published.d += d
	t.published.r += r
}

// addRun folds one unit's ingest sums into the session Σ — data rows
// (Unique/Envs/Dupes/Removed/Cookies) are per-unit sums by design. The run
// ROW count is the table's (Table.Count), not a per-unit counter.
func (t *monitorTotals) addRun(name string, u, d, r int64, env envStats, ck cookieStats) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.u += u
	t.d += d
	t.r += r
	t.env.add(env)
	t.ck.entries += ck.entries
	t.ck.victims += ck.victims
	if t.ckHit == nil {
		t.ckHit = make(map[string]struct{}, len(ck.hits))
	}
	for _, h := range ck.hits {
		t.ckHit[h] = struct{}{}
	}
	if name != "" {
		t.names = append(t.names, name)
	}
}

// cookieHits returns the session's union of -cookies list entries hit by ≥1
// kept row, sorted — the session coverage line's hit set.
func (t *monitorTotals) cookieHits() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]string, 0, len(t.ckHit))
	for h := range t.ckHit {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

func (t *monitorTotals) namesSnapshot() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.names) == 0 {
		return nil
	}
	out := make([]string, len(t.names))
	copy(out, t.names)
	return out
}

func (t *monitorTotals) addSkipped() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.skip++
}

func (t *monitorTotals) snapshot() (u, d, r, skipped int64, env envStats, ck cookieStats) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.u, t.d, t.r, t.skip, t.env, t.ck
}

// monitorSubtitle wraps whole segments under the M in MONITOR. Only a
// segment wider than the entire budget is clamped.
func monitorSubtitle(totals *monitorTotals, width, titleStart int) []string {
	totals.mu.Lock()
	published := totals.published
	totals.mu.Unlock()
	if published.done == 0 {
		return nil
	}
	u, d, r := published.u, published.d, published.r
	total := u + d + r
	pct := func(v int64) int {
		if total == 0 {
			return 0
		}
		return int(math.Round(float64(v) / float64(total) * 100))
	}
	segs := []string{
		fmt.Sprintf("unique %d (%d%%)", u, pct(u)),
		fmt.Sprintf("dupes %d (%d%%)", d, pct(d)),
		fmt.Sprintf("rejected %d (%d%%)", r, pct(r)),
	}
	budget := max(1, width-titleStart-sflLeftPad)
	indent := strings.Repeat(" ", titleStart)
	// Raw ansi.Truncate is safe here: recap segs are fmt/Sprintf ASCII by
	// construction (item 90 review N2) — route through tuiframe.TruncateToBudget
	// if this class ever carries wide graphemes.
	line := func(s string) string { return indent + sflMutedStyle.Render(ansi.Truncate(s, budget, "…")) }
	var out []string
	cur := ""
	for _, s := range segs {
		cand := s
		if cur != "" {
			cand = cur + " · " + s
		}
		if cur == "" || tuiVisibleWidth(cand) <= budget {
			cur = cand
			continue
		}
		out = append(out, line(cur))
		cur = s
	}
	return append(out, line(cur))
}

// skipBadge renders the muted ` · skipped N` header badge — the session's
// history-skip events, kept in the header badge slot (#9). Empty when
// nothing was skipped.
func (t *monitorTotals) skipBadge() string {
	if _, _, _, skipped, _, _ := t.snapshot(); skipped > 0 {
		return fmt.Sprintf(" · skipped %d", skipped)
	}
	return ""
}

// summaryLines is the session exit summary — sfl's NORMAL exit shape:
// the sflDoneHeader (✓ COMPLETE left, the session elapsed flush right)
// over the standard recap rows carrying the monitor session's numbers:
// runs (the table's run-row count — one row per poll-batch, including
// FAILED and STOPPED rows: exactly what the final table renders), the
// session Σ in full letters, and skipped files. Every row but Runs is a
// per-unit sum. Prints on pipes too (a final state, not a frame); -silent
// suppresses it with the other recap prose.
func (t *monitorTotals) summaryLines(elapsed time.Duration, width int, runs int, badgePath, shinyPath string) []string {
	u, d, r, skipped, env, ck := t.snapshot()
	// Quiet only when the table has NO run rows and nothing was skipped —
	// the box must never disagree with the final table, so any session the
	// table renders (all-failed, all-STOPPED, failed-then-skip) shows its
	// real row count here. This supersedes the old unit-counted quiet rule
	// ("an all-failed session stays quiet because 'Runs 0' would misread"):
	// with Runs carrying the table's row count that misread is void.
	if runs == 0 && skipped == 0 {
		return nil
	}
	removed := sflCountStyle.Render(formatInt(int(d+r))) + sflMutedStyle.Render(" "+plural.Noun(int(d+r), "line", "lines"))
	if r > 0 {
		removed += sflMutedStyle.Render(" · " + formatInt(int(r)) + " rejected")
	}
	body := []string{
		recapRow("Runs", sflCountStyle.Render(formatInt(int(runs)))),
		recapRow("Unique", sflUniqueStyle.Render(formatInt(int(u)))),
	}
	// -cookies session rollup, before Envs like the one-shot recap; the
	// row is activation-gated (cookieRecapActive, staged at runMonitor
	// start from cfg.Cookies) and renders zero-match muted — never
	// counter-gated.
	if cookieRecapActive {
		var ckVal string
		if ck.entries > 0 {
			ckVal = sflCountStyle.Render(formatInt(int(ck.entries))) +
				sflMutedStyle.Render(" matched cookies")
		} else {
			ckVal = sflMutedStyle.Render("0 matched cookies")
		}
		if ck.victims > 0 {
			ckVal += sflMutedStyle.Render("  ·  ") +
				sflCountStyle.Render(formatInt(int(ck.victims))) +
				sflMutedStyle.Render(" "+plural.Noun(int(ck.victims), "victim", "victims"))
		}
		body = append(body, recapRow("Cookies", ckVal))
		if ck.entries > 0 {
			// Session coverage line (item-56 fix 1): the union of list
			// entries hit across the session's units, silent ones named.
			hits := t.cookieHits()
			var silent []string
			for _, d := range cookieFilter.Domains() {
				found := false
				for _, h := range hits {
					if h == d {
						found = true
						break
					}
				}
				if !found {
					silent = append(silent, d)
				}
			}
			if len(hits)+len(silent) > 0 {
				cover := fmt.Sprintf("domains hit %d/%d", len(hits), len(hits)+len(silent))
				if len(silent) > 0 {
					cover += fmt.Sprintf(" · %d silent (%s)", len(silent), strings.Join(silent, ", "))
				}
				// Raw ansi.Truncate is safe here: the coverage line is an
				// ASCII format prefix + punycode domains by construction
				// (item 90 review N2) — route through tuiframe.TruncateToBudget
				// if this class ever carries wide graphemes.
				cover = ansi.Truncate(cover, width-2*sflLeftPad-2, "…")
				body = append(body, recapRow("", sflMutedStyle.Render(cover)))
			}
		}
		if ck.entries == 0 {
			body = append(body, recapRow("",
				sflMutedStyle.Render("cookies: 0 matched — nothing exported")))
		}
	} else if u > 0 {
		// Feature-off hint (item-56 fix 4): one muted line per session —
		// mirrors the one-shot recap's wording (no over-claim, C2).
		body = append(body, recapRow("",
			sflMutedStyle.Render("cookies: nothing exported")))
	}
	if env.secrets() > 0 {
		envVal := sflCountStyle.Render(formatInt(int(env.copied))) + sflMutedStyle.Render(" copied")
		if env.deduped > 0 {
			envVal += sflMutedStyle.Render("  ·  ") +
				sflCountStyle.Render(formatInt(int(env.deduped))) +
				sflMutedStyle.Render(" dupes")
		}
		if env.dirs > 0 {
			envVal += sflMutedStyle.Render("  ·  ") +
				sflCountStyle.Render(formatInt(int(env.dirs))) +
				sflMutedStyle.Render(" "+plural.Noun(int(env.dirs), "tdata folder", "tdata folders"))
		}
		body = append(body, recapRow("Envs", envVal))
	}
	body = append(body,
		recapRow("Dupes", sflCountStyle.Render(formatInt(int(d)))),
		recapRow("Removed", removed),
	)
	if skipped > 0 {
		body = append(body, recapRow("Skipped", sflCountStyle.Render(formatInt(int(skipped)))))
	}
	out := []string{"", "", ""}
	out[1] = sflDoneHeader(false, elapsed, width)
	out = append(out, sflGradientBox(body, width, gradStart, gradEnd)...)
	if badgePath != "" {
		out = append(out, renderSflBadgeFooter([]string{badgePath}, sflByteStyle, sflMutedStyle)...)
	}
	if shinyPath != "" {
		accepted := u + d
		pct := 0.0
		if accepted > 0 {
			pct = float64(u) / float64(accepted) * 100
		}
		out = append(out, tuishiny.Box(pct, shinyPath, width)...)
	}
	return out
}

var sflMonitorZeroStyle = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "240", Dark: "245"}).Bold(false)

// monitorIngestedBody builds the second box's fixed body: the muted title
// over five file slots — `Ingesting` while the batch runs, `Ingested`
// otherwise (item 22, 2026-12-02 owner ruling) — over the current batch's
// ingested basenames most-recent-last. Past five files the END four stay
// and the fifth slot becomes a muted `+ N more` (N = the exact cropped
// count); fewer pad with blanks — the body is always six lines, never any
// taller.
func monitorIngestedBody(names []string, running bool, bodyW int) []string {
	title := "Ingested"
	if running {
		title = "Ingesting"
	}
	// Names are sanitized for display (sanitizeBoxName): a raw basename
	// with cursor-mutating escapes would render its border off-grid.
	sanitized := make([]string, len(names))
	for i, n := range names {
		sanitized[i] = sanitizeBoxName(n)
	}
	slots, moreRow := tuiframe.SplitColumns(sanitized, bodyW, monitorIngestedSlots)
	out := make([]string, 0, monitorIngestedSlots+1)
	out = append(out, sflMutedStyle.Render(title))
	for i, row := range slots {
		if i == moreRow {
			out = append(out, sflMutedStyle.Render(row))
		} else {
			out = append(out, row)
		}
	}
	return out
}

// monitorIngestedBodyIdle is the frame-side body: today's box, with the
// static `Waiting for next ingest…` title swapped in for the EMPTY idle
// state only (item 31, 2026-12-03 owner pick; item 40 static color — the
// breathing animation is removed). A run in flight keeps the Ingesting
// title (item 22). Item 64 (b): names standing render the Ingested list
// ONLY on the item-28 STOPPED-with-yield frame — every batch-terminal
// flip resets the box to this idle state. The swap itself is clock-free:
// the title renders
// monitorIdleWaitingStyle, one static color, byte-identical every tick.
func monitorIngestedBodyIdle(names []string, running bool, bodyW int) []string {
	body := monitorIngestedBody(names, running, bodyW)
	if !running && len(names) == 0 && len(body) > 0 {
		body[0] = monitorIdleWaitingStyle.Render(monitorIdleWaitingText)
	}
	return body
}

// monitorFrameLines composes the live -monitor frame in the product's own
// frame shape (tui.go): blank, header (spinner + tag left, elapsed flush
// right), the muted per-counter session-Σ subtitle lines aligned to MONITOR
// (percented, wrapping — no `total:` prefix), ONE muted horizontal rule
// under the title block (the same design the table's header rule uses), a
// blank, the table rows inside the gradient box, then the footer. The
// MONITOR tag carries the countdown to the next sweep (next), rounded up,
// live per render tick, and the muted `skipped N` badge (#9). The subtitle
// shows after the first DONE batch. The ingested box's title keys on
// `running` (item 22, 2026-12-02 owner ruling): `Ingesting` while the
// batch runs, `Ingested` otherwise. Rows render through RenderStyled with the
// palette-matched DefaultStyles() — this composes only for a TTY; pipes keep
// plain Render (zero ANSI). Table layout uses the actual body budget, and
// the composed frame is clamped in case the box minimum exceeds it.
func monitorFrameLines(tbl *monitortable.Table, started time.Time, next time.Time, totals *monitorTotals, issuesPath string, ingested []string, running bool) []string {
	now := time.Now()
	width := termWidth()
	rem := int(math.Ceil(time.Until(next).Seconds()))
	if rem < 0 {
		rem = 0 // a sweep/batch is running: due now
	}
	const toolTag = "[sfl] "
	tag := sflOkStyle.Render(fmt.Sprintf(toolTag+"MONITOR (%ds)", rem))
	if rem == 0 {
		tag = sflOkStyle.Render(toolTag+"MONITOR") + " " + sflMonitorZeroStyle.Render("(0s)")
	}
	if badge := totals.skipBadge(); badge != "" {
		tag += "  " + sflMutedStyle.Render(badge)
	}
	spinner := sflSpinnerStyle.Render(spinnerFrame(now))
	// item-64 (a) `Library loaded` badge: shown for the whole session the
	// library is loaded (the sticky latch), including while a batch runs —
	// the badge keeps its static hue while the clock fades (no-animation
	// reading). headerLine self-yields the badge below its fit threshold
	// (pad >= 1), which includes the binding below-40-cols rule.
	libBadge := ""
	if totals.libraryBadge() {
		libBadge = libBadgeStyle.Render("Library loaded")
	}
	header := headerLine(spinner, tag, now.Sub(started), width, libBadge)
	sub := monitorSubtitle(totals, width, tuiVisibleWidth(headerPrefix(spinner)+toolTag))
	out := []string{"", header}
	out = append(out, sub...)
	// The title rule spans the frame's plain-line width at the frame
	// indent — the same ─ family the table's header rule draws, so
	// header, rule and box read as one design. Below the 8-column
	// minimum (2*sflLeftPad) the repeat count would go negative — the
	// render goroutine must never panic on a squeezed terminal, so the
	// rule is omitted instead.
	if rule := width - 2*sflLeftPad; rule > 0 {
		out = append(out, sflIndent+sflMutedStyle.Render(strings.Repeat("─", rule)))
	}
	out = append(out, "")
	// The table renders only what the terminal height leaves after the
	// chrome, budgeted in PHYSICAL lines: a DONE row is 3-5 lines (one
	// per U/D/R counter plus the optional S secrets and C cookies lines),
	// so a row cap cannot bound the frame — pass the line budget (the
	// subtitle's wrap lines shrink it) and let the table drop whole
	// oldest rows, or clip a single oversized row's continuations, to
	// fit so the footer is never clipped by the table. The live issues path
	// block (under the table, before the footer) subtracts its actual
	// composed lines the same way — it is conditional (nil when creation
	// failed), so no line is reserved in the fixed chrome.
	issues := monitorIssuesPathBlock(issuesPath, width)
	// The ingested box reserves its fixed height from the table budget; on
	// a terminal that cannot afford it without clipping the footer (short
	// terminal × wrapped subtitle) it is OMITTED — the same omit-don't-clip
	// rule as the issues block — and the table budgets on the pre-box
	// height.
	ingH := monitorIngestedBoxHeight
	if monitorTermHeight()-1-monitorFrameChrome-(len(sub)-1)-ingH < 7 {
		// Below the old table floor (header + rule + the 5-line DONE
		// row) the box cannot be afforded: omit it — the same
		// omit-don't-clip rule as the issues block — and budget the
		// table on the pre-box height.
		ingH = 0
	}
	avail, omitIssues := monitorTableBudget(monitorTermHeight(), len(sub), len(issues), ingH)
	if omitIssues {
		// The block can't be afforded without flooring the table back
		// over the terminal budget (narrow terminal × deep path wrap, or
		// wrapped subtitle + tall block). Omit the block — the same
		// omit-don't-clip rule as the title rule — and restore the
		// pre-block table budget: a clipped footer would corrupt the
		// live screen, and the path stays discoverable via the durable
		// per-run issue logs.
		issues = nil
	}
	var body []string
	if budget := max(0, width-2*sflLeftPad-6); budget > 0 {
		body = tbl.RenderStyledMaxLines(monitorMaxRows, avail, budget, monitortable.DefaultStyles())
	}
	// The Ingested box sits ABOVE the run table (owner ruling, 2026-12-01:
	// the run list keeps expanding and would push a bottom box out of
	// frame; the file box is fixed-size with no incrementals). Same
	// builders/geometry; the budget reservation is order-independent.
	if ingH != 0 {
		// The empty idle state shows the static waiting title (item 31,
		// 2026-12-03 owner pick; item 40 removed the breathing animation —
		// one fixed color, no clock input anywhere in the swap).
		// Item 64 (c): the engine's body width is boxInner(width) — the
		// SAME value sflGradientBox pads the composed rows to (its 24-cell
		// minimum clamp preserved: below the clamp the layout is the
		// single-column arm by the width guard, layout-only).
		out = append(out, sflGradientBox(monitorIngestedBodyIdle(ingested, running, boxInner(width)), width, gradStart, gradEnd)...)
	}
	out = append(out, sflGradientBox(body, width, gradStart, gradEnd)...)
	out = append(out, issues...)
	out = append(out, monitorFooterLines(width)...)
	for i, line := range out {
		out[i] = trimToDisplayWidth(line, width)
	}
	return out
}

// monitorTableBudget sizes the monitor table's physical-line budget from the
// terminal height, the composed subtitle lines and the issues-path block.
// Second return: the issues block cannot be afforded (caller omits it and
// uses the restored pre-block budget). The floor targets the 5-line DONE row
// (U/D/R+S+C, 2026-11-29 N2 — the old floor 6 was sized for the 4-line
// DONE+S era) but never applies past the terminal: flooring past rows-1 is
// exactly the footer clip N2 fixed — a tighter honest budget lets the table
// clip the newest row's continuation lines instead. The returned budget is
// always positive: maxLines <= 0 would DISABLE the table's line cap entirely
// (RV-fix-A F3), so a ≤15-row terminal with a wrapped subtitle still gets the
// identity-line minimum (header + rule + one row) and clips from there.
func monitorTableBudget(height, subLines, issues, ingested int) (avail int, omitIssues bool) {
	avail = height - 1 - monitorFrameChrome - (subLines - 1) - issues - ingested
	if avail < 7 && issues > 0 {
		// The block cannot be afforded: omit it and restore the
		// pre-block budget.
		omitIssues = true
		issues = 0
		avail = height - 1 - monitorFrameChrome - (subLines - 1) - ingested
	}
	if avail < 7 && avail+issues >= 7 {
		// Floor to the 5-line DONE row (U/D/R+S+C, 2026-11-29 N2 — the
		// old floor 6 was sized for the 4-line DONE+S era) — but only
		// when the terminal affords it: flooring past rows-1 is exactly
		// the footer clip N2 fixed.
		avail = 7
	} else if avail < 3 {
		// Never pass a non-positive (or sub-minimum) maxLines: <=0
		// disables the table's line cap entirely (RV-fix-A F3). The
		// identity-line minimum (header + rule + one row) still renders
		// and clips.
		avail = 3
	}
	return avail, omitIssues
}

// monitorCtrlCHint is the muted ctrl+c hint, LEFT-aligned at the frame's
// shared indent — mirroring the frost footer's right-aligned open-source
// tagline on the opposite side (2026-11-22 feedback round, superseding the
// iteration-2 right-flush lock).
func monitorCtrlCHint() string {
	return sflIndent + sflMutedStyle.Render("ctrl+c to quit")
}

// monitorFooterLines is the frame footer plus the muted ctrl+c hint — the
// live frame only; pipe snapshots never carry it.
func monitorFooterLines(width int) []string {
	return append(footerLines(width), monitorCtrlCHint())
}

// monitorIssuesPathBlock renders the live-frame path line under the table:
// the Summary path-footer shape (renderSflPathFooter — blank separator, one
// label line, path lines wrapped on '/'), wrapped at the FRAME's own budget
// (termWidth, not termWidthFull) so a long temp path wraps into full lines
// the frame's trim pass never has to clip with '…'. nil when there is no
// live path (creation failed / stream dead). The label is muted, not the
// per-run summary's warn tone: the live file exists from launch with zero
// issues — amber would read as an alert on every session.
func monitorIssuesPathBlock(path string, width int) []string {
	if path == "" {
		return nil
	}
	pathW := width - sflLeftPad
	if pathW < 8 {
		pathW = 8
	}
	pad := strings.Repeat(" ", sflLeftPad)
	var out []string
	for i, line := range pathdisp.LeanPlain("Issues", []string{path}, pathW) {
		if i == 0 {
			out = append(out, "") // renderSflPathFooter's blank separator
		}
		out = append(out, pad+sflMutedStyle.Render(line))
	}
	return out
}

// printMonitorSnapshot writes one plain table snapshot to stderr — the PIPE
// shape of -monitor (stderr not a terminal): no ANSI, no box, one snapshot per
// actual state change (see runMonitor), never one per tick.
func printMonitorSnapshot(tbl *monitortable.Table) {
	for _, ln := range tbl.Render(monitorMaxRows, 0) {
		fmt.Fprintln(stderrFile, ln)
	}
}

// runMonitor drives the -monitor loop (§II.5). One table row per poll-batch;
// each approved unit runs through the existing single-input run() path with
// the per-run TUI suppressed and (table mode) the recap surfaces quiet — the
// table owns the screen. On a terminal the table renders as the product's own
// live frame (alt screen, in-place redraw every tick and at each row
// transition); on a pipe it prints one plain snapshot per actual state change.
// -monitor -no-tui keeps the plain per-run recap output instead of any table;
// -json (any target) disables the table too — the NDJSON stream is the output
// (§II.7). Ctrl+C stops the current unit through run()'s own graceful path,
// stops the row, leaves the alt screen, prints the final snapshot (TTY) and
// exits 130 — the loop owns the exit; a second Ctrl+C force-exits from the
// signal machinery as usual.
func runMonitor(cfg runConfig, interval time.Duration) error {
	// M8: under -monitor ANY enabled -json target disables the table —
	// NDJSON is the output (§II.7); -no-tui keeps plain per-run recaps.
	tableOn := !cfg.NoTUI && cfg.JSONOut == ""
	// Table mode owns the screen: quiet per-run recaps while the table
	// renders; with the table off (-json, -no-tui) the plain per-run recap
	// output stays (sfu's shape — its code comment says recaps stay),
	// and -silent's own QuietRecap suppresses everything (§II.6).
	quietRecap := cfg.QuietRecap || tableOn

	// Session totals: stage the -cookies recap gate here from cfg — the
	// activation flag, never a counter — so an all-skip session (units
	// history-skipped, no unit ever ran) still renders the summary's
	// Cookies row (zero-match muted). Monitor and one-shot never co-run.
	cookieRecapActive = cfg.Cookies != ""

	sessionCtx, cancelSession, sessionSignaled := reg.SignalContext()
	defer cancelSession()
	// interrupted reports a session-level stop: a real signal, or the
	// signalForce test seam (deterministic in-process interrupt tests).
	interrupted := func() bool {
		return sessionSignaled() || (signalForce != nil && signalForce())
	}

	tbl := monitortable.New()
	gate := monitortable.NewStabilityGate(monitorStabilityWindow)
	seen := make(map[string]monitorStamp)
	// Password-tagged hits are seen only for the current password file.
	// Keep them out of permanent seen so edits can evict them in-session.
	passwordSeen := make(map[string]struct{})
	excluded := make(map[string]struct{})
	// lastPoll tracks the previous poll's candidate keys so gate pendings
	// whose file vanished from the walk can be Forgotten (they would
	// otherwise sit in the gate forever).
	lastPoll := map[string]struct{}{}
	// walkSkipped: unreadable subtrees already reported (F4: once each).
	walkSkipped := map[string]struct{}{}
	// delRetry holds clean, recorded units whose -del deletion FAILED,
	// keyed by head key, with the recorded run's results: the unit stays
	// unmarked, the next poll's history-hit path re-attempts the deletion
	// through the same staged helpers, and marks seen only once deleted
	// (sfu's retryFailedDel shape). No row is fabricated for a retry —
	// the skip badge is the honest record.
	delRetry := map[string][]sflog.SourceResult{}
	// skipCounted: history-hit keys whose skip is already in the session
	// Σ (sfu's skipCounted idiom). The pre-check arm re-classifies an
	// undeletable hit EVERY poll (the delete retries next poll), and the
	// per-run late-hit arm re-approves a kept conditional hit — without
	// the guard each re-entry would inflate the header badge, exit
	// summary and session badge by one skip per poll.
	skipCounted := map[string]struct{}{}

	// session totals: the title badge's Σ and the exit summary (#4/#9/#11).
	session := &monitorTotals{}

	// v6 blocker 5: the -json FILE target opens ONCE per invocation
	// (O_TRUNC here) and its writer is shared by every per-unit run — a
	// per-run create would truncate this invocation's earlier runs. That
	// covers every FILE spelling, including a literal `-json=-` (a file
	// named "-", never stdout). Stdout needs no writer (each per-run
	// emitter writes the same fd). The existing in-tree collision
	// rejection runs first, unchanged.
	if err := validateJSONOutTarget(cfg); err != nil {
		return err
	}
	// The stream interval is argv-shape validation (M-11): reject it here,
	// before the loop starts, so a bad interval is a usage error (exit 2)
	// — not an immortal per-unit FAILED retry (each unit's run() would
	// return the same usage error on every poll).
	if cfg.JSONOut != "" && cfg.JSONEvery <= 0 {
		return &usageError{fmt.Errorf("invalid -json-every %v: must be positive", cfg.JSONEvery)}
	}
	// Same usage class: a -badge target inside (or on) the watched tree
	// would drop a new file the walk then keeps seeing — refuse at
	// startup (pre-loop, exit 2) instead of letting the first run write
	// it and exclude it after the fact. validateBadgeTarget compares
	// stamp-derived paths only once a stamp exists; here the watched
	// root (the input entry) is the check that matters.
	if err := validateBadgeTarget(cfg, ""); err != nil { // monitor: pre-stamp
		return err
	}
	// RR-6.6 for -monitor: -env secrets dirs land under the -o (else -od,
	// else CWD) dir. Nested in the watched tree, a RESTARTED session (the
	// excluded set is in-memory) re-ingests the previous session's copied
	// env files and -del deletes them. The classic sfl_<stamp>.txt output
	// is no discovery candidate, so only -env needs the refusal.
	if cfg.DeleteSources && cfg.Env {
		envDest := filepath.Dir(resolveEnvDir(cfg))
		dest, e1 := pathident.CanonicalProspective(envDest)
		root, e2 := pathident.CanonicalProspective(cfg.Input)
		if e1 == nil && e2 == nil && pathident.WithinDir(dest, root) {
			return &usageError{fmt.Errorf("-monitor -del -env cannot nest the output inside the watched tree: %s", envDest)}
		}
	}
	var jsonW io.Writer
	jsonStdout := cfg.JSONOut == "-" && !cfg.JSONOutLiteral
	if cfg.JSONOut != "" && !jsonStdout {
		f, err := os.OpenFile(cfg.JSONOut, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o666)
		if err != nil {
			return &jsonOutTargetError{fmt.Errorf("open -json file %q: %w", cfg.JSONOut, err)}
		}
		jsonW = f
		defer f.Close()
	}

	// The table is a live TUI frame on a terminal: stderrFrame enters the alt
	// screen once and rewrites the frame in place every tick (idle included —
	// the header clock keeps ticking like every other sfl frame) and at each
	// row transition. On a pipe (tests, tee) draw no-ops and the loop prints
	// one plain snapshot per actual state change instead (Fingerprint — a
	// RUNNING row's moving pct never prints).
	frame := stderrFrame{tty: tableOn && stderrIsTTY() && !cfg.ForcePlainTUI}
	if tableOn {
		// Force-exit restore hook (second Ctrl+C / cleanup timeout) plus the
		// idempotent close, the per-run monitor's pattern (tui.go): the
		// terminal is left clean however the process dies.
		reg.Set(frame.close)
		defer reg.Clear()
	}
	started := time.Now()
	// Open debug before the ticker; an open warning cannot race alt entry.
	dbgM := newMonitorDebugLogger(cfg, started, interval)
	defer dbgM.Close()
	// The live issues file opens at launch too — every mode, not gated on
	// -debug or -silent (files are not prose): the frame's path line points
	// at it and the per-unit issueLogger tees into it. Failure degrades to
	// no path line; the durable per-run logs are untouched.
	live := newLiveIssues(started)
	defer live.Close()
	diagnostics := monitorDiagnostics{dbg: dbgM}
	var diag io.Writer = stderrFile
	if frame.tty {
		diag = &diagnostics
		cfg.MonitorDiagnostics = diag
	}
	// nextSweep is the absolute time of the NEXT poll sweep. Atomic: the
	// render ticker reads it from its own goroutine while the loop arms
	// it each iteration, so the MONITOR tag counts down live without a
	// lock on the hot draw path.
	var nextSweep atomic.Int64
	nextSweepAt := func() time.Time {
		if n := nextSweep.Load(); n != 0 {
			return time.Unix(0, n)
		}
		return time.Now()
	}
	armSweep := func() { nextSweep.Store(time.Now().Add(interval).UnixNano()) }
	armSweep()
	// Serialize compose AND draw with Finish+publish. Lock order:
	// displayMu before table/totals/frame; none of those locks enters
	// draw. Discovery, engine work and pct sampling stay outside displayMu.
	// row -1 = no live batch: batch.pct reports row -1 and SetPct is a no-op
	// out of range; the ticker still redraws the frame (in place, not spam).
	// Declared before draw so the frame can read the ingested box's names.
	batch := &monitorBatch{row: -1}
	renderStop := make(chan struct{})
	var displayMu sync.Mutex
	draw := func() {
		displayMu.Lock()
		defer displayMu.Unlock()
		// ingested() and running() each take batch.mu: a flip between
		// them can render ONE tick with a mismatched title/list (benign
		// — syncTable and the next tick redraw immediately; the box
		// semantics, not the transient frame, are the contract).
		frame.draw(monitorFrameLines(tbl, started, nextSweepAt(), session, live.path(), batch.ingested(), batch.running()))
	}
	lastFP := tbl.Fingerprint()
	syncTable := func() {
		if !tableOn {
			return
		}
		if frame.tty {
			draw()
			return
		}
		if fp := tbl.Fingerprint(); fp != lastFP {
			lastFP = fp
			printMonitorSnapshot(tbl)
		}
	}

	var renderWG sync.WaitGroup
	var renderOnce sync.Once
	stopRender := func() {
		renderOnce.Do(func() {
			close(renderStop)
			renderWG.Wait()
		})
	}
	if tableOn {
		renderWG.Add(1)
		go func() {
			defer renderWG.Done()
			tick := time.NewTicker(monitorRenderEvery)
			defer tick.Stop()
			for {
				select {
				case <-renderStop:
					return
				case <-tick.C:
					row, pct, step := batch.tick()
					tbl.SetPct(row, pct)   // no-op outside a live batch
					tbl.SetStep(row, step) // same guards; empty clears the label
					// Compose only for a live TTY frame: on a pipe draw
					// discards the frame anyway, so building the gradient
					// box every 500ms is pure wasted work.
					if frame.tty {
						draw()
					}
				}
			}
		}()
	}
	defer func() {
		stopRender()
		frame.close()
		diagnostics.flush(stderrFile)
	}()

	// Per-unit history pre-check (#9): the loop asks the same discovery +
	// sampled fingerprint + lookup run()'s PrepareHistory performs BEFORE
	// spending a unit's run on an all-skip input, so a history-hit unit
	// never starts a run — and never renders a row. The probe store is this
	// invocation's own connection; run() opens its own per unit.
	var probeEng *sflog.Engine
	var passwordProbe *pwHistory
	var probeStore history.EntryStore
	if cfg.History {
		store, _ := openHistoryStore(cfg.HistoryPath, cfg.DryRun)
		if disabled, isDisabled := history.IsDisabled(store); isDisabled {
			// PER-RUN fail-open: the session runs with history disabled —
			// no skip probes, no records. Each per-unit run() opens its own
			// store and carries the warn + issue row for its run.
			dbgM.Event("history disabled: %v — dedup against history skipped, this run will not be recorded", disabled.Err)
		}
		if store != nil {
			probeStore = store
			defer probeStore.Close()
			probeEng = buildEngine(cfg, nil, sflog.NewProgress(), nil, nil, "")
			passwordProbe = &pwHistory{EntryStore: probeStore}
			probeEng.History = passwordProbe
		}
	}

	// -monitor -del protected set (#6): the history database and its
	// sidecars (the same protection the one-shot -del applies) plus the
	// output/library destinations.
	var protected []string
	if paths, e := history.EffectiveDatabasePaths(cfg.HistoryPath); e == nil {
		protected = append(protected, paths...)
	}
	if cfg.OutputDir != "" {
		protected = append(protected, cfg.OutputDir)
	}
	if cfg.LibraryDir != "" {
		protected = append(protected, cfg.LibraryDir)
	}

	monitorLoopActive.Store(true)
	defer monitorLoopActive.Store(false)

	wasInterrupted := false
	for {
		// Cancellation is checked after each discovery pass and immediately
		// before each per-unit run (§II.3 clarification): a signal during
		// discovery or between units stops cleanly, no partial batch.
		if interrupted() {
			wasInterrupted = true
			break
		}
		if passwordProbe != nil {
			hash := currentPasswordFileHash(cfg.Password)
			if !samePasswordHash(hash, passwordProbe.passwordHash) {
				clear(passwordSeen)
				passwordProbe.passwordHash = hash
			}
		}
		cands, discoverErr := monitorCandidates(cfg.Input, cfg.Env && !cfg.DryRun, seen, excluded, func(path string, err error) {
			if _, ok := walkSkipped[path]; ok {
				return
			}
			walkSkipped[path] = struct{}{} // once per path per session
			dbgM.Event("poll: skip unreadable %s: %v", path, err)
			if !cfg.Silent {
				fmt.Fprintf(diag, "sfl: -monitor: skip %v\n", err)
			}
		})
		if interrupted() {
			wasInterrupted = true
			break
		}
		if discoverErr != nil {
			// A walk error (vanished file mid-walk, permission, ...) is
			// transient: report and keep polling.
			dbgM.Event("poll: walk error: %v", discoverErr)
			if !cfg.Silent {
				fmt.Fprintf(diag, "sfl: -monitor: %v\n", discoverErr)
			}
		} else {
			dbgM.Event("poll: %d candidate(s)", len(cands))
			// L-a: Forget gate pendings for files that vanished from the
			// walk — a pending entry for a deleted file would otherwise
			// never clear.
			candKeys := make(map[string]struct{}, len(cands))
			for _, c := range cands {
				candKeys[c.key] = struct{}{}
			}
			for k := range lastPoll {
				if _, ok := candKeys[k]; !ok {
					dbgM.Event("gate: forget vanished %s", k)
					gate.Forget(k)
				}
			}
			lastPoll = candKeys

			// H2: candidates group into units — single files, or one unit
			// per multi-part set. A set is approvable ONLY when every
			// present part is a candidate, every part passes the
			// ready-check (not-ready parts wait and are re-checked next
			// poll), and history has not already recorded the unit.
			// History resolves FIRST (2026-11-30 tail-gate round): a unit
			// history already knows never pays a gate probe — QA measured
			// history skips at ~6 ms while the old order gated every unit
			// first, across the whole candidate set.
			var units []monitorUnit
			var total int64
			var pendingStability int
			var pendingStructure int
			var historySkipped int
			for _, u := range monitorUnits(cands) {
				if !u.complete {
					continue
				}
				// History-skip pre-check (#9): a unit whose every work
				// item is already recorded never runs — no row, no batch;
				// it counts into the session skip Σ. Under -del,
				// first-sight hits are deleted (one-shot parity) unless
				// they are conditional password hits (KEEP —
				// eviction/heal path).
				if probeEng != nil {
					prep, prepErr := probeEng.PrepareHistory(sessionCtx, u.head.path)
					if prepErr == nil && prep.Skipped() == 1 {
						historySkipped++
						// Count the history hit ONCE per key (sfu's
						// skipCounted guard): an undeletable hit re-enters
						// this arm every poll while its delete retries.
						if _, counted := skipCounted[u.head.key]; !counted {
							skipCounted[u.head.key] = struct{}{}
							session.addSkipped()
						}
						hitResults := prep.HitResults()
						// The purge pays the ready-composition (2026-11-30
						// reviewer fix): this arm runs BEFORE the
						// ready-check, so a restart-from-scratch
						// re-download can pass through the recorded
						// identity mid-download — never delete (or
						// retry-delete) a unit that is not ready. Pure
						// skips (no -del, non-deletable hits) keep
						// classifying ungated.
						if cfg.DeleteSources && !cfg.DryRun {
							purgeReady := true
							for _, p := range u.parts {
								ready := false
								switch {
								case ingestgate.InFlightName(p.path):
									dbgM.Event("gate: %s in-flight spelling; not ready this poll", p.path)
								default:
									switch ingestgate.Check(p.path, p.info.Size()) {
									case ingestgate.Incomplete:
										dbgM.Event("gate: %s truncated container; not ready this poll", p.path)
									case ingestgate.Complete:
										ready = true
									default:
										ready = gate.Ready(p.key, p.info.Size(), p.info.ModTime())
									}
								}
								if !ready {
									purgeReady = false
								}
							}
							if !purgeReady {
								dbgM.Event("gate: %s not ready; purge deferred", u.head.path)
								continue // unseen: the unit re-classifies next poll
							}
						}
						// Rec 1 (2026-11-30 owner): only an entry recorded from a
						// SUCCESSFUL run authorizes deleting its hit; anything else
						// (a failed run's record, an identity-only record, a
						// pre-upgrade row) is seen-only — it skips and marks seen,
						// never deletes. Parked delRetry entries passed this gate
						// when they were parked.
						deletable := deleteAuthorized(probeStore, hitResults)
						if results, retry := delRetry[u.head.key]; retry && cfg.DeleteSources && !cfg.DryRun {
							removed, delErr := deleteParsedSources(u.head.path, results, protected)
							if delErr != nil || len(removed) == 0 {
								if delErr != nil {
									// stderr carried the first failure (and the
									// FAILED row); a persistent one retries every
									// poll, so retries log to -debug only.
									dbgM.Event("del: RETRY FAILED %s: %v (NOT seen; retries next poll)", u.head.path, delErr)
								} else {
									dbgM.Event("del: RETRY removed 0 paths for %s (NOT seen; retries next poll)", u.head.path)
								}
								dbgM.Event("skip: %s (history hit)", u.head.path)
								continue
							}
							delete(delRetry, u.head.key)
							for _, rp := range removed {
								dbgM.Event("del: removed %s (retry)", rp)
							}
						} else if passwordProbe.conditionalHit {
							// Preserve the stability observation so an edit need
							// not wait another sweep before retrying this unit.
							passwordSeen[u.head.key] = struct{}{}
							dbgM.Event("skip: %s (history hit)", u.head.path)
							continue
						} else if cfg.DeleteSources && !cfg.DryRun && len(deletable) > 0 {
							removed, delErr := deleteParsedSources(u.head.path, deletable, protected)
							if delErr != nil || len(removed) == 0 {
								if delErr != nil {
									dbgM.Event("del: FAILED %s: %v (NOT seen; retries next poll)", u.head.path, delErr)
								} else {
									dbgM.Event("del: removed 0 paths for %s (NOT seen; retries next poll)", u.head.path)
								}
								delRetry[u.head.key] = deletable
								dbgM.Event("skip: %s (history hit)", u.head.path)
								continue
							}
							for _, rp := range removed {
								dbgM.Event("del: removed %s", rp)
							}
						}
						// NOT seen (2026-12-01 audit fix 3a): the per-poll history
						// pre-check re-fingerprint (~6 ms) is the identity-correct
						// gate — a seen mark here poisons the key: a split set's
						// later-arriving part could never re-form the set, and a
						// same-path replacement at a marked path stays hidden.
						for _, p := range u.parts {
							gate.Forget(p.key)
						}
						dbgM.Event("skip: %s (history hit)", u.head.path)
						continue
					}
					if prepErr == nil {
						// Rec 5: the key no longer classifies as a history
						// hit (identity changed / unit re-ran) — prune the
						// parked deletion retry; only a hit retries.
						if _, retry := delRetry[u.head.key]; retry {
							delete(delRetry, u.head.key)
							dbgM.Event("del: RETRY pruned %s (no longer a history hit)", u.head.path)
						}
						// Evict the path-keyed password park too (2026-12-01
						// audit fix 4): the file was replaced, so the OLD
						// identity's conditional-hit park must not suppress
						// the NEW file — a still-valid conditional hit
						// re-parks in the same sweep.
						delete(passwordSeen, u.head.key)
						// M01-equivalent lane (owner ruling 2 harmonize): a
						// rejected-seen identity is not a hit — the parse
						// ran and every line was rejected — but the monitor
						// must not re-run it every poll (sfu's monitor
						// shape): skip with retention, seen-marked; a CHANGED
						// file re-fingerprints to a new identity and runs.
						if prep.RejectedBefore(sessionCtx, probeStore) {
							monitorMarkSeen(seen, u)
							for _, p := range u.parts {
								gate.Forget(p.key)
							}
							if _, counted := skipCounted[u.head.key]; !counted {
								skipCounted[u.head.key] = struct{}{}
								session.addSkipped()
							}
							dbgM.Event("skip: %s (rejected before — file kept)", u.head.path)
							continue
						}
					}
				}
				// Ready-check composition (2026-11-30 owner round, per part):
				// in-flight downloader spellings override everything; a
				// structurally truncated container is the same not-ready path
				// as a growing file (the set simply is not approved — no run,
				// no row, no history record, no -del); a structurally complete
				// part is ready without the stability wait; anything with no
				// structural verdict keeps today's stability timer.
				structural := 0
				stable := true
				for _, p := range u.parts {
					if ingestgate.InFlightName(p.path) {
						dbgM.Event("gate: %s in-flight spelling; not ready this poll", p.path)
						stable = false
						continue
					}
					switch ingestgate.Check(p.path, p.info.Size()) {
					case ingestgate.Incomplete:
						dbgM.Event("gate: %s truncated container; not ready this poll", p.path)
						structural++
						stable = false
					case ingestgate.Complete:
						// structurally done: ready without the stability wait
					default:
						if !gate.Ready(p.key, p.info.Size(), p.info.ModTime()) {
							stable = false
						}
					}
				}
				if !stable {
					if structural > 0 {
						pendingStructure++
					} else {
						pendingStability++
					}
					continue
				}
				if _, seen := passwordSeen[u.head.key]; !seen {
					units = append(units, u)
					total += u.size()
				}
			}
			dbgM.Event("sweep: %d unit(s) approved, %d skipped (history), %d waiting stability, %d waiting structure, %d bytes",
				len(units), historySkipped, pendingStability, pendingStructure, total)

			if len(units) > 0 {
				// An all-stale batch has no run and never opens a row.
				row := -1
				var u, d, r int64
				var env envStats
				var ck cookieStats
				var filesDone int
				var sizeDone int64
				var reason monitorFailure
				// downloadingSkips counts this batch's invisible
				// still-downloading skips: a batch that produced nothing
				// else drops its row entirely (no run happened, from the
				// user's perspective).
				var downloadingSkips int
				// warn is the batch's highest SOURCE-UNIT issue: the only
				// signal allowed to tint a DONE row orange. Nested/
				// member/row issues flow through Reason alone and never
				// tint (2026-11-30 owner run-status UX).
				var warn monitorFailure
				for i, un := range units {
					if interrupted() { // immediately before each per-unit run
						wasInterrupted = true
						break
					}
					if !un.unchanged() {
						for _, p := range un.parts {
							gate.Forget(p.key)
						}
						total -= un.size()
						dbgM.Event("gate: %s approval changed; deferring", un.head.path)
						continue
					}
					if row < 0 {
						count := len(units) - i
						row = tbl.Start(count, total)
						batch.begin(row, count)
						syncTable()
					}
					dbgM.Event("run: start %s", un.head.path)
					// Launch-time listing (item 22, 2026-12-02 owner
					// ruling): the box names this unit the moment its run
					// starts, under the Ingesting title. Dry-run gates the
					// add (F2): nothing is ingested, so nothing is listed.
					if !cfg.DryRun {
						batch.addIngested(filepath.Base(un.head.path))
					}
					unitStart := time.Now()
					res := &monitorRunResult{}
					prog := sflog.NewProgress()
					rc := cfg                  // fresh per-unit run through the existing path
					rc.Input = un.head.path    // head names the set; engine expands
					rc.RunStamp = ""           // fresh stamp per run
					rc.Started = time.Now()    // per-run elapsed, not the session's
					rc.NoTUI = true            // no per-run live screen under -monitor
					rc.QuietRecap = quietRecap // table (or -silent) owns the output
					rc.Progress = prog         // live fraction for the RUNNING row
					rc.Monitor = res
					rc.JSONOutWriter = jsonW // shared once-per-invocation FILE writer
					if live != nil {
						rc.LiveIssues = live // session tee (Record appends)
					}
					rc.SessionCtx = sessionCtx
					rc.SessionSignaled = sessionSignaled
					batch.startFile(prog)
					runErr := run(rc)
					dbgM.Event("run: end %s in %s err=%v", un.head.path, time.Since(unitStart).Round(time.Millisecond), runErr)
					batch.startFile(nil)
					batch.fileDone()
					if interrupted() {
						wasInterrupted = true
						break
					}
					// Exact generated artifacts, never directories (4th
					// review fix 2): exclude them on EVERY outcome — a
					// partial or post-commit failure can already have
					// written env or library artifacts inside the watched
					// tree, and a re-ingested failed run's artifact would
					// recurse (sfu excludes before its failure branch too).
					for _, p := range res.Outputs {
						if k, err := monitorKey(p); err == nil {
							if _, dup := excluded[k]; !dup {
								excluded[k] = struct{}{}
								dbgM.Event("exclude: %s", k)
							}
						}
					}
					// One latch site covers every arm that ran the
					// unit (clean, salvage, zero-yield/failed default,
					// history-skip): a library scan proves the library
					// loaded, a load failure sticky-hides the badge
					// (item 64 a). Precheck-classified arms never ran a
					// unit and change nothing, which is correct.
					session.observeLibrary(res.LibLoaded, res.LibFailed)
					announceRecord := res.Recorded && !cfg.Silent
					switch {
					case runErr == nil && res.historySkipped():
						// The per-run lookup may see a record made after
						// the batch pre-check. No unit was ingested — the
						// launch-time listing comes back off the box
						// (item 22 removeIngested). Under -del, delete the
						// hit (no Recorded gate); conditional password hits
						// stay kept.
						batch.removeIngested(filepath.Base(un.head.path))
						// Same skipCounted guard as the pre-check arm: a
						// kept conditional hit re-approves every poll
						// until its password file changes.
						if _, counted := skipCounted[un.head.key]; !counted {
							skipCounted[un.head.key] = struct{}{}
							session.addSkipped()
						}
						dbgM.Event("skip: %s (history hit, per-run check)", un.head.path)
						// NOT seen on ANY hit arm (audit fix 3a): conditional
						// or not, the identity check re-classifies next poll.
						if deletable := deleteAuthorized(probeStore, res.Results); cfg.DeleteSources && !cfg.DryRun && len(deletable) > 0 {
							// Rec 1: the late hit deletes only when its matched entry was
							// recorded from a successful run (processed-OK bit).
							removed, delErr := deleteParsedSources(un.head.path, deletable, protected)
							if delErr != nil || len(removed) == 0 {
								if delErr != nil {
									dbgM.Event("del: FAILED %s: %v (NOT seen; retries next poll)", un.head.path, delErr)
								} else {
									dbgM.Event("del: removed 0 paths for %s (NOT seen; retries next poll)", un.head.path)
								}
								delRetry[un.head.key] = deletable
							} else {
								for _, p := range removed {
									dbgM.Event("del: removed %s", p)
								}
							}
							// NOT seen (audit fix 3a/3b): the deleted
							// paths are free for a replacement; the
							// stamps make any new file at the same path
							// re-run (fresh mtime).
							for _, p := range un.parts {
								gate.Forget(p.key)
							}
						} else {
							// NOT seen (audit fix 3a): same poison as
							// the pre-check arm — the per-run identity
							// check re-classifies next poll.
							for _, p := range un.parts {
								gate.Forget(p.key)
							}
						}
					case runErr == nil:
						filesDone++
						sizeDone += un.size()
						// The launch-time add at the run:start site already
						// listed this unit (item 22); nothing to add at
						// completion — the box keeps what the run kept.
						// Dry-run gates that add (F2, 2026-12-01): nothing
						// is ingested, so nothing is listed.
						u += res.U
						d += res.D
						r += res.R
						env.add(res.Env)
						ck.entries += res.Cookies
						ck.victims += res.CookieVictims
						session.addRun(un.head.path, res.U, res.D, res.R, res.Env, cookieStats{entries: res.Cookies, victims: res.CookieVictims, hits: res.CookieHits})
						// -monitor -del safeguard (#6): delete exactly
						// this unit on a per-unit CLEAN run that RECORDED
						// history. deleteParsedSources' file-input arm is
						// exact-source: the unit's staged paths / file +
						// volume siblings — never a group, never the
						// watched root. FAILED units never reach this arm
						// (their files stay even when recorded); history
						// hits never authorize deleting a failed unit.
						//
						// ORDER/OUTCOME: seen is set only on a successful
						// deletion. A failed -del keeps the unit unmarked
						// and parks it in delRetry (its history record
						// makes the NEXT poll's pre-check classify it a
						// hit, and that arm re-attempts the deletion) and
						// renders the row FAILED — the old order marked
						// it seen BEFORE the delete, so a failed deletion
						// vanished silently.
						if cfg.DeleteSources && res.Recorded {
							removed, delErr := deleteParsedSources(un.head.path, res.Results, protected)
							if delErr == nil {
								announceRecord = announceRecord && len(removed) == 0
								monitorMarkSeen(seen, un)
								for _, p := range un.parts {
									gate.Forget(p.key)
								}
								sizes := make(map[string]int64, len(un.parts))
								for _, p := range un.parts {
									sizes[p.path] = p.info.Size()
								}
								for _, p := range removed {
									dbgM.Event("del: removed %s (%d bytes)", p, sizes[p])
								}
								dbgM.Event("del: unit %s: %d path(s) removed", un.head.path, len(removed))
							} else {
								// Error diagnostics print even under -silent.
								fmt.Fprintf(diag, "sfl: -monitor: delete %s: %v\n", un.head.path, delErr)
								dbgM.Event("del: %s: %v (NOT seen; row FAILED, files stay for the next poll)", un.head.path, delErr)
								delRetry[un.head.key] = res.Results
								if reason <= monitorRunError {
									reason = monitorDeleteError
								}
							}
						} else if !res.ConditionalHit {
							monitorMarkSeen(seen, un)
							for _, p := range un.parts {
								gate.Forget(p.key)
							}
						}
					case monitorNotASource(runErr):
						// The discovery filters did not match this file:
						// done with it, not a failure. The launch-time
						// listing comes back off the box (item 22).
						batch.removeIngested(filepath.Base(un.head.path))
						dbgM.Event("skip: %s (no source discovered)", un.head.path)
						monitorMarkSeen(seen, un)
						for _, p := range un.parts {
							gate.Forget(p.key)
						}
					case monitorStillDownloading(un):
						// Owner 2026-12-01: a still-downloading (partial)
						// file is not a failure — it is a not-ready source.
						// Invisible: no reason, no warn, no diagnostic, no
						// seen mark; the gate re-approves it once the file
						// stops changing (and the structural gate admits the
						// complete container without the stability wait).
						// The launch-time listing comes back off the box
						// (item 22) — equally invisible.
						batch.removeIngested(filepath.Base(un.head.path))
						downloadingSkips++
						dbgM.Event("skip: %s (still downloading; deferred to a later poll)", un.head.path)
						for _, p := range un.parts {
							gate.Forget(p.key)
						}
						announceRecord = false
					default:
						// Glass half full (2026-11-25, owner): a partial
						// unit — usable lines or secrets salvaged before
						// the error — feeds its counts into the batch row
						// like a clean unit, so the DONE-style data cell
						// shows what was gained; the error itself stays
						// in the diagnostics + issues log, the data cell
						// carries no reason. A zero-yield failure keeps
						// the FAILED reason cell.
						if res.U+res.D+res.Env.secrets()+res.Cookies > 0 {
							filesDone++
							sizeDone += un.size()
							// The launch-time add at the run:start site
							// already listed this unit (item 22): a
							// salvage-yield FAILED batch KEEPS its names
							// (2026-11-25 glass-half-full lock).
							u += res.U
							d += res.D
							r += res.R
							env.add(res.Env)
							ck.entries += res.Cookies
							ck.victims += res.CookieVictims
							session.addRun(un.head.path, res.U, res.D, res.R, res.Env, cookieStats{entries: res.Cookies, victims: res.CookieVictims, hits: res.CookieHits})
							// The salvaged unit's own top-level issue tints the
							// DONE row orange; nested noise (Reason) never does.
							if res.UnitReason > warn {
								warn = res.UnitReason
							}
							// 6a (2026-12-01 audit): a HISTORY-ERROR unit's
							// salvage counts ride the row, but the row keeps
							// its FAILED reason — the record failed and the
							// unit retries next poll (unlike a salvage of a
							// data failure, whose error stays diagnostics-only).
							if res.Reason == monitorHistoryError {
								reason = max(reason, res.Reason)
							}
						} else {
							// Zero-yield: the unit ends without ingestion —
							// the launch-time listing comes back off the
							// box (item 22 removeIngested).
							batch.removeIngested(filepath.Base(un.head.path))
							if reason <= monitorRunError {
								reason = max(monitorRunError, res.Reason)
							}
							// The unit's own typed issue still tints the batch
							// orange when OTHER units carried the data (the
							// nested-only share stays in Reason, never warn).
							if res.UnitReason > warn {
								warn = res.UnitReason
							}
						}
						action := "retry next poll"
						if res.Recorded {
							action = "recorded"
						}
						dbgM.Event("fail: %s: %v (%s)", un.head.path, runErr, action)
						// Full diagnostics never go to stdout; -silent
						// keeps failure diagnostics, not notices.
						fmt.Fprintf(diag, "sfl: -monitor: %s: %v\n", un.head.path, runErr)
					}
					if announceRecord {
						action := "skips on later polls"
						if res.RecordedWithPasswordHash {
							action = "retries when the password file changes"
						}
						fmt.Fprintf(diag, "recorded %s (%s)\n", un.head.path, action)
					}
				}
				if row >= 0 {
					dropWhole := false
					// Item 64 (b) idle reset: flipClear runs INSIDE the
					// same displayMu hold as the arm's status mutation
					// (and the ticker-feed reset) — no render tick can
					// observe a terminal row over a still-listed box,
					// and the flip frame already shows the waiting line.
					// The item-28 STOPPED-with-yield keep is the ONLY
					// survivor (wasInterrupted && filesDone > 0).
					flipClear := func() {
						if filesDone == 0 || !wasInterrupted {
							batch.clearIngested()
						}
					}
					switch {
					case wasInterrupted:
						displayMu.Lock()
						tbl.Stop(row, filesDone, sizeDone)
						flipClear()
						batch.begin(-1, 0)
						displayMu.Unlock()
					case downloadingSkips > 0 && filesDone == 0 &&
						reason == monitorNoFailure && warn == monitorNoFailure:
						// The whole batch was still-downloading skips:
						// no run row may exist (owner 2026-12-01
						// invisibility). The row drops AFTER the common
						// tail below resets the ticker feed (begin(-1, 0))
						// — after the drop the old index points at the
						// shifted next row, and a render tick racing the
						// drop would SetPct a stale percentage onto it.
						dropWhole = true
						// A whole-drop batch's names are already empty
						// (every unit was trimmed); flipClear is the
						// formal reset arm for this outcome (item 64 b).
						flipClear()
						batch.begin(-1, 0)
					case reason >= monitorRunError && reason <= monitorDeleteError:
						// Run-level machinery errors keep the red FAILED
						// row (2026-11-30 owner run-status UX). The
						// glass-half-full cells stay: a batch that
						// salvaged data renders its U/D/R under the FAILED
						// status + reason cell.
						displayMu.Lock()
						tbl.Fail(row, filesDone, sizeDone, u, d, r, reason.String())
						if filesDone > 0 {
							// Top-of-table totals (2026-11-29, owner): a batch
							// that carried files publishes its salvage counts.
							// Zero-yield failures never publish (filesDone == 0).
							session.publish(u, d, r)
						}
						flipClear()
						batch.begin(-1, 0)
						displayMu.Unlock()
					case filesDone > 0 || reason == monitorNoFailure:
						// The batch counts as DONE when at least one unit
						// came in (2026-11-30 owner run-status UX). Orange
						// only for a TOP-LEVEL archive issue (warn); a
						// nested member failure or per-row reject stays in
						// Reason — issue log + debug, no color change.
						displayMu.Lock()
						tbl.Finish(row, filesDone, sizeDone, u, d, r, env.secrets())
						if warn > monitorDeleteError {
							tbl.SetWarn(row, warn.String())
						}
						tbl.SetCookies(row, ck.entries)
						if filesDone > 0 {
							session.publish(u, d, r)
						}
						flipClear()
						batch.begin(-1, 0)
						displayMu.Unlock()
						// One bell per finished run (2026-11-30 owner pick):
						// ring exactly when the batch's U/D/R stats commit to
						// the table — NOT per unit (the per-run completion arm
						// stays silent under -monitor), NOT on FAILED batches.
						// A pure history-skip batch renders no UDR row and
						// stays silent. Outside displayMu: Ring blocks for the
						// wav's length; the renderer must not freeze inside it.
						if filesDone > 0 && cfg.Bell {
							bell.Ring()
						}
					default:
						// Nothing succeeded anywhere (zero-yield failure):
						// the red FAILED row keeps its typed reason
						// (2026-11-29 zero-yield lock, unchanged).
						displayMu.Lock()
						tbl.Fail(row, filesDone, sizeDone, u, d, r, reason.String())
						flipClear()
						batch.begin(-1, 0)
						displayMu.Unlock()
					}
					// Item 64 (b): the idle reset and the ticker-feed
					// reset happen INSIDE the status arm's displayMu hold
					// (flipClear + begin above) — the box never persists
					// past a batch-terminal outcome, and the 2026-12-02
					// one-tick-clear defect class ("no files at all")
					// cannot reappear because the mutation is atomic with
					// the row status, not a between-frames clear. The
					// only names past the flip are the item-28
					// STOPPED-with-yield keep (interrupted-window
					// semantics unchanged: the in-flight unit's
					// launch-added name is neither classified nor trimmed
					// once per session end — display-accuracy only).
					if dropWhole {
						displayMu.Lock()
						tbl.Drop(row)
						displayMu.Unlock()
					}
					syncTable() // status flip shows immediately
				}
			}
		}
		if wasInterrupted {
			break
		}
		// Arm the sweep clock for THIS idle sleep (#13): the countdown runs
		// interval→0 live through the sleep; a batch that overran the
		// interval leaves nextSweep expired, rendering (0s) for the whole
		// batch — the honest "due/running" the header promises. (Arming at
		// loop top instead froze the countdown at (0s) through the entire
		// post-batch idle sleep.)
		armSweep()
		// Poll sleep between iterations, interruptible by the session ctx
		// (Ctrl+C during the sleep is a clean exit 130, not a raw kill).
		select {
		case <-sessionCtx.Done():
			wasInterrupted = true
		case <-time.After(interval):
		}
	}

	// Final surface before the exit. The ticker stops first (nothing races
	// the closing draws). On a TTY the alt screen is left BEFORE any plain
	// prose — one final snapshot (nothing was printed outside the alt screen
	// yet) and the interrupt message land on the primary screen. On a pipe
	// the last transition snapshot already IS the final state: nothing more
	// prints. frame.close is idempotent, so the deferred close (and the
	// force-exit registry hook) repeating it is safe.
	stopRender()
	if tableOn {
		frame.close()
		if frame.tty {
			printMonitorSnapshot(tbl)
		}
	}
	diagnostics.flush(stderrFile)
	// The session's real run count is the table's row count — one row per
	// poll-batch, FAILED and STOPPED included: what the final snapshot
	// shows is what the summary and badge must say. The loop has ended and
	// the render ticker is stopped, so no writer races this read.
	runs := tbl.Count()
	if wasInterrupted {
		badgePath, shinyPath := "", ""
		if strings.TrimSpace(cfg.Badge) != "" {
			if runs > 0 {
				badgePath, shinyPath = writeMonitorBadge(cfg.Badge, session, runs, cfg.RunStamp, cfg.diagnosticOutput())
			}
		}
		// The clean-stop message prints whenever the session is not
		// -silent (4th review fix 4): in -no-tui mode no run() prose
		// exists — the loop is the only surface — so keying it on
		// quietRecap left an idle Ctrl+C completely wordless.
		if !cfg.Silent {
			fmt.Fprintln(stderrFile, "sfl: monitor interrupted — cleaning up and exiting")
			// #11: the session summary in sfl's normal exit shape
			// (✓ COMPLETE header + recap rows), after the final snapshot
			// and message. Pipes too (it is a final state, not a frame);
			// -silent suppresses it.
			for _, ln := range session.summaryLines(time.Since(started), termWidth(), runs, badgePath, shinyPath) {
				fmt.Fprintln(stderrFile, ln)
			}
		}
		if u, d, r, skipped, env, _ := session.snapshot(); runs > 0 || u > 0 || d > 0 || r > 0 || skipped > 0 || env.secrets() > 0 {
			// "runs" is the table's run-row count (tbl.Count): one per batch.
			dbgM.Event("interrupt: session summary runs=%d unique=%d dupes=%d rejected=%d removed=%d env=%d/%d/%d skipped=%d", runs, u, d, r, d+r, env.copied, env.deduped, env.dirs, skipped)
		}
		exitMonitorInterrupted()
	}
	return nil
}
