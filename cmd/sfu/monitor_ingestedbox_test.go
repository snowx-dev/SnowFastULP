package main

// Pins for the -monitor second bordered box ("Ingesting"/"Ingested" — the
// current poll-batch's files, one coalesced run per batch): a fixed-size
// box that titles Ingesting while the batch runs and Ingested otherwise
// (item 22, 2026-12-02 owner ruling), renders empty when nothing is
// listed, lists the batch most-recent last, crops to the END with a muted
// `+ N more` past five files, and never changes height. Names enter at
// batch LAUNCH (the pre-list, live.start + setFiles(pre)) and are
// REPLACED at the completion flip with the actually-ingested subset —
// emptied on a FAILED batch; a STOPPED batch keeps the interrupted run's
// accepted-member subset (empty when nothing was accepted, 2026-12-03
// owner ruling item 28 — a run that kept nothing must not end advertised).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

func ingestPlain(lines []string) []string {
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = ansi.Strip(ln)
	}
	return out
}

// TestMonitorIngestedBodyEmptyAndFixedSize: the box body is always the
// title plus five slots, blank slots when nothing is in the batch. The
// running bool keys the muted title (item 22): Ingesting while a batch
// runs, Ingested otherwise — both in the muted style, height fixed in
// both states.
func TestMonitorIngestedBodyEmptyAndFixedSize(t *testing.T) {
	for _, n := range []int{0, 1, 3, 5, 6, 12} {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("dump%02d.txt", i)
		}
		body := monitorIngestedBody(names, false, 66)
		if len(body) != monitorIngestedSlots+1 {
			t.Fatalf("%d files: body height %d, want fixed %d", n, len(body), monitorIngestedSlots+1)
		}
		if body := monitorIngestedBody(names, true, 66); len(body) != monitorIngestedSlots+1 {
			t.Fatalf("%d files running: body height %d, want fixed %d", n, len(body), monitorIngestedSlots+1)
		}
	}
	empty := ingestPlain(monitorIngestedBody(nil, false, 66))
	if got := strings.TrimSpace(empty[0]); got != "Ingested" {
		t.Fatalf("idle box title = %q, want Ingested", got)
	}
	for i, ln := range empty[1:] {
		if strings.TrimSpace(ln) != "" {
			t.Fatalf("empty box slot %d must be blank (no placeholder), got %q", i+1, ln)
		}
	}
	running := ingestPlain(monitorIngestedBody(nil, true, 66))
	if got := strings.TrimSpace(running[0]); got != "Ingesting" {
		t.Fatalf("running box title = %q, want Ingesting", got)
	}
	for i, ln := range running[1:] {
		if strings.TrimSpace(ln) != "" {
			t.Fatalf("running empty box slot %d must be blank, got %q", i+1, ln)
		}
	}
	// Muted in BOTH states: the raw title line is exactly mutedStyle's
	// render of the word, nothing more.
	if raw := monitorIngestedBody(nil, true, 66)[0]; raw != mutedStyle.Render("Ingesting") {
		t.Fatalf("the running title must stay muted, got %q", raw)
	}
	if raw := monitorIngestedBody(nil, false, 66)[0]; raw != mutedStyle.Render("Ingested") {
		t.Fatalf("the idle title must stay muted, got %q", raw)
	}
}

