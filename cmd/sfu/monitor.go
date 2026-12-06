package main

// -monitor mode (plan v6 §II.5, coalesced 2026-11-30): poll a directory on a
// fixed interval, ingest exactly the approved stable new files — ONE run per
// poll-batch through the extracted unit (one library load, one history
// check, fresh run identity per batch; owner decision, amends the per-file
// cadence) — and show a session table: on a TTY a live alt-screen frame (one
// frame, redrawn in place every tick, same tuiFrame machinery as the per-run
// TUI), on a pipe one plain snapshot per table state change. The loop owns
// the session signal context: Ctrl+C during the poll sleep or mid-batch ends
// the session (final frame, exit 130), a second Ctrl-C is the termctl force
// exit, and a non-signal batch failure only fails its row and retries on the
// next poll (members stay the unit for the fallible post-run steps).

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/snowx-dev/SnowFastULP/internal/badge"
	"github.com/snowx-dev/SnowFastULP/internal/bell"
	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/ingestgate"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/outdir"
	"github.com/snowx-dev/SnowFastULP/internal/pathident"
	"github.com/snowx-dev/SnowFastULP/internal/plural"
	"github.com/snowx-dev/SnowFastULP/internal/termctl"
	"github.com/snowx-dev/SnowFastULP/internal/tuiframe"
	"github.com/snowx-dev/SnowFastULP/internal/tuishiny"
	"github.com/snowx-dev/SnowFastULP/internal/tuistat"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// monitorStabilityWindow is the (size, mtime) stability a candidate file must
// hold before -monitor ingests it (decision 2): a file mid-write is never
// grabbed. At the default 30s poll the window is roughly one extra poll of
// grace (§II.16).
const monitorStabilityWindow = 3 * time.Second

// writerFunc adapts a func([]byte) into an io.Writer so the issues tee can
// join a MultiWriter (Write errors are swallowed by the tee itself).
type writerFunc func(p []byte)

func (w writerFunc) Write(p []byte) (int, error) {
	w(p)
	return len(p), nil
}

// monLiveIssues is the monitor session's live issues file (sfl parity,
// 2026-11-30 owner): ONE tailable temp file created at session start; every
// diagnostic the session emits (per-unit failures, del/history errors) is
// teed into it as it happens, untruncated — the capped monitorDiagnostics
// buffer keeps owning the SCREEN. Best-effort: the first write error kills
// the stream (the path clears) and never disturbs stderr. Nothing is
// unlinked at exit — a tail across session end must not lose the file; OS
// temp hygiene owns cleanup.
type monLiveIssues struct {
	mu    sync.Mutex
	f     *os.File
	count int
	dead  bool
}

// newMonIssuesFile is a seam for tests: production creates in the OS temp
// dir (CreateTemp already yields 0600); tests point it at a scratch dir or
// inject a create failure.
var newMonIssuesFile = func(pattern string) (*os.File, error) {
	return os.CreateTemp(os.TempDir(), pattern)
}

// newMonIssues creates the session's live issues file with a TSV header. A
// nil return (with one stderr diagnostic, sfl's launch-time spelling)
// degrades the session: no footer path, everything else unaffected.
func newMonIssues(started time.Time) *monLiveIssues {
	f, err := newMonIssuesFile("sfu_monitor_issues_" + started.Format("20060102_150405") + "-*.log")
	if err != nil {
		fmt.Fprintf(os.Stderr, "sfu: monitor live issues log disabled: %v\n", err)
		return nil
	}
	li := &monLiveIssues{f: f}
	if _, err := fmt.Fprintf(f, "# sfu monitor issues — %s\n# line\n", started.Format("2006-01-02 15:04:05")); err != nil {
		li.dead = true
	}
	return li
}

// writer returns the file while the stream is alive (MultiWriter-safe: a
// nil writer is skipped by the caller, a dead one stops writing).
func (li *monLiveIssues) write(p []byte) {
	if li == nil {
		return
	}
	li.mu.Lock()
	defer li.mu.Unlock()
	if li.dead || li.f == nil {
		return
	}
	if _, err := li.f.Write(p); err != nil {
		li.dead = true
		_ = li.f.Close()
		li.f = nil
		return
	}
	li.count++
}

// used reports whether any issue was teed into the stream — the exit
// summary's Issues footer only names the file when it holds something
// (an empty issues file path would be exit-summary noise).
func (li *monLiveIssues) used() bool {
	if li == nil {
		return false
	}
	li.mu.Lock()
	defer li.mu.Unlock()
	return !li.dead && li.count > 0
}