// TestMonitorIngestedBodyCropPrefersEnd: the crop keeps the END — item 64
// (c) re-aim: at a NARROW body the single-column shape survives byte-exact
// (five files or fewer all show; more keep the END four plus a muted
// `+ N more` with the exact cropped count); at a WIDE body the two-column
// layout packs all names up to 2*(slots-1) and crops the END eight past it.
// RED shape: the wide arms fail at base (base's single column showed the
// END four + `+ 3 more` at 7 files wide).
func TestMonitorIngestedBodyCropPrefersEnd(t *testing.T) {
	// Narrow arm (body < 26): today's single-column bytes, unchanged.
	names := []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"}
	got := ingestPlain(monitorIngestedBody(names, false, 20))
	want := []string{"Ingested", "a.txt", "b.txt", "c.txt", "d.txt", "e.txt"}
	for i, w := range want {
		if strings.TrimSpace(got[i]) != w {
			t.Fatalf("five files narrow: line %d = %q, want %q", i, got[i], w)
		}
	}
	if strings.Contains(strings.Join(got, "\n"), "more") {
		t.Fatalf("five files narrow must show all, no more line: %v", got)
	}
	names = append(names, "f.txt", "g.txt")
	got = ingestPlain(monitorIngestedBody(names, false, 20))
	joined := strings.Join(got, "\n")
	for _, w := range []string{"d.txt", "e.txt", "f.txt", "g.txt", "+ 3 more"} {
		if !strings.Contains(joined, w) {
			t.Fatalf("seven files narrow must keep the end and `+ 3 more`: %v", got)
		}
	}
	for _, gone := range []string{"a.txt", "b.txt", "c.txt"} {
		if strings.Contains(joined, gone) {
			t.Fatalf("seven files narrow must crop the OLDEST, but %q is shown: %v", gone, got)
		}
	}
	// Wide arm (body >= 26), five files: row-major pairs, left cell first —
	// all five shown two-column, no more line.
	names = []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"}
	got = ingestPlain(monitorIngestedBody(names, false, 66))
	if !strings.Contains(got[1], "a.txt") || !strings.Contains(got[1], "b.txt") {
		t.Fatalf("five files wide: slot row 1 must pair a.txt and b.txt (row-major, left first):\n%s", strings.Join(got, "\n"))
	}
	if !strings.Contains(got[2], "c.txt") || !strings.Contains(got[2], "d.txt") {
		t.Fatalf("five files wide: slot row 2 must pair c.txt and d.txt:\n%s", strings.Join(got, "\n"))
	}
	if !strings.Contains(got[3], "e.txt") || strings.Contains(got[3], "more") {
		t.Fatalf("five files wide: slot row 3 must carry the odd fifth alone:\n%s", strings.Join(got, "\n"))
	}
	if strings.Contains(strings.Join(got, "\n"), "more") {
		t.Fatalf("five files wide must show all, no more line: %v", got)
	}
	// Wide arm, seven files: all seven shown (two pairs + the odd seventh
	// left, blank right), no more line.
	names = append(names, "f.txt", "g.txt")
	got = ingestPlain(monitorIngestedBody(names, false, 66))
	joined = strings.Join(got, "\n")
	for _, w := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt", "f.txt", "g.txt"} {
		if !strings.Contains(joined, w) {
			t.Fatalf("seven files wide must show all seven (capacity 8), missing %q:\n%s", w, joined)
		}
	}
	if strings.Contains(joined, "more") {
		t.Fatalf("seven files wide must NOT crop (capacity 8): %v", got)
	}
	// Wide arm, nine files: the END eight stay and the fifth slot is the
	// muted `+ 1 more` (the more-row consumes one slot row, mirroring
	// today's fifth-slot semantics).
	names = append(names, "h.txt", "i.txt")
	got = ingestPlain(monitorIngestedBody(names, false, 66))
	joined = strings.Join(got, "\n")
	for _, gone := range []string{"a.txt"} {
		if strings.Contains(joined, gone) {
			t.Fatalf("nine files wide must crop the OLDEST, but %q is shown:\n%s", gone, joined)
		}
	}
	for _, w := range []string{"b.txt", "c.txt", "d.txt", "i.txt", "+ 1 more"} {
		if !strings.Contains(joined, w) {
			t.Fatalf("nine files wide must keep the END eight + `+ 1 more`, missing %q:\n%s", w, joined)
		}
	}
}

// TestMonitorLiveRowIngestedFiles: names enter at batch LAUNCH (item 22:
// start() + setFiles(pre) publishes the batch's staged members under the
// Ingesting title), the snapshot is a copy, and finishing a batch does
// NOT clear by itself — the completion flip performs the item 64 (b)
// idle reset with setFiles(nil): after every batch-terminal outcome the
// box holds NO file rows (the names belong to the run in progress, the
// waiting line returns on the first post-flip frame). The item-28
// STOPPED keep still REPLACES the list through the stop arm's own
// setFiles(kept); a new batch's start() remains the fresh-window clear.
func TestMonitorLiveRowIngestedFiles(t *testing.T) {
	live := &liveRow{}
	live.start(0, &tuiEngine{})
	live.setFiles([]string{"a.txt", "b.txt"})
	got := live.filesSnapshot()
	if len(got) != 2 || got[0] != "a.txt" || got[1] != "b.txt" {
		t.Fatalf("files = %v, want [a.txt b.txt]", got)
	}
	snap := live.filesSnapshot()
	snap[0] = "mutated.txt"
	if again := live.filesSnapshot(); again[0] != "a.txt" {
		t.Fatalf("filesSnapshot() must return a copy, got %v", again)
	}
	live.finish()
	if got := live.filesSnapshot(); len(got) != 2 {
		t.Fatalf("finish() must NOT clear the box (the DONE frame carries the files), got %v", got)
	}
	live.setFiles(nil)
	if got := live.filesSnapshot(); len(got) != 0 {
		t.Fatalf("setFiles(nil) must clear the box, got %v", got)
	}
	live.setFiles([]string{"c.txt"})
	live.start(1, &tuiEngine{})
	if got := live.filesSnapshot(); len(got) != 0 {
		t.Fatalf("a new batch must clear the box, got %v", got)
	}
	// Launch-time pre-list (item 22): start + setFiles(pre) names the
	// batch's staged members while the run is in flight, and finish()
	// keeps the pre-list until the flip replaces it.
	live.start(2, &tuiEngine{})
	live.setFiles([]string{"p1.txt", "p2.txt", "p3.txt"})
	if !live.running() {
		t.Fatal("a started batch must report running (the Ingesting title keys on it)")
	}
	live.finish()
	if got := live.filesSnapshot(); len(got) != 3 || got[2] != "p3.txt" {
		t.Fatalf("finish() must keep the launch-time pre-list, got %v", got)
	}
	// Item 64 (b): the completion flip RESETS the box to idle — the flip's
	// setFiles(nil) empties the pre-list; no frame ever shows a terminal
	// row over a still-listed box (the reset rides the flip's displayMu
	// hold; the item-28 STOPPED keep is the stop arm's own setFiles(kept)).
	live.setFiles(nil)
	if got := live.filesSnapshot(); len(got) != 0 {
		t.Fatalf("the flip's idle reset must empty the box, got %v", got)
	}
}

// TestMonitorLiveRowStoppedKeepsIngested: the signaled arm's stop shape
// (2026-12-03 owner ruling, item 28): a STOPPED batch REPLACES the box with
// the interrupted run's actually-ingested list — empty when the run kept
// nothing (zero-kept STOPPED ends empty; the 2026-12-02 rule for a run that
// never committed). The loop's stopBatch shape is tbl.Stop + live.finish,
// then setFiles(kept): the closure lives inside runMonitorSession, so the
// pin locks the unit-level contract the signaled arm must keep (the loop
// wiring is RED-pinned by TestMonitorIngestedBoxPTYStoppedKeepsIngested,
// which failed at 83269bd where the arm cleared unconditionally).
func TestMonitorLiveRowStoppedKeepsIngested(t *testing.T) {
	live := &liveRow{}
	live.start(0, &tuiEngine{})
	live.setFiles([]string{"pre1.txt", "pre2.txt", "pre3.txt"})
	if !live.running() {
		t.Fatal("a started batch must report running")
	}
	live.finish() // the STOPPED row flip
	// Keep arm: the interrupted run had already ingested mid1/mid2 — the
	// actually-ingested subset replaces the pre-list, it does not clear
	// (2026-12-03 owner ruling: keep names if files were ingested).
	live.setFiles([]string{"mid1.txt", "mid2.txt"})
	if got := live.filesSnapshot(); len(got) != 2 || got[0] != "mid1.txt" || got[1] != "mid2.txt" {
		t.Fatalf("a STOPPED batch that ingested files must keep them, got %v", got)
	}
	// Zero-kept arm: an empty actually-ingested list still clears — a run
	// that kept nothing must not end advertised (2026-12-02 owner ruling).
	live.setFiles(nil)
	if got := live.filesSnapshot(); len(got) != 0 {
		t.Fatalf("a zero-kept STOPPED batch must clear the box, got %v", got)
	}
}