// path returns the file's path, "" when creation failed or the stream died.
func (li *monLiveIssues) path() string {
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

// monitorTableRows caps the rendered session table (no scrollback; newest
// rows win, §II.16).
const monitorTableRows = 10

// monitorIngestedSlots is the ingested box's file-line capacity: five, per
// the owner spec ("if more than 5 files, show + xx more") — the crop keeps
// the END four and spends the fifth slot on the muted `+ N more` line.
const monitorIngestedSlots = 5

// monitorIngestedBoxHeight is the second box's fixed physical height: the
// title + five slots inside, two gradient borders outside. Never grows or
// shrinks with content.
const monitorIngestedBoxHeight = monitorIngestedSlots + 3

// monitorIngestedBody builds the second box's fixed body: the muted title
// over five file slots — `Ingesting` while the batch runs, `Ingested`
// otherwise (item 22, 2026-12-02 owner ruling) — over the current batch's
// members most-recent-last. Item 64 (c), 2026-12-03 owner ask: with MORE
// than four files AND a body wide enough (>= 26 cells ⇔ terminal >= 40)
// the slots split into TWO side-by-side columns, no divider, packing up to
// 2*(slots-1) names; past that the END set stays and the fifth slot is the
// muted `+ N more` (N = the exact cropped count). bodyW is the box
// builder's usable inner width — the SAME value gradientBox pads the body
// lines to, so composed rows measure it exactly. The layout lives in the
// SHARED engine (internal/tuiframe.SplitColumns; per-binary copies are
// forbidden); fewer files pad with blanks — the body is always six lines,
// never any taller.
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
	out = append(out, mutedStyle.Render(title))
	for i, row := range slots {
		if i == moreRow {
			out = append(out, mutedStyle.Render(row))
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
// title (item 22) and names standing between batches keep the Ingested
// list (item 22/28 persistence ruling) — those arms return byte-identical
// bodies. The swap itself is clock-free: the title renders
// monitorIdleWaitingStyle, one static color, byte-identical every tick.
func monitorIngestedBodyIdle(names []string, running bool, bodyW int) []string {
	body := monitorIngestedBody(names, running, bodyW)
	if !running && len(names) == 0 && len(body) > 0 {
		body[0] = monitorIdleWaitingStyle.Render(monitorIdleWaitingText)
	}
	return body
}

// monTermHeight is a test seam over termHeight(): frame-composition tests
// pin the ingested box's afford rule on a tall terminal without a real TTY.
var monTermHeight = termHeight

// monitorFrameChrome is the monitor frame's fixed chrome in rows (blank,
// header, one subtitle line, the muted title rule, blank above the box; the
// box's two borders; the blank, footer taglines and quit hint below). The
// table renders only what the terminal height leaves after the chrome —
// the footer is never clipped by the table (the subtitle line made the
// fixed-shape frame clip the hint on a 24-row terminal with a full table).
// A subtitle that wraps past one line shrinks the table budget further at
// composition time (monitorFrameLines), never the fixed chrome.
const monitorFrameChrome = 12

// lineStats folds one run's metrics into the table's data columns (§II.11):
// U = unique lines emitted, D = within-run duplicates plus the destination
// library skips while -od/-odr is active, R = parser-rejected lines.
func lineStats(m *ulpengine.Metrics, destDedup bool) (u, d, r int64) {
	if m == nil {
		return 0, 0, 0
	}
	u = m.LinesUnique.Load()
	inLib := m.LinesSkippedByDest.Load()
	dup := m.LinesAccepted.Load() - u - inLib
	if dup < 0 {
		dup = 0
	}
	d = dup
	if destDedup {
		d += inLib
	}
	r = m.LinesRejected.Load()
	return u, d, r
}

// openRunJSONOut resolves the per-run -json stream: one-shot mode opens the
// target itself (newJSONOut, unchanged); -monitor FILE mode hands the run a
// fresh one-shot emitter over the writer the session opened once per
// invocation (§II.7) — the previous process session's content is truncated at
// invocation start, never per batch, and this invocation's earlier runs
// survive later runs. A stdout target keeps flowing through newJSONOut per
// run.
func (cfg *runConfig) openRunJSONOut(reg *termctl.RestoreRegistry) (*jsonOut, error) {
	if cfg.jsonSessionWriter != nil {
		return &jsonOut{reg: reg, em: tuistat.NewEmitter(cfg.jsonSessionWriter, cfg.jsonEvery)}, nil
	}
	return newJSONOut(cfg.jsonTarget, cfg.jsonLiteral, cfg.jsonEvery, reg)
}

// A batch shows only its highest-priority failure. Interrupts are handled
// before this selection, so STOPPED never carries a reason.
type monitorFailure uint8

const (
	monitorNoFailure monitorFailure = iota
	monitorRunError
	monitorNoLines
	monitorHistoryError
	// monitorNotULPFormat is the park class (2026-12-03 owner decision):
	// exit 4 with linesRead>0 && linesAccepted==0 — the parse read lines and
	// rejected every one (deterministic format rejection, e.g. email:pass
	// combolists with no host field). Last so it wins any max() composition.
	monitorNotULPFormat
)

func (f monitorFailure) String() string {
	return [...]string{monitorNoFailure: "", monitorRunError: "run error",
		monitorNoLines: "no lines", monitorHistoryError: "history error",
		monitorNotULPFormat: "not ULP format"}[f]
}

// render is the row's reason cell: the park class (2026-12-03 owner
// decision) carries the parsed-line count in the cell; every other class
// renders its static String(). n is the batch's linesRead (0 accepted is
// guaranteed by the park predicate).
func (f monitorFailure) render(n int64) string {
	if f == monitorNotULPFormat {
		return fmt.Sprintf("not ULP format (0/%d lines parsed)", n)
	}
	return f.String()
}

// memberRejectDetail renders the counters fragment of a park/rejected
// issues line: lines read, parsed, rejected, then the nonzero reject
// classes in fixed order (the same four the run-wide counters split).
func memberRejectDetail(st ulpengine.SourceLineStats) string {
	s := fmt.Sprintf("lines-read=%d parsed=%d rejected=%d", st.Read, st.Read-st.Rejected, st.Rejected)
	if st.Malformed > 0 {
		s += fmt.Sprintf(" malformed=%d", st.Malformed)
	}
	if st.TooLong > 0 {
		s += fmt.Sprintf(" too-long=%d", st.TooLong)
	}
	if st.Tagged > 0 {
		s += fmt.Sprintf(" password>64=%d", st.Tagged)
	}
	if st.Unrepresentable > 0 {
		s += fmt.Sprintf(" unrepresentable=%d", st.Unrepresentable)
	}
	return s
}

func (res runResult) monitorReason() monitorFailure {
	if res.exit == exitcode.NothingUsable {
		// Park class (2026-12-03 owner decision): a deterministic format
		// rejection — the parse read lines and accepted none. Anything else
		// on exit 4 keeps the legacy "no lines" retry class.
		if res.linesRead > 0 && res.linesAccepted == 0 {
			return monitorNotULPFormat
		}
		return monitorNoLines
	}
	if res.exit != 0 {
		return max(monitorRunError, res.failure)
	}
	return monitorNoFailure
}

// Like sfl, retain a bounded set of distinct full diagnostics while the
// alternate screen owns stderr; only the poll/unit goroutine writes here.
type monitorDiagnostics struct {
	dbg     *ulpengine.DebugLog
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
		fmt.Fprintf(w, "sfu: %d more monitor diagnostics omitted\n", d.omitted)
	}
}

// monCandidate is one approved poll candidate: a discovered input path that
// is a regular file (directories — env/tdata captures — are skipped, §II.3),
// not yet ingested this session, and not a prior run's excluded output.
type monCandidate struct {
	path string
	key  string // canonical comparison key for seen/excluded
	info os.FileInfo
	// inst captures the file's instance identity AT APPROVAL TIME (M11,
	// 2026-11-30): DeleteParsedInputs re-proves it immediately before
	// os.Remove, so a same-size/same-mtime replacement cannot ride the
	// unchanged() window — or the Windows arm where unchanged() skips
	// SameFile entirely — into deleting a file the run never parsed.
	inst   ulpengine.FileInstance
	instOK bool
}

// monSeenStamp is the content-aware session-seen mark (Scrutizer audit 3
// twin, 2026-12-01): the (size, mtime) pair the WALK observed at mark time;
// the filter re-opens a seen file on any delta.
type monSeenStamp struct {
	size  int64
	mtime time.Time
}

func (c monCandidate) unchanged() bool {
	info, err := os.Stat(c.path)
	// Windows SameFile reopens both paths to fetch their IDs; it cannot
	// recover the approval-time ID from an ordinary Stat snapshot.
	return err == nil && info.Mode().IsRegular() &&
		c.info.Size() == info.Size() && c.info.ModTime().Equal(info.ModTime()) &&
		(runtime.GOOS == "windows" || os.SameFile(c.info, info))
}

// monitorPathKey canonicalizes a path for the seen/excluded sets: the loop
// compares discovered input paths (spelled relative to the watched directory)
// against run output paths (absolute), so both sides fold to canonical
// paths. internal/pathident's canonicalization resolves symlinks so a
// symlink alias between the -o directory and the watched tree cannot slip
// an output past the exclusion (4th review fix 3).
func monitorPathKey(path string) string {
	if real, err := pathident.CanonicalProspective(path); err == nil {
		return real
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Clean(abs)
}

// interruptedKept derives the actually-ingested subset of an interrupted
// batch's members for the signaled-stop arm (2026-12-03 owner ruling, item
// 28): the members whose engine evidence shows at least one accepted line —
// the M01 per-source outcome, ticked DURING the run, so it reflects exactly
// how far the interrupted parse got. The key mirrors the engine's own
// spelling (lexical filepath.Abs + Clean of the job path — the engine's own
// fallback to the raw spelling on Abs error, pipeline.go/shard.go's
// sourceOutcomeFor sites): NOT monitorPathKey, whose symlink resolution can
// diverge from the engine's lexical key and wrongly drop an ingested name.
// Absent entry (the member never reached a parse loop) = not ingested. Call
// BEFORE live.dropEng(): dropEng nils the engine's metrics pointer, and
// after it the evidence is unreadable (a kept build placed later silently
// keeps nothing — the RED-first pin guards this ordering).
func interruptedKept(members []monCandidate, eng *tuiEngine) []string {
	m := eng.mPtr.Load()
	if m == nil {
		return nil
	}
	var kept []string
	for _, c := range members {
		abs, err := filepath.Abs(c.path)
		if err != nil {
			abs = c.path
		}
		if m.SourceAccepted(filepath.Clean(abs)) {
			kept = append(kept, filepath.Base(c.path))
		}
	}
	return kept
}

// liveRow shares the running batch's state with the renderer ticker: which
// table row is active and the engine sink the run keeps handing its metrics
// to. Since coalescing (2026-11-30 owner decision) every poll-batch is ONE
// run, so the RUNNING percentage is that run's whole-batch fraction — no
// per-file handover arithmetic any more.
type liveRow struct {
	mu     sync.Mutex
	active bool
	row    int
	eng    *tuiEngine
	// files is the CURRENT batch's file basenames (most recent last) —
	// the second box's content. Since item 22 (2026-12-02 owner ruling)
	// the list enters at batch LAUNCH: start() + setFiles(pre) publishes
	// the batch's post-recheck members under the Ingesting title. Item 64
	// (b), 2026-12-03 owner ask: the completion flip RESETS the box to the
	// idle state on every batch-terminal outcome — the names belong to the
	// run in progress, no leftover rows after it completes (the waiting
	// line returns on the first post-flip frame). A STOPPED batch
	// (2026-12-03 owner ruling, item 28) still REPLACES the list with the
	// interrupted run's accepted-member subset — empty when nothing was
	// accepted (a run that kept nothing must not end advertised) — but the
	// session then exits, so no idle frame can render a leftover.
	// start() clears it too (a new batch is a fresh window).
	files []string
}

func (l *liveRow) start(row int, eng *tuiEngine) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active, l.row, l.eng, l.files = true, row, eng, nil
	// The engine still holds the PREVIOUS batch's last snapshot between
	// batches; a first sample before the new batch's run resolves would
	// read its stale fraction (2026-11-22 review F5). Drop it so the
	// sample starts at the completed share.
	l.dropEngLocked()
}

// setFiles replaces the box's file list; setFiles(nil) clears it. The
// batch arm publishes the launch-time pre-list right after start() (item
// 22) and the status flip RESETS the list to nil on every batch-terminal
// outcome (item 64 b: the box returns to the waiting-line idle state — the
// names belong to the run in progress, no leftover rows) — the signaled
// stop arm replaces the list with the interrupted run's accepted-member
// subset through stopBatch's setFiles(kept), nil kept (nothing accepted)
// being the same clear (2026-12-03 owner ruling, item 28). The loop's
// idle arm never calls it: after the flip the box is ALREADY idle. (A pure
// precheck history-skip poll never reaches the flip: with nothing pending
// the loop continues at the idle arm before any batch row starts.)
func (l *liveRow) setFiles(names []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.files = names
}

// filesSnapshot copies the box's file list for the render ticker.
func (l *liveRow) filesSnapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.files...)
}

// dropEng discards the current engine snapshot between batches (batch start,
// clean completion, failure) so the live pct only counts fresh live metrics.
func (l *liveRow) dropEng() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropEngLocked()
}

func (l *liveRow) dropEngLocked() {
	if l.eng != nil {
		l.eng.mPtr.Store(nil)
		l.eng.rPtr.Store(nil)
	}
}

func (l *liveRow) finish() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active = false
}

// running reports whether a poll-batch is currently executing: the renderer
// fades the elapsed timer to muted while a batch holds the countdown at (0s).
func (l *liveRow) running() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active
}

// progress folds the running batch's live engine snapshot into the row's
// data cell: the pct plus the current phase step label. A stale engine
// snapshot (between batches) self-corrects on the next tick: the pct holds
// its last value and the step label empties (no phase is running).
func (l *liveRow) progress(tbl *monitortable.Table) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.active || l.eng == nil {
		return
	}
	if m, r := l.eng.mPtr.Load(), l.eng.rPtr.Load(); m != nil && r != nil {
		snap := ulpengine.StatsSnapshot(m, r, tuistat.Rates{}, time.Now())
		// (#2 audit, accepted): Fraction is per-phase and resets at phase
		// boundaries — the engine's honest per-phase semantics. Phase is the
		// current step label the RUNNING data cell renders beside the pct.
		tbl.SetPct(l.row, snap.Fraction)
		tbl.SetStep(l.row, snap.Phase)
		return
	}
	tbl.SetStep(l.row, "")
}

// monTotals accounts for every clean unit at exit, even in a FAILED or
// STOPPED batch. The live subtitle reads only published DONE batches.
// The ticker reads the subtitle and skip badge under mu.
type monTotals struct {
	mu                              sync.Mutex
	batches, runs, u, d, r, skipped int64
	libTotal                        int64
	libOD                           bool
	outputs                         []string
	units                           []string
	published                       monitorPublished
	// item-64 (a) `Library loaded` badge latch: libLoaded once an od scan
	// completed; libFailed sticky — the first library-load failure hides
	// the badge for the REST of the session (no flicker re-entry), elapsed
	// color unchanged.
	libLoaded, libFailed bool
}

// observeLibrary folds one run's library outcome into the session latch.
// A failure sticks (observeLibrary refuses to re-set libLoaded afterwards);
// a success shows the badge unless a failure already latched.
func (t *monTotals) observeLibrary(ok, failed bool) {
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
func (t *monTotals) libraryBadge() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.libLoaded && !t.libFailed
}

type monitorPublished struct {
	done, u, d, r int64
}

// publish adds one DONE batch; the display lock must cover Finish and this call.
func (t *monTotals) publish(u, d, r int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.published.done++
	t.published.u += u
	t.published.d += d
	t.published.r += r
}

func (t *monTotals) addBatch() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.batches++
}

func (t *monTotals) addRun(path string, u, d, r int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.runs++
	t.u += u
	t.d += d
	t.r += r
	if path != "" {
		t.units = append(t.units, path)
	}
}

func (t *monTotals) addSkipped(n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.skipped += int64(n)
}

// addClean folds one clean per-file run into the summary state: the run's
// library snapshot REPLACES the previous one (the box reports the library
// AFTER the last clean run) and its output paths join the first-seen union.
func (t *monTotals) addClean(libTotal int64, libOD bool, outputs []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.libTotal, t.libOD = libTotal, libOD
	for _, p := range outputs {
		if p == "" {
			continue
		}
		seenOut := false
		for _, q := range t.outputs {
			if q == p {
				seenOut = true
				break
			}
		}
		if !seenOut {
			t.outputs = append(t.outputs, p)
		}
	}
}

func (t *monTotals) get() (batches, runs, u, d, r, skipped int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.batches, t.runs, t.u, t.d, t.r, t.skipped
}