// TestMonitorInterruptedKeptExcludesUnaccepted: interruptedKept filters the
// pre-list by the engine's per-source accepted evidence — a member whose
// evidence entry is ABSENT (never reached a parse loop by signal time)
// drops out. The pty pin cannot catch the over-keep class: by its signal
// time all five members carry accepted evidence, so the accepted subset and
// the whole pre-list coincide on that fixture. The evidence here is
// produced by a REAL micro run (one accepted line through Resolve+Run — the
// same evidence path the engine ticks during parse), so the pin locks both
// interruptedKept's filter/key spelling and SourceAccepted's absent-is-not-
// accepted clause the STOPPED arm reads. RED proof: with the filter removed
// (interruptedKept returning the whole pre-list) this pin fails on the
// absent member, while the pty pin keeps passing.
func TestMonitorInterruptedKeptExcludesUnaccepted(t *testing.T) {
	dir := t.TempDir()
	acc := filepath.Join(dir, "acc.txt")
	if err := os.WriteFile(acc, []byte("https://site-a.example:alpha:secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	never := filepath.Join(dir, "never.txt") // staged, never parsed — no evidence entry
	r, err := ulpengine.Resolve(ulpengine.Config{
		Inputs:       []string{acc},
		Output:       filepath.Join(dir, "out.txt"),
		TempDir:      filepath.Join(dir, "tmp"),
		Workers:      1,
		DedupWorkers: 1,
		Buckets:      4,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := &ulpengine.Metrics{}
	if err := ulpengine.Run(context.Background(), r, m); err != nil {
		t.Fatalf("micro run: %v", err)
	}
	// Precondition: the micro run really produced accepted evidence for its
	// input under interruptedKept's key spelling (lexical Abs+Clean) —
	// otherwise a fixture-grammar failure would surface as a confusing
	// empty kept-list below.
	if !m.SourceAccepted(filepath.Clean(acc)) {
		t.Fatal("precondition: the micro run must accept its input line (per-source evidence missing)")
	}
	var eng tuiEngine
	eng.setEngine(m, r)
	kept := interruptedKept([]monCandidate{{path: acc}, {path: never}}, &eng)
	if len(kept) != 1 || kept[0] != "acc.txt" {
		t.Fatalf("kept must be exactly the accepted member, got %v (the absent member must be excluded)", kept)
	}
	// Pre-engine signal arm: no metrics pointer — nothing is kept (the
	// mid-batch pre-engine signaled sites read kept nil → old clear).
	if got := interruptedKept([]monCandidate{{path: acc}}, &tuiEngine{}); got != nil {
		t.Fatalf("nil metrics must keep nothing, got %v", got)
	}
}

// TestMonitorFrameIngestedBox: the live frame renders the Ingested box
// above the table box, showing the crop; its height is fixed whether the
// batch has zero or six files.
func TestMonitorFrameIngestedBox(t *testing.T) {
	// The box renders on a terminal that affords the old table floor after
	// the reservation; the 24-row default omits it (omit-don't-clip).
	oldH := monTermHeight
	monTermHeight = func() int { return 40 }
	t.Cleanup(func() { monTermHeight = oldH })
	tbl := monitortable.New()
	i := tbl.Start(1, 512)
	tbl.Finish(i, 1, 512, 3, 1, 2)

	names := []string{"aa.txt", "bb.txt", "cc.txt", "dd.txt", "ee.txt", "ff.txt"}
	lines := ingestPlain(monitorFrameLines(termWidth(), tbl, time.Now(), time.Now().Add(30*time.Second), &monTotals{}, false, true, names))
	title := -1
	for idx, ln := range lines {
		if strings.TrimSpace(strings.Trim(strings.TrimSpace(ln), "│ ")) == "Ingested" {
			title = idx
		}
	}
	if title < 0 {
		t.Fatalf("frame missing the Ingested box:\n%s", strings.Join(lines, "\n"))
	}
	joined := strings.Join(lines, "\n")
	// Item 64 (c) re-aim: six files at the default width pack two-column —
	// ALL six show (capacity 8), no more line (RED at base: base's single
	// column showed the END four + `+ 2 more`).
	for _, want := range []string{"aa.txt", "bb.txt", "cc.txt", "dd.txt", "ee.txt", "ff.txt"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("frame missing %q in the ingested box:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "more") {
		t.Fatalf("six files wide must show all (capacity 8), no more line:\n%s", joined)
	}
	// The pair shape: aa.txt and bb.txt share the first slot row.
	pair := false
	for _, ln := range lines {
		if strings.Contains(ln, "aa.txt") && strings.Contains(ln, "bb.txt") {
			pair = true
		}
	}
	if !pair {
		t.Fatalf("six files wide must pair aa.txt and bb.txt on one row:\n%s", joined)
	}
	if hint := strings.Index(joined, "ctrl+c to quit"); hint < title {
		t.Fatalf("the ingested box must sit above the footer:\n%s", joined)
	}
	done := -1
	for idx, ln := range lines {
		if strings.Contains(ln, "DONE") {
			done = idx
		}
	}
	if done < 0 || done < title {
		t.Fatalf("the ingested box must render ABOVE the table box (Ingested@%d, DONE@%d)", title, done)
	}
	// Fixed size: an empty box renders the same frame height.
	empty := monitorFrameLines(termWidth(), tbl, time.Now(), time.Now().Add(30*time.Second), &monTotals{}, false, true, nil)
	if len(empty) != len(lines) {
		t.Fatalf("frame height changed with content: empty=%d named=%d", len(empty), len(lines))
	}
	// Running variant (item 22, 2026-12-02 owner ruling): a frame whose
	// batch is running titles the box `Ingesting` above the RUNNING row —
	// the same names the flip's Ingested frame carries.
	tblRun := monitortable.New()
	tblRun.Start(1, 512) // RUNNING row, never finished
	runLines := ingestPlain(monitorFrameLines(termWidth(), tblRun, time.Now(), time.Now().Add(30*time.Second), &monTotals{}, true, true, names))
	runJoined := strings.Join(runLines, "\n")
	if !strings.Contains(runJoined, "RUNNING") {
		t.Fatalf("the running variant must render a RUNNING row:\n%s", runJoined)
	}
	if !strings.Contains(runJoined, "Ingesting") {
		t.Fatalf("a running frame must title the box Ingesting:\n%s", runJoined)
	}
	if strings.Contains(runJoined, "Ingested") {
		t.Fatalf("a running frame must not title the box Ingested:\n%s", runJoined)
	}
}

// TestMonitorIngestedBoxOmittedWhenTerminalCannotAfford: on a terminal too
// short to keep the old table floor after the reservation the box is
// omitted (omit-don't-clip, the issues-block rule) and the frame returns to
// its pre-box shape.
func TestMonitorIngestedBoxOmittedWhenTerminalCannotAfford(t *testing.T) {
	oldH := monTermHeight
	monTermHeight = func() int { return 24 }
	t.Cleanup(func() { monTermHeight = oldH })
	tbl := monitortable.New()
	i := tbl.Start(1, 512)
	tbl.Finish(i, 1, 512, 3, 1, 2)
	lines := ingestPlain(monitorFrameLines(termWidth(), tbl, time.Now(), time.Now().Add(30*time.Second), &monTotals{}, false, true, []string{"a.txt", "b.txt"}))
	if strings.Contains(strings.Join(lines, "\n"), "Ingested") {
		t.Fatalf("a 24-row terminal must omit the box, not clip the footer:\n%s", strings.Join(lines, "\n"))
	}
	if hint := lines[len(lines)-1]; !strings.Contains(hint, "ctrl+c to quit") {
		t.Fatalf("last frame row is not the ctrl+c hint (clipped?):\n%s", strings.Join(lines, "\n"))
	}
}