// library returns the last clean run's library snapshot.
func (t *monTotals) library() (total int64, od bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.libTotal, t.libOD
}

// outputPaths returns the union of every clean run's output paths.
func (t *monTotals) outputPaths() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.outputs
}

// unitPaths returns a copy of every ingested unit's path in completion order.
func (t *monTotals) unitPaths() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.units...)
}

// monitorSessionBadges renders the MONITOR header's remaining muted badge
// slot (joinHeaderBadges): the skip count only — the session Σ moved to its
// own muted subtitle line under the header (monitorSubtitle).
// The skip badge only appears when files were skipped.
func monitorSessionBadges(tot *monTotals) string {
	_, _, _, _, _, skipped := tot.get()
	if skipped == 0 {
		return ""
	}
	return joinHeaderBadges([]string{fmt.Sprintf("skipped %d", skipped)})
}

// monitorSubtitle wraps whole segments under the M in MONITOR. Only a
// segment wider than the entire budget is clamped.
func monitorSubtitle(tot *monTotals, w, titleStart int) []string {
	tot.mu.Lock()
	published := tot.published
	tot.mu.Unlock()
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
	budget := max(1, w-titleStart-leftPad)
	indent := strings.Repeat(" ", titleStart)
	// Raw ansi.Truncate is safe here: recap segs are fmt/Sprintf ASCII by
	// construction (item 90 review N2) — route through tuiframe.TruncateToBudget
	// if this class ever carries wide graphemes.
	line := func(s string) string { return indent + mutedStyle.Render(ansi.Truncate(s, budget, "…")) }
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

// monitorFrameLines composes the live -monitor frame: blank, the MONITOR
// phase header (the same spinner icon + elapsed clock as every per-run
// phase header, with the countdown to the next sweep in the phase tag —
// phase-colored while idle; while a batch runs the tag splits: MONITOR
// keeps its phase color and the (Ns) countdown renders muted, alongside
// the elapsed timer fading to muted (2026-11-27 owner feedback,
// superseding the 2026-11-23 always-colored wording) — and the skip
// badge in the muted badge slot), the
// muted per-counter subtitle lines aligned to MONITOR (after the first
// DONE batch), ONE muted horizontal rule
// under the title block (the same design the table's header rule uses),
// blank, the session table inside the shared gradient box, then the
// live-screen footer — renderMainFrame's shape minus the progress bars. On
// a TTY the table renders through RenderStyled + DefaultStyles and the
// muted ctrl+c hint closes the footer LEFT-aligned under the frame's other
// left-aligned lines (mirroring the right-aligned open-source tagline); a
// pipe snapshot (never this frame) keeps the plain Render — zero ANSI on
// pipes. Table layout uses the actual body budget, and the composed
// frame is clamped in case the box minimum exceeds it.
func monitorFrameLines(w int, tbl *monitortable.Table, started, next time.Time, tot *monTotals, running bool, tty bool, ingested []string) []string {
	now := time.Now()
	rem := int(math.Ceil(time.Until(next).Seconds()))
	if rem < 0 {
		rem = 0 // a sweep/batch is running: due now
	}
	prefix := indentSpace + spinnerStyle.Render(spinnerFrame(now)) + "  "
	var left string
	if running {
		left = prefix + phaseStyle.Render("MONITOR") + " " +
			mutedStyle.Render(fmt.Sprintf("(%ds)", rem)) + monitorSessionBadges(tot)
	} else {
		left = prefix + phaseStyle.Render(fmt.Sprintf("MONITOR (%ds)", rem)) + monitorSessionBadges(tot)
	}
	// While a batch runs the countdown splits (sfl's shape): MONITOR keeps
	// its phase color, the (Ns) value renders muted; the elapsed timer also
	// fades to muted (2026-11-23 owner feedback, as amended per plan-review
	// B). Idle keeps the whole tag phase-colored.
	elapsed := timeStyle.Render(formatDuration(now.Sub(started)))
	if running {
		elapsed = mutedStyle.Render(formatDuration(now.Sub(started)))
	}
	// item-64 (a) `Library loaded` badge: immediately LEFT of the elapsed
	// clock, one space gap, shown for the whole session the library is
	// loaded (the sticky latch), including while a batch runs — the badge
	// keeps its static hue while the clock fades, which is the
	// no-animation reading. It self-yields below its fit threshold (pad >=
	// 1), which includes the binding below-40-cols rule (the badge drops,
	// elapsed keeps its color/position).
	badge := ""
	if tot.libraryBadge() {
		badge = libBadgeStyle.Render("Library loaded") + " "
	}
	if w-leftPad-tuiVisibleWidth(left)-(tuiVisibleWidth(badge)+tuiVisibleWidth(elapsed)) < 1 {
		badge = ""
	}
	header := renderHeader(left, badge+elapsed, w)
	st := monitortable.Styles{}
	if tty {
		st = monitortable.DefaultStyles()
	}
	sub := monitorSubtitle(tot, w, tuiVisibleWidth(prefix))
	rows := monitorTableRows
	// The table renders only what the terminal height leaves after the
	// chrome, budgeted in PHYSICAL lines: a DONE row is 3 lines (one per
	// U/D/R counter) and the header rule is structural, so a row cap alone
	// cannot bound the frame — pass the line budget (the subtitle's wrap
	// lines shrink it) and let the table drop whole oldest rows to fit, so
	// the footer is never clipped by the table.
	// The ingested box reserves its fixed height from the table budget; on
	// a terminal that cannot afford it without clipping the footer (short
	// terminal × wrapped subtitle) it is OMITTED — the same omit-don't-clip
	// rule as sfl's issues block — and the table budgets on the pre-box
	// height (its 5-line minimum floor restored).
	ingH := monitorIngestedBoxHeight
	if monTermHeight()-1-monitorFrameChrome-(len(sub)-1)-ingH < 7 {
		// Below the old table floor (header + rule + the 3-line DONE
		// row) the box cannot be afforded: omit it — the same
		// omit-don't-clip rule as sfl's issues block — and budget the
		// table on the pre-box height.
		ingH = 0
	}
	avail := monTermHeight() - 1 - monitorFrameChrome - (len(sub) - 1) - ingH
	if avail < 5 {
		avail = 5 // header + rule + a 3-line DONE row
	}
	var body []string
	if budget := max(0, boxInnerWidth(w)); budget > 0 {
		body = tbl.RenderStyledMaxLines(rows, avail, budget, st)
	}
	box := gradientBox(body, contentWidth(w), gradStart, gradEnd)
	boxLines := strings.Split(indentBlock(box, leftPad), "\n")
	// The second bordered box (owner ask, 2026-12-01; item 22,
	// 2026-12-02: the box's title keys on the frame's running bool —
	// `Ingesting` while a batch runs, `Ingested` otherwise): the current
	// batch's files, fixed size like the table box — title + five slots
	// inside, blank when no batch is running.
	// The empty idle state shows the static waiting title (item 31,
	// 2026-12-03 owner pick; item 40 removed the breathing animation —
	// one fixed color, no clock input anywhere in the swap).
	// Item 64 (c): the engine's body width is the box builder's usable
	// inner (contentWidth minus the two borders + two padding cols) — the
	// SAME value gradientBox pads the composed rows to.
	ingBox := gradientBox(monitorIngestedBodyIdle(ingested, running, contentWidth(w)-6), contentWidth(w), gradStart, gradEnd)
	ingLines := strings.Split(indentBlock(ingBox, leftPad), "\n")
	// The title rule spans the box's own content width at the frame's
	// indent — the same ─ family the table's header rule draws, so header,
	// rule and box read as one design. Below 8 columns the content width
	// goes negative: clamp to 0 (the rule collapses to an empty line)
	// instead of panicking inside the render goroutine (2026-11-22
	// review F3).
	ruleW := contentWidth(w)
	if ruleW < 0 {
		ruleW = 0
	}
	var rule string
	if ruleW > 0 {
		rule = indentSpace + mutedStyle.Render(strings.Repeat("─", ruleW))
	}
	out := []string{"", header}
	out = append(out, sub...)
	out = append(out, rule, "")
	// The Ingested box sits ABOVE the run table (owner ruling, 2026-12-01:
	// the run list keeps expanding and would push a bottom box out of
	// frame; the file box is fixed-size with no incrementals). Same
	// builders/geometry; the budget reservation is order-independent.
	if ingH != 0 {
		out = append(out, ingLines...)
	}
	out = append(out, boxLines...)
	out = append(out, renderLiveScreenFooter(w)...)
	if tty {
		out = append(out, renderMonitorQuitHint())
	}
	for i, line := range out {
		if w <= 0 {
			out[i] = ""
		} else {
			out[i] = trimToDisplayWidth(line, w)
		}
	}
	return out
}

// runMonitorSession watches inputDir and ingests approved stable new files,
// one per-file run at a time through the extracted unit (§II.5). It owns the
// session signal context and the process exit: Ctrl+C stops the session with
// the final frame and exit 130.
func runMonitorSession(cfg *runConfig, inputDir string, every time.Duration) {
	ctx, cancel, signaled := reg.SignalContext()
	defer cancel()

	// Startup validation the per-run unit cannot express at directory scope
	// (§II.7): the badge target and the -json FILE target may not live
	// inside the watched tree — the existing collision rejection, kept
	// unchanged — nor overlap the history database, and the FILE is opened
	// ONCE per invocation with O_CREATE|O_WRONLY|O_TRUNC so previous
	// sessions are truncated here, never per batch. Every ENABLED spelling
	// routes through exactly one arm (external review M8): a FILE path
	// (including the literal file:- escape, which is NOT the stdout
	// sentinel) opens the session writer here, and the stdout spellings
	// keep their per-run stdout emitters.
	//
	// The badge check runs at session start ALWAYS (2026-11-22 review:
	// it used to live only inside the -json FILE arm, so a plain
	// `-monitor -badge <watched>/b.svg` started unprotected and the badge
	// write clobbered pending/seen input files). The protected set is the
	// one-shot run's own list (sfuBadgeProtected) over the watched tree,
	// which main Stat-validates as an existing directory, so it needs no
	// dir-intent spelling.
	if cfg.badge != "" {
		// Pre-stamp guard: per-unit stamps are minted later, inside each
		// unit's run, so resolution here uses the legacy name (empty stamp).
		// Sound because the guard's directory arms are stamp-independent —
		// the same dir resolves the same way with or without a stamp — and
		// an exact-path clobber of a fixed protected path (e.g.
		// `-json <dir>/badge-sfu.png`) is structurally impossible now that
		// per-unit writes carry per-unit stamps: the old fixed-name
		// collision class dies by construction.
		if err := badge.CheckNoCollision(badge.ResolveWriteTarget(cfg.badge, "sfu", ""), sfuBadgeProtected(cfg, inputDir)); err != nil {
			usagef("%v", err)
		}
	}
	// RR-6.6 at session scope: each unit runs with a FILE input, so the
	// one-shot nesting guard never fires, and the excluded set dies at
	// restart — the next session would ingest and -del the previous one's
	// sfu_*.txt output. Same exemptions as one-shot, updated for the
	// shared-zst feature: -zst/-od output is never a .TXT candidate
	// (CollectInputs admits only .txt unless -shared-zst is on, and the
	// shared-zst nesting guard below refuses a .zst-output dir inside the
	// watched tree), -odr deletes nothing. Output-mode errors are left to
	// the per-unit run's usage path.
	if cfg.delSrc && !cfg.zst {
		mode, merr := resolveOutputMode(cfg.out, cfg.outDedup, cfg.outDryRun, cfg.odPassed, cfg.odrPassed, cfg.odrCfg)
		if merr == nil && !mode.dryRun && !mode.destDedup {
			if outDir, _, derr := outdir.ResolveDir(mode.outFlagName, mode.outArg); derr == nil {
				outDirAbs, aerr := filepath.Abs(outDir)
				if aerr != nil {
					usagef("resolve output dir: %v", aerr)
				}
				if err := rejectDelOutputInInputTree(outDirAbs, inputDir); err != nil {
					usagef("%v", err)
				}
			}
		}
	}
	// Shared-zst nesting guard (one-shot twin in runOnce): with the feature
	// enabled, a .zst-output directory nested inside the watched tree would
	// rediscover the library's own sfu_*.txt.zst archives as candidates
	// every poll. Dry-run exempt (nothing is written or re-ingested).
	if nestDir := sharedZstNestingOutputDir(cfg, inputDir); nestDir != "" {
		usagef("%v", rejectSharedZstOutputInInputTree(nestDir, inputDir))
	}
	if cfg.jsonTarget != "" && (cfg.jsonTarget != "-" || cfg.jsonLiteral) {
		if err := rejectJSONOutInputCollision(cfg.jsonTarget, cfg.jsonLiteral, inputDir, nil, cfg.parseRules); err != nil {
			usagef("%v", err)
		}
		if cfg.historyOn {
			if hit := history.JSONOutHistoryCollision(cfg.jsonTarget, cfg.historyPath); hit != "" {
				usagef("invalid -json target %q: overlaps history database %q", cfg.jsonTarget, hit)
			}
		}
		if cfg.jsonEvery <= 0 {
			usagef("invalid -json-every %v: must be positive", cfg.jsonEvery)
		}
		f, err := os.OpenFile(cfg.jsonTarget, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			usagef("open -json file: %v", err)
		}
		defer f.Close()
		cfg.jsonSessionWriter = f
	} else if cfg.jsonTarget == "-" && !cfg.jsonLiteral && cfg.jsonEvery <= 0 {
		// The per-run newJSONOut would catch this too, but only as a FAILED
		// row per poll; refuse the invocation up front.
		usagef("invalid -json-every %v: must be positive", cfg.jsonEvery)
	}

	// Session debug file (#14): one per invocation, CWD convention like
	// runOnce's sfu-debug-<stamp>.log, lazily only under -debug. Every line
	// goes through Event, which flushes — no exit-flush hook to arm. Under
	// -silent the file still writes (-debug is a file, not stdout prose).
	var monDbg *ulpengine.DebugLog
	var monDbgPath string
	if cfg.debug {
		cwd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "sfu: getwd: %v\n", err)
			reg.ExitWithCode(exitcode.Error)
		}
		runID, err := ulpengine.NewRunID()
		if err != nil {
			fmt.Fprintf(os.Stderr, "sfu: %v\n", err)
			reg.ExitWithCode(exitcode.Error)
		}
		f, path, err := ulpengine.CreateArtifactFile(cwd, "sfu-monitor-debug-"+ulpengine.RunStamp(time.Now(), runID), ".log", 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "sfu: debug log: %v\n", err)
			reg.ExitWithCode(exitcode.Error)
		}
		monDbg = ulpengine.NewDebugLogFile(f)
		defer monDbg.Close()
		monDbgPath = path
	}

	tbl := monitortable.New()
	gate := monitortable.NewStabilityGate(monitorStabilityWindow)
	// monSeenStamp mirrors sfl's monitorStamp (Scrutizer audit 3 twin,
	// 2026-12-01): the (size, mtime) pair the walk observed at mark time.
	// The seen filter re-opens on ANY delta. The Telegram/browser pattern
	// (2026-11-30 owner report) pauses a download while the next one runs
	// and resumes it later: the stability window cannot tell "finished"
	// from "paused", so a stalled mid-download file can be ingested
	// partial — and a later-resumed file must come back. Any seen file
	// whose size CHANGED since its mark is re-opened (unseen, re-gated)
	// and re-ingested: a GROWTH is the resumed remainder, and a DROP is a
	// restart-from-scratch (the file shrinks toward 0 and regrows —
	// 2026-11-30 owner round). The changed file's history identity differs
	// from the partial record, so the skip arm cannot hide it. The mtime
	// leg closes the audit's twin hole: a same-size replacement (fresh
	// mtime, equal bytes count) re-runs instead of staying seen.
	seen := map[string]monSeenStamp{}
	excluded := map[string]struct{}{}
	// The session debug file lives in the invocation CWD — which may be the
	// watched directory; never let the session's own artifact come back as
	// the next poll's candidate.
	if monDbgPath != "" {
		excluded[monitorPathKey(monDbgPath)] = struct{}{}
		monDbg.Event("monitor: session start input=%s interval=%s debug=%v del=%v history=%v",
			inputDir, every, cfg.debug, cfg.delSrc, cfg.historyOn)
	}
	// lastPoll tracks the previous poll's gate-candidate paths so pendings
	// whose file vanished from the walk can be Forgotten (sfl's shape) —
	// a pending entry for a deleted file would otherwise sit forever.
	lastPoll := map[string]struct{}{}
	eng := &tuiEngine{}
	cfg.engineSink = eng
	cfg.sessionCtx = ctx
	cfg.sessionSignaled = signaled

	live := &liveRow{}
	tot := &monTotals{}
	started := time.Now()
	// The session's skip TALLY stays honest while a failed -del retry loops:
	// the retry path deliberately leaves its source unmarked (so the next
	// poll retries), but one logical source is only ever ONE skipped file —
	// re-classifying the same source every poll must not re-count it.
	skipCounted := map[string]struct{}{}
	// Keep the original clean, recorded run's snapshots and protected
	// outputs for a failed -del retry. A history hit at the same path
	// does not authorize deleting a replacement.
	delRetry := map[string]runResult{}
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
	armSweep := func() { nextSweep.Store(time.Now().Add(every).UnixNano()) }
	armSweep()

	// Display (2026-11-22 rework): on a TTY the session table is ONE live
	// alt-screen frame, redrawn in place every tick (idle included — the
	// header clock ticks; in-place redraw is not spam), torn down through
	// the restore registry exactly like the per-run frame so force-exits
	// restore the terminal. On a pipe the frame never enters the alt screen
	// and stderr carries ONE plain snapshot per actual STATE change —
	// Fingerprint excludes the live pct, so a RUNNING row's moving
	// percentage never re-prints while a new row or status transition always
	// does; no per-tick output, no final duplicate. -silent/-json/-no-tui
	// (showTable=false) get neither surface.
	// The tty gate honors the vtOK safeguard exactly like the per-run TUI
	// (tuiOff → tuistat.ShowLiveDisplay passes cfg.vtOK): on a legacy
	// console that cannot render ANSI the session degrades to the plain
	// snapshot path — no alt screen, no styled frame — so escapes never
	// leak as raw text.
	frame := tuiFrame{tty: stderrIsCharDevice() && cfg.vtOK}
	issues := newMonIssues(started)
	diagnostics := monitorDiagnostics{dbg: monDbg}
	var diag io.Writer = os.Stderr
	if cfg.showTable && frame.tty {
		diag = &diagnostics
		cfg.monitorDiagnostics = diag
	}
	// Tee every diagnostic into the live issues file as it happens
	// (sfl parity): the tty buffer stays capped, the file does not.
	if issues != nil {
		diag = io.MultiWriter(diag, writerFunc(issues.write))
	}
	// historyDisabledTold caps the PER-RUN fail-open warn (a corrupt or
	// read-only history database disables the skip check for the whole
	// session) to ONE issues-tee row.
	historyDisabledTold := false
	// danglingTold caps the dangling-symlink skip row to ONE per path per
	// session: a persistent dangling link would otherwise re-warn every poll.
	danglingTold := map[string]bool{}
	reg.Set(frame.close)
	defer reg.Clear()
	defer frame.close()

	// Serialize compose AND draw with terminal row changes. Lock order:
	// displayMu before live/table/totals/frame; none of those locks enters
	// draw. Discovery, engine work and pct sampling stay outside displayMu.
	var displayMu sync.Mutex
	draw := func() {
		displayMu.Lock()
		defer displayMu.Unlock()
		frame.draw(monitorFrameLines(termWidth(), tbl, started, nextSweepAt(), tot, live.running(), true, live.filesSnapshot()))
	}
	stopBatch := func(row, files int, size int64, kept []string) {
		displayMu.Lock()
		defer displayMu.Unlock()
		tbl.Stop(row, files, size)
		live.finish()
		// A Ctrl+C mid-batch flips the box to the interrupted run's
		// actually-ingested subset (2026-12-03 owner ruling, item 28): a
		// batch that had already ingested files keeps their names under
		// the Ingested title; nil kept (nothing accepted, or dry-run) is
		// the old clear — a run that kept nothing must not end
		// advertised (item 22, 2026-12-02). Sole caller is the signaled
		// arm; kept is derived by interruptedKept BEFORE live.dropEng
		// nils the engine's evidence pointer.
		live.setFiles(kept)
	}
	lastFingerprint := ""
	transition := func() {
		if !cfg.showTable {
			return
		}
		if frame.tty {
			draw()
			return
		}
		fp := tbl.Fingerprint()
		if fp == lastFingerprint {
			return
		}
		lastFingerprint = fp
		for _, ln := range tbl.Render(monitorTableRows, 0) {
			fmt.Fprintln(os.Stderr, ln)
		}
	}

	// The 300ms render ticker runs for the whole session — idle included —
	// and only ever on a TTY with the table shown; on a pipe the per-tick
	// draw no-ops and transition above is the only output.
	stopDraw := make(chan struct{})
	var drawWG sync.WaitGroup
	if cfg.showTable && frame.tty {
		drawWG.Add(1)
		go func() {
			defer drawWG.Done()
			winch := make(chan os.Signal, 1)
			notifyTerminalResize(winch)
			defer signal.Stop(winch)
			ticker := time.NewTicker(300 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopDraw:
					return
				case <-winch:
					frame.redrawOnResize()
				case <-ticker.C:
					live.progress(tbl)
					draw()
				}
			}
		}()
	}

	closeDisplay := func() {
		close(stopDraw)
		drawWG.Wait()
		frame.close()
	}

	// The dry-run mode the skip precheck needs (read-only store on -odr);
	// resolveOutputMode errors here surface via the per-file run's usage
	// exit, so treat them as "no skip detection". Resolved regardless of
	// -history since the Ingested box gate reads it too (F2, 2026-12-01).
	monDryRun := false
	if mode, err := resolveOutputMode(cfg.out, cfg.outDedup, cfg.outDryRun, cfg.odPassed, cfg.odrPassed, cfg.odrCfg); err == nil {
		monDryRun = mode.dryRun
	}
	// pendingFiles tracks candidates the stability gate held back so the
	// pending → ready transition gets a debug line instead of silently
	// becoming a batch member.
	pendingFiles := map[string]struct{}{}

poll:
	for {
		// the shared-zst opt-in widens the candidate extensions (.zst beside
		// .txt); disabled, this is the .txt-only poll, byte-identical
		inputs, danglingInputs, derr := ulpengine.CollectInputsExDangling(inputDir, cfg.sharedZst)
		if derr != nil {
			if !strings.Contains(derr.Error(), "no .txt files found under: ") {
				// An empty tree is a normal poll result; anything else (the
				// watched directory vanished, unreadable) is environmental
				// and fatal — same policy as the one-shot arm.
				closeDisplay()
				diagnostics.flush(os.Stderr)
				fmt.Fprintf(os.Stderr, "sfu: input: %v\n", derr)
				monDbg.Event("monitor: fatal input error: %v", derr)
				reg.ExitWithCode(exitcode.Error)
			}
		}
		for _, dangled := range danglingInputs {
			// Fail-open (qa-bench item 119 row 3): a dangling symlink is a
			// skip with a warn, never a batch failure. The tabular row (the
			// A9 shared kind/path/detail schema) goes
			// to the shared diag stream (teed into the issues file), once
			// per path per session.
			if !danglingTold[dangled] {
				danglingTold[dangled] = true
				fmt.Fprintf(diag, "%s	%s	%s\n", sflog.IssueDanglingSymlink, dangled, "no such file or directory")
			}
		}

		// Classify: regular files only, unseen, un-excluded (§II.3). The
		// ready-check (structural gate + stability window) runs AFTER the
		// history-skip classification (2026-11-30 tail-gate round): a file
		// history already resolves (hit, seen, rejected-seen) never pays a
		// gate probe — QA measured history skips at ~6 ms while the old
		// order gated every candidate first, across the whole set.
		var classified []monCandidate
		var classifiedBytes int64
		polled := make(map[string]struct{}, len(inputs))
		// Same-batch dedupe by CANONICAL key: a symlink alias of an approved
		// candidate resolves to the same key and would otherwise run the same
		// logical file twice — the second run's history check then reads as a
		// spurious skip. First spelling wins.
		approvedKeys := make(map[string]struct{}, len(inputs))
		for _, p := range inputs {
			key := monitorPathKey(p)
			info, serr := os.Stat(p)
			if serr != nil || !info.Mode().IsRegular() {
				continue
			}
			if st, ok := seen[key]; ok {
				// Growth/shrink re-open (owner picks 2 and 3, 2026-11-30):
				// a seen file whose size changed since its mark is a
				// resumed download (growth) or a restart-from-scratch
				// (shrink toward 0). Re-open it: unseen, re-gated, and
				// re-ingested — the changed file's history identity
				// differs from whatever the partial record kept. The mtime
				// leg (Scrutizer audit 3 twin) also re-opens a same-size
				// replacement instead of leaving it seen all session.
				if st.size != info.Size() || !st.mtime.Equal(info.ModTime()) {
					delete(seen, key)
					delete(delRetry, key)
					gate.Forget(p)
					monDbg.Event("resume: %s changed since ingest (size %d → %d); re-ingesting", p, st.size, info.Size())
				} else {
					continue
				}
			}
			if _, ok := excluded[key]; ok {
				continue
			}
			// Same-batch dedupe by CANONICAL key (after the regular check, so
			// a non-regular spelling cannot shadow a valid alias): a symlink
			// alias of an approved candidate resolves to the same key and
			// would otherwise run the same logical file twice — the second
			// run's history check then reads as a spurious skip. First
			// spelling wins.
			if _, ok := approvedKeys[key]; ok {
				monDbg.Event("batch: %s is a same-batch alias of an approved file, skipping", p)
				continue
			}
			approvedKeys[key] = struct{}{}
			polled[p] = struct{}{}
			// Instance identity (M11): captured at classification, fresh
			// every poll; a member approved later in THIS poll carries a
			// same-poll snapshot, and a deferred member's stale snapshot is
			// simply discarded (candidates are rebuilt each poll).
			inst, instOK := ulpengine.FileInstanceID(p)
			classified = append(classified, monCandidate{path: p, key: key, info: info, inst: inst, instOK: instOK})
			classifiedBytes += info.Size()
		}
		for p := range lastPoll {
			if _, ok := polled[p]; !ok {
				gate.Forget(p)
				delete(pendingFiles, p)
			}
		}
		lastPoll = polled
		// §II.3: the session context is checked right after discovery...
		if ctx.Err() != nil {
			break poll
		}
		monDbg.Event("poll: discovered=%d classified=%d bytes=%d", len(inputs), len(classified), classifiedBytes)
		if len(classified) == 0 {
			// (#10) Arm HERE, immediately before the wait it counts down
			// through — not at the loop top, where a batch in this
			// iteration would have consumed the interval and frozen the
			// header at (0s) through the sleep.
			armSweep()
			timer := time.NewTimer(every)
			select {
			case <-ctx.Done():
				timer.Stop()
				break poll
			case <-timer.C:
			}
			continue
		}

		// History-skip classification (#2) BEFORE the batch row starts: a
		// file the history check completes must never render a table row.
		// One prepareHistory over the batch (the same sampled fingerprint
		// machinery the run uses) splits hits from pending; hits are marked
		// seen so they re-check once per session, not once per poll. The
		// run re-checks its own input; a drift between the two snapshots is
		// caught by the per-run skipped arm below and counted the same way.
		pending := classified
		pendingBytes := classifiedBytes
		if cfg.historyOn {
			store, _ := openSFUHistory(cfg.historyPath, monDryRun)
			if disabled, isDisabled := history.IsDisabled(store); isDisabled {
				// PER-RUN fail-open: the batch runs with no history skip.
				// Warn once per session, in the shared kind/path/detail row
				// shape the issues tee carries.
				if !historyDisabledTold {
					historyDisabledTold = true
					fmt.Fprintf(diag, "history-disabled	%s	%v\n", cfg.historyPath, disabled.Err)
				}
			} else if store == nil {
				// Read-only open of a missing dry-run database: nothing has
				// ever been recorded, so nothing can skip — run the batch.
			} else {
				paths := make([]string, len(classified))
				for i, c := range classified {
					paths[i] = c.path
				}
				prepared, err := prepareHistory(ctx, store, paths, nil)
				_ = store.Close()
				if err != nil {
					if ctx.Err() != nil {
						break poll
					}
					fmt.Fprintf(diag, "sfu: input: history skip check: %v\n", err)
				} else {
					// PendingPaths come back RESOLVED (absolute) while the
					// approved candidates keep their discovery spelling, so
					// the set is compared through the same canonical keys
					// the loop already builds (monitorPathKey == c.key).
					pendingKeys := make(map[string]struct{}, len(prepared.PendingPaths))
					for _, p := range prepared.PendingPaths {
						pendingKeys[monitorPathKey(p)] = struct{}{}
					}
					// Index hits by the same path key PendingPaths use so
					// discovery spelling matches resolved Hit Paths.
					hitsByKey := make(map[string]history.Candidate, len(prepared.Hits))
					for _, hit := range prepared.Hits {
						for _, p := range hit.Paths {
							hitsByKey[monitorPathKey(p)] = hit
						}
					}
					// M01 middle path: candidates recorded rejected-seen
					// (parse ran, every line rejected) skip the run at poll
					// time too — but they do NOT take the first-sight -del
					// purge (a rejected file is retained) and never read as
					// "already completed". Also in Pending: they must re-run
					// in a plain invocation.
					rejectedSeenByKey := make(map[string]struct{}, len(prepared.RejectedSeen))
					for _, cand := range prepared.RejectedSeen {
						for _, p := range cand.Paths {
							rejectedSeenByKey[monitorPathKey(p)] = struct{}{}
						}
					}
					// New slice — pending aliases classified's backing
					// array, and filtering it in place would corrupt the
					// loop's own iteration.
					runnable := make([]monCandidate, 0, len(classified))
					pendingBytes = 0
					for _, c := range classified {
						if _, ok := pendingKeys[c.key]; ok {
							if _, rej := rejectedSeenByKey[c.key]; rej && c.unchanged() {
								if _, counted := skipCounted[c.key]; !counted {
									skipCounted[c.key] = struct{}{}
									tot.addSkipped(1)
								}
								seen[c.key] = monSeenStamp{size: c.info.Size(), mtime: c.info.ModTime()}
								gate.Forget(c.path)
								monDbg.Event("skip: %s rejected before (history) — file kept", c.path)
								continue
							}
							// A rejected-seen file that grew since its
							// approval snapshot re-runs: the growth changed
							// its identity past the record (owner pick 2).
							runnable = append(runnable, c)
							pendingBytes += c.info.Size()
							continue
						}
						if _, counted := skipCounted[c.key]; !counted {
							skipCounted[c.key] = struct{}{}
							tot.addSkipped(1)
						}
						// Owner pick 2 (2026-11-30): -del never deletes a file
						// that is still growing — the veto gates BOTH the purge
						// and the seen mark. A resumed download grew past the
						// recorded identity between the run that recorded it
						// and now: keep the file, leave it unseen; the growth
						// re-open re-runs it.
						if !c.unchanged() {
							monDbg.Event("stability: %s grew since approval; purge deferred", c.path)
							continue
						}
						// First-sight purge under -del: prefer a parked
						// clean-run delRetry snapshot over a fresh Hits
						// synthetic (never overwrite original identity).
						// The purge pays the ready-composition (2026-11-30
						// reviewer fix): this arm runs BEFORE the
						// ready-check, so a restart-from-scratch
						// re-download can pass through the recorded
						// identity mid-download — never delete (or
						// retry-delete) a file that is not ready. Pure
						// skips keep skipping ungated.
						if cfg.delSrc && !monDryRun {
							ready := false
							switch {
							case ingestgate.InFlightName(c.path):
								monDbg.Event("gate: %s in-flight spelling; not ready this poll", c.path)
							default:
								switch ingestgate.Check(c.path, c.info.Size()) {
								case ingestgate.Incomplete:
									monDbg.Event("gate: %s truncated container; not ready this poll", c.path)
								case ingestgate.Complete:
									ready = true
								default:
									ready = gate.Ready(c.path, c.info.Size(), c.info.ModTime())
								}
							}
							if !ready {
								monDbg.Event("gate: %s not ready; purge deferred", c.path)
								continue // unseen: the hit re-classifies next poll
							}
							res, fromRetry := delRetry[c.key]
							ok := fromRetry
							if !ok {
								if hit, found := hitsByKey[c.key]; found {
									res = runResult{historyCandidates: []history.Candidate{hit}}
									ok = true
								}
							}
							if ok {
								removed, err := deleteMonitorUnit(ctx, monDbg, cfg.historyPath, monDryRun, c, res)
								if err != nil {
									fmt.Fprintf(diag, "sfu: -monitor: del %s: %v\n", c.path, err)
									if fromRetry {
										monDbg.Event("del: RETRY FAILED %s err=%v — file kept, retries next poll", c.path, err)
									} else {
										monDbg.Event("del: FAILED %s err=%v — file kept, retries next poll", c.path, err)
									}
									delRetry[c.key] = res
									continue
								}
								delete(delRetry, c.key)
								if removed {
									if fromRetry {
										monDbg.Event("del: removed %s (retry)", c.path)
									} else {
										monDbg.Event("del: removed %s", c.path)
									}
								}
							}
						}
						seen[c.key] = monSeenStamp{size: c.info.Size(), mtime: c.info.ModTime()}
						gate.Forget(c.path)
						monDbg.Event("skip: %s already completed (history)", c.path)
					}
					pending = runnable
				}
			}
		}
		if len(pending) == 0 {
			// Every classified file was a history hit (or the skip check is
			// unavailable): nothing to render, arm the idle timer and wait
			// like an empty poll (#10: arm immediately before the wait).
			armSweep()
			timer := time.NewTimer(every)
			select {
			case <-ctx.Done():
				timer.Stop()
				break poll
			case <-timer.C:
			}
			continue
		}

		// Ready-check composition (2026-11-30 owner round, run AFTER the
		// history precheck — history resolves at ~6 ms and must never pay a
		// gate probe): in-flight downloader spellings override everything;
		// a structurally truncated container is the same not-ready path as
		// a growing file (no run, no row, no history record, no -del); a
		// structurally complete container is ready without the stability
		// wait; anything with no structural verdict (sfu's .txt inputs have
		// none) keeps the stability timer.
		approved := make([]monCandidate, 0, len(pending))
		readyBytes := int64(0)
		for _, c := range pending {
			if ctx.Err() != nil {
				break poll
			}
			verdict := ingestgate.Check(c.path, c.info.Size())
			ready := false
			switch {
			case ingestgate.InFlightName(c.path):
				monDbg.Event("gate: %s in-flight spelling; not ready this poll", c.path)
			case verdict == ingestgate.Incomplete:
				monDbg.Event("gate: %s truncated container; not ready this poll", c.path)
			case verdict == ingestgate.Complete:
				ready = true
			default:
				ready = gate.Ready(c.path, c.info.Size(), c.info.ModTime())
			}
			if !ready {
				pendingFiles[c.path] = struct{}{}
				continue
			}
			approved = append(approved, c)
			readyBytes += c.info.Size()
			if _, was := pendingFiles[c.path]; was {
				delete(pendingFiles, c.path)
				monDbg.Event("stability: %s pending → ready", c.path)
			}
		}
		if len(approved) == 0 {
			// Everything pending was deferred at the ready-check: nothing
			// to render, arm the idle timer and wait like an empty poll
			// (#10: arm immediately before the wait).
			armSweep()
			timer := time.NewTimer(every)
			select {
			case <-ctx.Done():
				timer.Stop()
				break poll
			case <-timer.C:
			}
			continue
		}

		// Coalesced poll-batch (2026-11-30 owner decision): every member
		// still pending after the history precheck runs as ONE run — one
		// library load, one history check, one engine pass, one output
		// basename — instead of one run per file. Members whose approval
		// went stale since the poll are filtered out first (the per-unit
		// approval recheck, now per batch: a mismatch drops the member —
		// no run, no row, no seen mark — and the gate observation is
		// forgotten so the next poll re-gates it fresh). The run is the
		// unit for the engine; the members stay the unit for the fallible
		// post-run steps (growth veto, -del, seen marks).
		members := make([]monCandidate, 0, len(approved))
		membersBytes := readyBytes
		for _, c := range approved {
			// ...and again before the batch starts.
			if ctx.Err() != nil {
				break poll
			}
			if !c.unchanged() {
				gate.Forget(c.path)
				membersBytes -= c.info.Size()
				monDbg.Event("stability: %s approval changed; deferring", c.path)
				continue
			}
			members = append(members, c)
		}
		if len(members) == 0 {
			// Every approval went stale: no run to show; the next poll
			// re-gates them fresh (the empty-poll arm sleeps the interval).
			continue
		}
		var (
			files   int
			size    int64
			u, d, r int64
			reason  monitorFailure
		)
		count := len(members)
		displayMu.Lock()
		row := tbl.Start(count, membersBytes)
		live.start(row, eng)
		if !monDryRun {
			// Launch-time listing (item 22, 2026-12-02 owner ruling):
			// the box names the batch's staged members under the
			// Ingesting title from the first RUNNING frame — the
			// pre-list is the post-recheck members, the same list the
			// run consumes. The completion flip below RESETS the box
			// to the idle state (item 64 b) — the names belong to the
			// run in progress; dry-run gates the list (F2): nothing
			// is written, so nothing is listed.
			pre := make([]string, 0, len(members))
			for _, c := range members {
				pre = append(pre, filepath.Base(c.path))
			}
			live.setFiles(pre)
		}
		displayMu.Unlock()
		tot.addBatch()
		monDbg.Event("batch: start files=%d bytes=%d", count, membersBytes)
		transition()

		batchStart := time.Now()
		eng.mPtr.Store(nil)
		eng.rPtr.Store(nil)
		runCfg := *cfg
		runCfg.Input = ""
		runCfg.Inputs = make([]string, count)
		for i, c := range members {
			runCfg.Inputs[i] = c.path
		}
		res := runOnce(runCfg)
		// One latch site covers every arm that ran the batch (clean,
		// exit-4 nothing-parsed/park, run error): an od scan proves the
		// library loaded, a load failure sticky-hides the badge (item 64 a).
		tot.observeLibrary(res.odScanOK, res.odFailed)
		monDbg.Event("batch: run end exit=%d after %s", res.exit, time.Since(batchStart))
		// The interrupted batch's actually-ingested subset must be read
		// BEFORE dropEng nils the engine's per-source evidence (item 28):
		// only a signaled, non-dry-run batch keeps names.
		var kept []string
		if res.signaled && !monDryRun {
			kept = interruptedKept(members, eng)
		}
		// The finished run's engine snapshot is stale from here on: its
		// fraction (~1) would ride the ticker through the whole post-run
		// staged-delete/seen phase (2026-11-22 review F5, now per batch).
		live.dropEng()
		if res.signaled {
			monDbg.Event("batch: signaled after %s (ingested %d/%d)", time.Since(batchStart), len(kept), len(members))
			stopBatch(row, files, size, kept)
			transition()
			break poll
		}
		// Exclude the run's ACTUAL generated artifacts — outputs, the
		// -debug log, the -debug-reject recorder — for EVERY completed
		// batch run, clean OR failed, BEFORE the failure branch decides
		// retry (external review H6): the outputs and reject artifacts
		// exist before the history commit, so a failed run's output inside
		// the watched tree would otherwise reappear as the next poll's
		// candidate and recurse. Never directories (v6 blocker 4).
		for _, o := range res.outputs {
			excluded[monitorPathKey(o)] = struct{}{}
			monDbg.Event("exclude: %s", o)
		}

		// skipMember is the history-skip arm for one member: count the
		// skip once per source (the skipCounted guard — a parked-retry
		// re-entry through the precheck arm must not re-count), growth
		// veto before the purge and mark, then the first-sight purge under
		// -del and the seen mark. deleteMonitorUnit narrows the batch's
		// candidates to this member (memberHistoryCandidates).
		skipMember := func(c monCandidate, res runResult) {
			if _, counted := skipCounted[c.key]; !counted {
				skipCounted[c.key] = struct{}{}
				tot.addSkipped(1)
			}
			// Owner pick 2 (2026-11-30): growth veto before the purge and
			// mark — a grown file must re-run, not skip.
			if !c.unchanged() {
				monDbg.Event("stability: %s grew since approval; skip deferred", c.path)
				return
			}
			if cfg.delSrc && !monDryRun {
				removed, err := deleteMonitorUnit(ctx, monDbg, cfg.historyPath, monDryRun, c, res)
				if err != nil {
					fmt.Fprintf(diag, "sfu: -monitor: del %s: %v\n", c.path, err)
					monDbg.Event("del: FAILED %s err=%v — file kept, retries next poll", c.path, err)
					delRetry[c.key] = res
					return
				}
				if removed {
					monDbg.Event("del: removed %s", c.path)
				}
			}
			seen[c.key] = monSeenStamp{size: c.info.Size(), mtime: c.info.ModTime()}
			gate.Forget(c.path)
			monDbg.Event("skip: %s already completed (history, per-run check)", c.path)
		}

		// M01 middle path: this run's all-rejected sources (canonical
		// keys) are retained — recorded rejected-seen inside the run,
		// never deleted here, never re-run this session. The park arm in
		// the failure branch below matches members against the same keys.
		rejByKey := make(map[string]struct{}, len(res.rejectedPaths))
		for _, p := range res.rejectedPaths {
			rejByKey[p] = struct{}{}
		}
		if res.exit != 0 {
			// A usage-class exit (invalid flag combination) is
			// deterministic: it can never succeed on a retry, so the
			// monitor exits with it instead of re-running the same
			// failed invocation every poll.
			if res.exit == exitcode.Usage {
				closeDisplay()
				diagnostics.flush(os.Stderr)
				if cfg.monitorDiagnostics != nil {
					flag.Usage()
				}
				reg.ExitWithCode(res.exit)
			}
			// Non-signal failure: the members are NOT marked seen, so
			// they retry on the next poll (self-healing transient
			// failures); a persistently broken batch yields one FAILED
			// row per poll while the loop keeps watching.
			reason = max(reason, res.monitorReason())
			if reason == monitorNotULPFormat && len(res.rejectedPaths) > 0 {
				// Park (2026-12-03 owner decision): the parse read
				// lines and rejected every one — a deterministic format
				// rejection no retry can fix. ONE final row (the Fail
				// below carries the parameterized reason, never
				// repeated per poll), the members seen-marked so the
				// session never re-runs them, and per-member detail in
				// the issues file. KEEP + PARK: no -del purge — the
				// files stay on disk. The rejected-seen park record is
				// written inside the run (fail-open): if that write
				// failed, classification is stateless and re-derives
				// next poll — one repeated row, never a wrong
				// disposition.
				monDbg.Event("batch: parked (exit 4, all %d read lines rejected) — files kept, not retried", res.linesRead)
				for _, c := range members {
					if _, rej := rejByKey[c.key]; !rej {
						continue
					}
					if st, ok := res.rejectedStats[c.key]; ok {
						fmt.Fprintf(diag, "park: %s %s — file kept\n", c.path, memberRejectDetail(st))
					} else {
						// Stats-less fallback (unreachable through the
						// normal fold — classification and the stats lookup
						// share key construction): never attribute batch
						// totals to the member.
						fmt.Fprintf(diag, "park: %s (per-source counters unavailable; batch lines-read=%d) — file kept\n", c.path, res.linesRead)
					}
					seen[c.key] = monSeenStamp{size: c.info.Size(), mtime: c.info.ModTime()}
					gate.Forget(c.path)
				}
			} else {
				monDbg.Event("batch: failed (exit %d) — files kept, retries next poll", res.exit)
			}
		} else if res.skipped {
			// Drift arm: the run's own history check completed EVERY
			// member — the batch precheck passed files the run then found
			// recorded. Under -del, first-sight purge also deletes late
			// hits using the candidates runOnce returned; failure parks
			// delRetry and leaves the unit unmarked.
			for _, c := range members {
				skipMember(c, res)
			}
		} else {
			// Mixed late-hit classification: members the run's own
			// history check hit (drift between the precheck and the run)
			// skip; the rest were ingested by this run. Members map to
			// hits by canonical path key, never per index (the run
			// fingerprints one candidate per member).
			lateByKey := make(map[string]struct{}, len(res.lateHits))
			for _, hit := range res.lateHits {
				for _, p := range hit.Paths {
					lateByKey[monitorPathKey(p)] = struct{}{}
				}
			}
			// M01 middle path: this run's all-rejected sources are
			// retained — recorded rejected-seen inside the run, never
			// deleted here, never re-run this session (rejByKey was
			// built above the failure branch; the park arm shares it).
			first := true
			for _, c := range members {
				if _, hit := lateByKey[c.key]; hit {
					skipMember(c, res)
					continue
				}
				if _, rej := rejByKey[c.key]; rej {
					if _, counted := skipCounted[c.key]; !counted {
						skipCounted[c.key] = struct{}{}
						tot.addSkipped(1)
					}
					// Issues detail per non-parsed member (boss decision 2,
					// 2026-12-03): one line, monitor-authored so the tee
					// carries it. Once per member ever for an unchanged
					// file — the member is seen-marked below and, across
					// restarts, the history rejected-seen record routes it
					// to the silent precheck arm; only a changed identity
					// (content growth) or the locked same-size replacement
					// (mtime-leg) re-open yields a fresh line.
					if st, ok := res.rejectedStats[c.key]; ok {
						fmt.Fprintf(diag, "rejected: %s %s — file kept\n", c.path, memberRejectDetail(st))
					}
					// Seen-marked (approval size kept) so this session never
					// re-runs the member; a later GROWTH re-opens it through
					// the resume arm and the fresh parse re-records the new
					// identity as rejected-seen. The file stays on disk.
					seen[c.key] = monSeenStamp{size: c.info.Size(), mtime: c.info.ModTime()}
					gate.Forget(c.path)
					monDbg.Event("skip: %s rejected before (history) — file kept", c.path)
					continue
				}
				files++
				size += c.info.Size()
				// No per-member box bookkeeping: the launch-time
				// pre-list names every member under Ingesting, and the
				// flip resets the box to idle (item 64 b) — no kept
				// slice to trim any more.
				gate.Forget(c.path)
				if first {
					// The batch's U/D/R and library/output snapshot fold
					// once — the run's counters cover all its members.
					tot.addRun(c.path, res.u, res.d, res.r)
					tot.addClean(res.libraryTotal, res.odLibrary, res.outputPaths)
					first = false
				} else {
					tot.addRun(c.path, 0, 0, 0)
				}
				// Growth veto (owner pick 2, 2026-11-30): the run may have
				// ingested a PARTIAL member — the Telegram/browser pattern
				// pauses a download while the next one runs, and the 3s
				// stability window cannot tell "paused" from "finished".
				// If the file grew while (or after) it ran, do NOT mark it
				// seen and do NOT -del it: it re-enters the gate and
				// re-runs when stable. The partial history record cannot
				// hide it — the grown file's sampled identity differs in
				// size, so the skip arms miss.
				if !c.unchanged() {
					monDbg.Event("stability: %s grew during its run; will re-run when stable", c.path)
					continue
				}
				// Per-member -del (#6): only a CLEAN, RECORDED outcome
				// deletes — exit 0 (which already excludes a failed
				// history commit → 1 and nothing-parsed → 4) and delOK
				// (not a dry-run). FAILED members keep their files for
				// the retry loop; history-skipped members delete through
				// the skip arm above. Deletion is exactly this member's
				// parsed input file through the existing helpers — never
				// directory-grained, never the watched root. The seen
				// mark comes AFTER a successful delete (F4): a failed
				// deletion stays unmarked — the next poll re-discovers
				// the file, takes the history-hit path, and retries
				// using the original run result from delRetry.
				if cfg.delSrc && res.delOK {
					removed, err := deleteMonitorUnit(ctx, monDbg, cfg.historyPath, monDryRun, c, res)
					if err != nil {
						fmt.Fprintf(diag, "sfu: -monitor: del %s: %v\n", c.path, err)
						monDbg.Event("del: FAILED %s err=%v — file kept, retries next poll", c.path, err)
						delRetry[c.key] = res
						continue
					}
					if removed {
						monDbg.Event("del: removed %s", c.path)
					}
				}
				delete(delRetry, c.key)
				seen[c.key] = monSeenStamp{size: c.info.Size(), mtime: c.info.ModTime()}
			}
			// The run's counters are the batch's U/D/R even when every
			// clean member was later growth-vetoed: the data WAS ingested.
			u, d, r = res.u, res.d, res.r
		}
		displayMu.Lock()
		live.finish()
		// Item 64 (b) idle reset: the second box flips with the row
		// status, and the flip RESETS the box to the idle state on every
		// batch-terminal outcome — only the `Waiting for next ingest…`
		// line renders after the run completes, no leftover file rows.
		// The mutation rides this same displayMu hold as the row status,
		// so no render tick can ever observe a terminal row over a
		// still-listed box (the atomically-co-located shape lane B's
		// review required). A STOPPED batch keeps the item-28 accepted
		// subset through stopBatch instead (session-terminal, no idle
		// frame follows).
		live.setFiles(nil)
		cleanBatch := reason == monitorNoFailure
		if !cleanBatch {
			// sfu is per-RUN: the failure arms skip the member loop, so
			// files/u/d/r are always zero here — no salvage counts exist
			// to publish (sfl's per-unit twin is the live one). Dead
			// glass-half-full block removed 2026-11-30 (owner call on
			// the Final reviewer retro); tbl.Fail keeps the all-zero row.
			tbl.Fail(row, files, size, u, d, r, reason.render(res.linesRead))
		} else {
			tbl.Finish(row, files, size, u, d, r)
			if files > 0 { // a late history hit can leave no clean unit
				tot.publish(u, d, r)
			}
		}
		displayMu.Unlock()
		// One bell per finished run (2026-11-30 owner pick): the ring lands
		// exactly when the batch's U/D/R summary stats commit to the table —
		// NOT per unit, NOT at the per-run completion/history-skip arms (both
		// stay silent under -monitor), NOT on FAILED or zero-yield batches.
		// A pure history-skip batch renders no UDR row and stays silent.
		// Outside displayMu: Ring blocks for the wav's length; the renderer
		// must not freeze inside it.
		if cleanBatch && files > 0 && cfg.bell {
			bell.Ring()
		}
		transition()
		// Item 64 (b): the box resets to the idle state AT the flip,
		// under the same displayMu hold as the row status — there is no
		// intended post-batch names shape any more, so the 2026-12-02
		// one-tick-clear defect class ("no files at all") cannot
		// reappear: a render tick either sees the RUNNING frame with the
		// pre-list or the terminal frame with the waiting line, never a
		// names frame after the flip. start() remains the fresh-window
		// clear on every batch (it now clears an already-idle box).
		if reason != monitorNoFailure {
			// Pace the retry: a failed batch's files stay unseen, so
			// without this sleep the next poll would busy-loop the same
			// deterministic failure (sfl always sleeps between polls).
			// (#10) Arm HERE: this sleep is exactly the one the countdown
			// used to sit frozen at (0s) through.
			armSweep()
			timer := time.NewTimer(every)
			select {
			case <-ctx.Done():
				timer.Stop()
				break poll
			case <-timer.C:
			}
		}
	}

	// Ctrl+C ends the session: leave the alt screen FIRST, then the exit
	// prose and — on a TTY — ONE unbounded final snapshot stick in scrollback
	// (the per-run pattern prints its final summary after frame.close). A
	// pipe already carries every state change as its own snapshot, so it
	// gets no final duplicate. Under -silent even this prose is quiet
	// (§II.6); usage errors above keep printing regardless.
	closeDisplay()
	batches, runs, u, d, r, skipped := tot.get()
	if ctx.Err() != nil {
		monDbg.Event("monitor: interrupted")
	}
	_ = batches
	monDbg.Event("monitor: session summary runs=%d unique=%d dupes=%d rejected=%d removed=%d skipped=%d", runs, u, d, r, d+r, skipped)
	if cfg.showTable && frame.tty {
		for _, ln := range tbl.RenderStyled(monitorTableRows, 0, monitortable.DefaultStyles()) {
			fmt.Fprintln(os.Stderr, ln)
		}
	}
	diagnostics.flush(os.Stderr)
	if !cfg.silent {
		fmt.Fprintln(os.Stderr, "\ncleaning up and exiting")
	}
	// Session badge write: fires outside -silent gate, iff runs > 0 and badge is set.
	badgePath, shinyPath := "", ""
	if strings.TrimSpace(cfg.badge) != "" && runs > 0 {
		badgePath, shinyPath = writeMonitorBadge(cfg.badge, tot)
	}
	// Exit summary (#11): the session's numbers in sfu's NORMAL done shape
	// (✓ COMPLETE header + recap rows) — lipgloss strips to plain on a
	// pipe's final state — suppressed under -silent.
	if !cfg.silent {
		for _, ln := range monitorExitSummaryLines(tot, time.Since(started), termWidth(), badgePath, shinyPath, issues.used(), issues.path()) {
			fmt.Fprintln(os.Stderr, ln)
		}
	}
	reg.ExitWithCode(termctl.InterruptExitCode())
}

// renderMonitorQuitHint LEFT-aligns the muted ctrl+c hint at the frame's
// shared indent — mirroring the footer's right-aligned `sfu is open-source`
// tagline on the opposite side (2026-11-22 feedback).
func renderMonitorQuitHint() string {
	return indentSpace + mutedStyle.Render("ctrl+c to quit")
}

// monitorExitSummaryLines renders the session summary in sfu's NORMAL exit
// shape (#11): the ✓ COMPLETE done-header with the session elapsed clock
// flush right (the same renderPhaseHeader every done frame uses), then the
// standard recap rows — poll-batch runs, ingested files, skipped files, and
// the session Σ unique/dupes/removed in full letters — inside the
// done-gradient box, same as renderDoneLines. Below it, the one-shot's
// post-run tail: the bordered `N lines in library` box from the LAST clean
// run's -od state (renderODSummary's shape), and the Output footer with the
// union of every clean run's engine output paths (renderDoneOutputFooter's
// shape, `(nothing new)` when none). nil when nothing happened at all (a
// fresh watch with no activity exits quiet). lipgloss strips it to plain on
// a pipe.
func monitorExitSummaryLines(tot *monTotals, elapsed time.Duration, w int, badgePath, shinyPath string, issuesUsed bool, issuesPath string) []string {
	batches, runs, u, d, r, skipped := tot.get()
	// Quiet when nothing was ingested or skipped: an all-failed session
	// (batches > 0, runs 0, skipped 0) keeps its exit quiet — the FAILED
	// rows are already visible in the final table snapshot, and a
	// "✓ COMPLETE · 0 files ingested" summary would misread.
	if runs == 0 && skipped == 0 {
		return nil
	}
	header := renderPhaseHeader(okStyle.Render("✓"), "COMPLETE", elapsed, w)

	// Runs row: one run per poll-batch, with the ingested file count beside
	// it and history skips counted in the same muted convention ("N more
	// skipped" — skips are not part of the ingest count).
	runRow := labelStyle.Render("Runs     ") +
		countStyle.Render(formatCount(batches)) +
		mutedStyle.Render(plural.Noun(int(batches), " run", " runs")) +
		mutedStyle.Render(" · ") +
		countStyle.Render(formatCount(runs)) +
		mutedStyle.Render(plural.Noun(int(runs), " file ingested", " files ingested"))
	if skipped > 0 {
		runRow += mutedStyle.Render(" · ") +
			countStyle.Render(formatCount(skipped)) +
			mutedStyle.Render(" "+plural.Noun(int(skipped), "file", "files")+" skipped")
	}
	// Session Σ: accepted = kept + dupes (skips are not accepted lines),
	// read = accepted + rejected — the same denominators the per-run recap.
	// Removed bullets share the read-equivalent (accepted+r) like the
	// one-shot recap shares LinesRead (2026-12-01); Unique keeps accepted.
	accepted := u + d
	inner := []string{
		runRow,
		labelStyle.Render("Unique   ") +
			uniqueStyle.Render(formatCount(u)) +
			mutedStyle.Render(tuistat.ShareParen(u, accepted)) +
			" " + mutedStyle.Render(plural.Noun(int(u), "entry", "entries")),
	}
	var bullets []string
	if r > 0 {
		bullets = append(bullets,
			warnStyle.Render(formatCount(r))+
				mutedStyle.Render(tuistat.ShareParen(r, accepted+r))+
				" "+mutedStyle.Render("rejected"))
	}
	if d > 0 {
		bullets = append(bullets,
			countStyle.Render(formatCount(d))+
				mutedStyle.Render(tuistat.ShareParen(d, accepted+r))+
				" "+mutedStyle.Render("duplicates"))
	}
	inner = append(inner, renderRemovedRows(bullets, boxInnerWidth(w))...)

	box := gradientBox(inner, contentWidth(w), doneStart, doneEnd)
	out := []string{"", header, ""}
	out = append(out, strings.Split(indentBlock(box, leftPad), "\n")...)
	if batches == 0 {
		return out
	}
	// Library box (#10): the last clean run's -od library state, the
	// renderODSummary shape — the box only ever renders on a run that had
	// -od archives, mirroring that helper's nil conditions.
	if libTotal, libOD := tot.library(); libOD {
		libInner := []string{
			uniqueStyle.Render(formatCount(libTotal)),
			mutedStyle.Render("lines in library"),
		}
		libBox := gradientBox(libInner, contentWidth(w), gradStart, gradEnd)
		out = append(out, "", "")
		out = append(out, strings.Split(indentBlock(libBox, leftPad), "\n")...)
	}
	// Output footer (#11): the union of every clean run's committed output
	// paths, the renderDoneOutputFooter shape — `(nothing new)` when none.
	out = append(out, renderMonitorOutputFooter(tot.outputPaths())...)
	// Issues footer (sfl parity, 2026-11-30 owner): the tailable live
	// issues file's path, muted, when the session wrote diagnostics to it
	// and the stream survived. A dead stream drops the row (the creation
	// failure already printed one plain disabled line).
	if issuesUsed && issuesPath != "" {
		out = append(out, renderDonePathFooter("Issues", []string{issuesPath}, outputFooterLabelStyle, mutedStyle)...)
	}
	if badgePath != "" {
		out = append(out, renderDoneBadgeFooter([]string{badgePath}, ramStyle, mutedStyle)...)
	}
	if shinyPath != "" {
		pct := 0.0
		if accepted > 0 {
			pct = float64(u) / float64(accepted) * 100
		}
		out = append(out, tuishiny.Box(pct, shinyPath, w)...)
	}
	return out
}

// renderMonitorOutputFooter is the one-shot Output footer's lean shape for the
// session summary via renderDonePathFooter, with `(nothing new)` when the
// clean runs committed nothing.
func renderMonitorOutputFooter(paths []string) []string {
	const label = "Output"
	if len(paths) == 0 {
		return renderDonePathFooter(label, []string{"(nothing new)"}, outputFooterLabelStyle, mutedStyle)
	}
	return renderDonePathFooter(label, paths, outputFooterLabelStyle, mutedStyle)
}

// memberHistoryCandidates narrows a coalesced batch run's history candidates
// to the ones covering this member, REDUCED to that member: the run
// fingerprints one candidate per unit over ALL its members (and a parked
// -del retry result carries the whole batch), so the unfiltered set would
// stage-delete every sibling during this member's turn — bypassing each
// one's growth veto. The reduce keeps the candidate valid for staged
// deletion (ValidateAt requires Paths and Snapshots to stay index-aligned),
// and survives a future multi-path candidate shape (sfu monitor units are
// single-path today). Byte-equal members stay two distinct candidates with
// equal identities — each member deletes exactly its own file. nil = none
// covers the member, so the caller's fallback arm (DeleteParsedInputs of
// the member's own path) applies.
func memberHistoryCandidates(cands []history.Candidate, c monCandidate) []history.Candidate {
	if len(cands) == 0 {
		return nil
	}
	var out []history.Candidate
	for _, cand := range cands {
		for i, p := range cand.Paths {
			if monitorPathKey(p) != c.key {
				continue
			}
			reduced := cand
			reduced.Paths = []string{p}
			if i < len(cand.Snapshots) {
				reduced.Snapshots = cand.Snapshots[i : i+1]
			}
			out = append(out, reduced)
			break
		}
	}
	return out
}

// deleteMonitorUnit removes exactly one clean, recorded monitor unit's
// parsed input file. It reuses the one-shot helpers: the history arm goes
// through eligibleDeleteCandidates + DeleteStaged (outputs protected from
// deletion), the non-history arm through DeleteParsedInputs. The gate lives
// in the loop: this only runs on a clean, recorded outcome — including a
// failed -del retry on the history-hit path, which carries the recorded
// run's candidates (2026-11-22 review F4). Under coalescing the run's
// candidates cover the whole batch, so they are narrowed to this member
// first (memberHistoryCandidates).
//
// The returned removed flag is false ONLY when the processed-OK gate refused
// the delete: the file is completed per history but its entry lacks the
// successful-run bit (pre-upgrade row), so it is seen-only, never deletable.
// The caller then marks it seen and keeps it — no retry loop. A returned
// error is a real deletion failure: the file stays unmarked and retries.
func deleteMonitorUnit(ctx context.Context, dbg *ulpengine.DebugLog, historyPath string, dryRun bool, c monCandidate, res runResult) (bool, error) {
	// -del stays .txt-scoped: a shared .zst candidate is never deleted
	// after ingest (it stays for its owner; later polls skip it).
	if isZstCandidatePath(c.path) {
		dbg.Event("del: %s kept (shared .zst input is never deleted)", c.path)
		return false, nil
	}
	if cands := memberHistoryCandidates(res.historyCandidates, c); len(cands) > 0 {
		// rec 1 fail-safe gate (2026-11-30 owner): the skip-check's
		// per-poll store is long closed by this point, so the store is
		// reopened here and the candidates narrowed to processed-OK
		// entries only. A store that will not open refuses the delete —
		// the file is kept and the caller leaves it unmarked.
		authorized := []history.Candidate(nil)
		if store, err := openSFUHistory(historyPath, dryRun); err == nil && store != nil {
			authorized = processedOKAuthorized(store, cands)
			_ = store.Close()
		}
		if len(authorized) == 0 {
			dbg.Event("del: %s refused (history entry lacks processed-OK bit) — file kept", c.path)
			return false, nil
		}
		eligible, roots, err := eligibleDeleteCandidates(authorized, res.outputs)
		if err != nil {
			return false, err
		}
		_, err = history.DeleteStaged(ctx, roots, eligible, afterHistoryDeleteStage)
		return err == nil, err
	}
	// History-off arm: re-prove the approval-time instance identity at the
	// delete site (DeleteParsedInputs re-checks immediately before
	// os.Remove) so a same-size/same-mtime replacement is kept, never
	// deleted. History-on revalidation (ValidateAt) lives in the staged
	// path above — the two guards do not overlap.
	abs, err := filepath.Abs(c.path)
	if err != nil {
		return false, err
	}
	approve := map[string]ulpengine.FileInstance{}
	if c.instOK {
		approve[filepath.Clean(abs)] = c.inst
	}
	_, err = ulpengine.DeleteParsedInputs([]string{c.path}, res.outputs, approve)
	return true, err
}
