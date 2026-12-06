package main

// Pins for the -monitor second bordered box ("Ingesting"/"Ingested" — the
// current poll-batch's ingested files): a fixed-size box that titles
// Ingesting while the batch runs and Ingested otherwise (item 22,
// 2026-12-02 owner ruling), renders empty when nothing is listed, appends
// in launch order most-recent-last (a name enters at its unit's LAUNCH),
// crops to the END with a muted `+ N more` past five files, and never
// changes height. The pty e2e renders the real frame; the unit pins run
// without.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
)

func ingestedPlain(lines []string) []string {
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = ansi.Strip(ln)
	}
	return out
}

// TestMonitorIngestedBodyEmptyAndFixedSize: the box body is always the
// title plus five slots, blank slots when nothing was ingested — no
// placeholder text. The running bool keys the muted title (item 22):
// Ingesting while a batch runs, Ingested otherwise — both muted, height
// fixed in both states.
func TestMonitorIngestedBodyEmptyAndFixedSize(t *testing.T) {
	for _, n := range []int{0, 1, 3, 5, 6, 12} {
		names := make([]string, n)
		for i := range names {
			names[i] = fmt.Sprintf("file%02d.zip", i)
		}
		body := monitorIngestedBody(names, false, 66)
		if len(body) != monitorIngestedSlots+1 {
			t.Fatalf("%d files: body height %d, want fixed %d", n, len(body), monitorIngestedSlots+1)
		}
		if body := monitorIngestedBody(names, true, 66); len(body) != monitorIngestedSlots+1 {
			t.Fatalf("%d files running: body height %d, want fixed %d", n, len(body), monitorIngestedSlots+1)
		}
	}
	empty := ingestedPlain(monitorIngestedBody(nil, false, 66))
	if got := strings.TrimSpace(empty[0]); got != "Ingested" {
		t.Fatalf("idle box title = %q, want Ingested", got)
	}
	for i, ln := range empty[1:] {
		if strings.TrimSpace(ln) != "" {
			t.Fatalf("empty box slot %d must be blank (no placeholder), got %q", i+1, ln)
		}
	}
	running := ingestedPlain(monitorIngestedBody(nil, true, 66))
	if got := strings.TrimSpace(running[0]); got != "Ingesting" {
		t.Fatalf("running box title = %q, want Ingesting", got)
	}
	for i, ln := range running[1:] {
		if strings.TrimSpace(ln) != "" {
			t.Fatalf("running empty box slot %d must be blank, got %q", i+1, ln)
		}
	}
	// Muted in BOTH states: the raw title line is exactly sflMutedStyle's
	// render of the word, nothing more.
	if raw := monitorIngestedBody(nil, true, 66)[0]; raw != sflMutedStyle.Render("Ingesting") {
		t.Fatalf("the running title must stay muted, got %q", raw)
	}
	if raw := monitorIngestedBody(nil, false, 66)[0]; raw != sflMutedStyle.Render("Ingested") {
		t.Fatalf("the idle title must stay muted, got %q", raw)
	}
}

// TestMonitorIngestedBodyCropPrefersEnd: five files or fewer all show; more
// keep the END four plus a muted `+ N more` with the exact cropped count.
func TestMonitorIngestedBodyCropPrefersEnd(t *testing.T) {
	// Item 64 (c) re-aim: narrow body = the landed single-column bytes;
	// wide body = the two-column pack (all names up to capacity 8, END
	// crop past it with `+ N more` in the fifth slot).
	names := []string{"a.zip", "b.zip", "c.zip", "d.zip", "e.zip"}
	got := ingestedPlain(monitorIngestedBody(names, false, 20))
	want := []string{"Ingested", "a.zip", "b.zip", "c.zip", "d.zip", "e.zip"}
	for i, w := range want {
		if strings.TrimSpace(got[i]) != w {
			t.Fatalf("five files narrow: line %d = %q, want %q", i, got[i], w)
		}
	}
	if strings.Contains(strings.Join(got, "\n"), "more") {
		t.Fatalf("five files narrow must show all, no more line: %v", got)
	}
	names = append(names, "f.zip", "g.zip")
	got = ingestedPlain(monitorIngestedBody(names, false, 20))
	joined := strings.Join(got, "\n")
	for _, w := range []string{"d.zip", "e.zip", "f.zip", "g.zip", "+ 3 more"} {
		if !strings.Contains(joined, w) {
			t.Fatalf("seven files narrow must keep the end and `+ 3 more`: %v", got)
		}
	}
	for _, gone := range []string{"a.zip", "b.zip", "c.zip"} {
		if strings.Contains(joined, gone) {
			t.Fatalf("seven files narrow must crop the OLDEST, but %q is shown: %v", gone, got)
		}
	}
	// Wide arm (body >= 26): five files, row-major pairs left first.
	got = ingestedPlain(monitorIngestedBody(names[:5], false, 66))
	if !strings.Contains(got[1], "a.zip") || !strings.Contains(got[1], "b.zip") {
		t.Fatalf("five files wide: slot row 1 must pair a.zip and b.zip:\n%s", strings.Join(got, "\n"))
	}
	if !strings.Contains(got[2], "c.zip") || !strings.Contains(got[2], "d.zip") {
		t.Fatalf("five files wide: slot row 2 must pair c.zip and d.zip:\n%s", strings.Join(got, "\n"))
	}
	if !strings.Contains(got[3], "e.zip") || strings.Contains(got[3], "more") {
		t.Fatalf("five files wide: slot row 3 must carry the odd fifth alone:\n%s", strings.Join(got, "\n"))
	}
	if strings.Contains(strings.Join(got, "\n"), "more") {
		t.Fatalf("five files wide must show all, no more line: %v", got)
	}
	// Wide arm, seven files: all seven shown (capacity 8), no more line.
	got = ingestedPlain(monitorIngestedBody(names, false, 66))
	joined = strings.Join(got, "\n")
	for _, w := range []string{"a.zip", "b.zip", "c.zip", "d.zip", "e.zip", "f.zip", "g.zip"} {
		if !strings.Contains(joined, w) {
			t.Fatalf("seven files wide must show all seven, missing %q:\n%s", w, joined)
		}
	}
	if strings.Contains(joined, "more") {
		t.Fatalf("seven files wide must NOT crop (capacity 8): %v", got)
	}
	// Wide arm, nine files: the END eight stay + `+ 1 more`.
	names = append(names, "h.zip", "i.zip")
	got = ingestedPlain(monitorIngestedBody(names, false, 66))
	joined = strings.Join(got, "\n")
	if strings.Contains(joined, "a.zip") {
		t.Fatalf("nine files wide must crop the OLDEST, but a.zip is shown:\n%s", joined)
	}
	for _, w := range []string{"b.zip", "c.zip", "d.zip", "i.zip", "+ 1 more"} {
		if !strings.Contains(joined, w) {
			t.Fatalf("nine files wide must keep the END eight + `+ 1 more`, missing %q:\n%s", w, joined)
		}
	}
}

// TestMonitorBatchIngestedResetAndOrder: names append in LAUNCH order
// (item 22: each unit's run start adds its basename); the snapshot is a
// copy; removeIngested trims the first matching name (every arm that ends
// a launched unit without ingestion calls it); a new batch's begin clears
// the box, the idle reset begin(-1, 0) keeps it — the box persists across
// the idle polls (2026-12-02 fold, sfl twin of sfu 3ef9e5a: no immediate
// post-batch clear; begin(-1, 0) still resets the ticker feed) — and
// clearIngested empties it for a FAILED batch that kept nothing.
func TestMonitorBatchIngestedResetAndOrder(t *testing.T) {
	var b monitorBatch
	b.begin(1, 2)
	b.addIngested("a.zip")
	b.addIngested("b.zip")
	got := b.ingested()
	if len(got) != 2 || got[0] != "a.zip" || got[1] != "b.zip" {
		t.Fatalf("ingested order = %v, want [a.zip b.zip]", got)
	}
	snap := b.ingested()
	snap[0] = "mutated.zip"
	if again := b.ingested(); again[0] != "a.zip" {
		t.Fatalf("ingested() must return a copy, got %v", again)
	}
	// removeIngested trims the FIRST matching name (item 22): an arm that
	// ends a launched unit without ingestion calls it, so the box never
	// advertises a unit the run did not keep.
	b.removeIngested("a.zip")
	if got := b.ingested(); len(got) != 1 || got[0] != "b.zip" {
		t.Fatalf("removeIngested must trim the matching name, got %v", got)
	}
	b.removeIngested("missing.zip")
	if got := b.ingested(); len(got) != 1 || got[0] != "b.zip" {
		t.Fatalf("removeIngested of an absent name must be a no-op, got %v", got)
	}
	b.begin(2, 1)
	if got := b.ingested(); len(got) != 0 {
		t.Fatalf("a new batch must clear the box, got %v", got)
	}
	b.addIngested("c.zip")
	if got := b.ingested(); len(got) != 1 || got[0] != "c.zip" {
		t.Fatalf("after reset = %v, want [c.zip]", got)
	}
	// The idle reset keeps the box (2026-12-02 fold): the list persists
	// through the idle polls until the NEXT batch's begin(row, files)
	// clears it — the old immediate clear erased the names after one
	// frame. The ticker feed resets either way.
	b.begin(-1, 0)
	if got := b.ingested(); len(got) != 1 || got[0] != "c.zip" {
		t.Fatalf("the idle reset must keep the box, got %v", got)
	}
	if row, pct, step := b.tick(); row != -1 || pct != 0 || step != "" {
		t.Fatalf("idle reset must still clear the ticker feed: row=%d pct=%v step=%q", row, pct, step)
	}
	b.begin(3, 1)
	if got := b.ingested(); len(got) != 0 {
		t.Fatalf("the next batch's begin must clear the box, got %v", got)
	}
	// clearIngested empties the box for the FAILED flip (filesDone == 0):
	// FAILED must not end titled Ingested over files it did not keep.
	b.addIngested("late.zip")
	b.clearIngested()
	if got := b.ingested(); len(got) != 0 {
		t.Fatalf("clearIngested must empty the box, got %v", got)
	}
}

// TestMonitorBatchIngestingTitleAndFailedClear: the title keys on the
// batch's running state (item 22) — Ingesting while row >= 0 over the
// launch-time names, Ingested after the idle reset; a zero-yield FAILED
// batch's clearIngested + begin(-1, 0) ends with an EMPTY box titled
// Ingested (a run that kept nothing must not end advertised).
func TestMonitorBatchIngestingTitleAndFailedClear(t *testing.T) {
	var b monitorBatch
	b.begin(1, 1)
	b.addIngested("corrupt.zip")
	body := ingestedPlain(monitorIngestedBody(b.ingested(), b.running(), boxInner(80)))
	if got := strings.TrimSpace(body[0]); got != "Ingesting" {
		t.Fatalf("a running batch must title the box Ingesting, got %q", got)
	}
	if !strings.Contains(strings.Join(body, "\n"), "corrupt.zip") {
		t.Fatalf("the launch-time name must show while the unit runs: %v", body)
	}
	// Zero-yield FAILED flip: filesDone == 0 clears the box, the idle
	// reset ends the batch — the FAILED row's frame titles Ingested over
	// an empty box.
	b.clearIngested()
	b.begin(-1, 0)
	body = ingestedPlain(monitorIngestedBody(b.ingested(), b.running(), boxInner(80)))
	if got := strings.TrimSpace(body[0]); got != "Ingested" {
		t.Fatalf("the flip must title the box Ingested, got %q", got)
	}
	for i, ln := range body[1:] {
		if strings.TrimSpace(ln) != "" {
			t.Fatalf("FAILED flip slot %d must be empty, got %q", i+1, ln)
		}
	}
}

// TestMonitorFrameIngestedBox: the live frame renders the Ingested box
// above the table box, showing the crop; its height is fixed whether the
// batch has zero or six files.
func TestMonitorFrameIngestedBox(t *testing.T) {
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(old) })
	// The box renders on a terminal that affords the old table floor after
	// the reservation; the 24-row default omits it (omit-don't-clip).
	oldH := monitorTermHeight
	monitorTermHeight = func() int { return 40 }
	t.Cleanup(func() { monitorTermHeight = oldH })
	tbl := monitortable.New()
	i := tbl.Start(1, 512)
	tbl.Finish(i, 1, 512, 3, 1, 2)

	names := []string{"aa.zip", "bb.zip", "cc.zip", "dd.zip", "ee.zip", "ff.zip"}
	lines := ingestedPlain(monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", names, false))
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
	for _, want := range []string{"aa.zip", "bb.zip", "cc.zip", "dd.zip", "ee.zip", "ff.zip"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("frame missing %q in the ingested box:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "more") {
		t.Fatalf("six files wide must show all (capacity 8), no more line:\n%s", joined)
	}
	// The pair shape: aa.zip and bb.zip share the first slot row.
	pair := false
	for _, ln := range lines {
		if strings.Contains(ln, "aa.zip") && strings.Contains(ln, "bb.zip") {
			pair = true
		}
	}
	if !pair {
		t.Fatalf("six files wide must pair aa.zip and bb.zip on one row:\n%s", joined)
	}
	if hint := strings.Index(joined, "ctrl+c to quit"); hint < title {
		t.Fatalf("the ingested box must sit above the footer:\n%s", joined)
	}
	// The box is ABOVE the table box: the Ingested title renders before the DONE row.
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
	empty := monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", nil, false)
	if len(empty) != len(lines) {
		t.Fatalf("frame height changed with content: empty=%d named=%d", len(empty), len(lines))
	}
	// Running variant (item 22, 2026-12-02 owner ruling): a frame whose
	// batch is running titles the box `Ingesting` above the RUNNING row —
	// the same names the flip's Ingested frame carries.
	tblRun := monitortable.New()
	tblRun.Start(1, 512) // RUNNING row, never finished
	runLines := ingestedPlain(monitorFrameLines(tblRun, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", names, true))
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
	oldH := monitorTermHeight
	monitorTermHeight = func() int { return 24 }
	t.Cleanup(func() { monitorTermHeight = oldH })
	tbl := monitortable.New()
	i := tbl.Start(1, 512)
	tbl.Finish(i, 1, 512, 3, 1, 2)
	lines := ingestedPlain(monitorFrameLines(tbl, time.Now(), time.Now().Add(30*time.Second), &monitorTotals{}, "", []string{"a.zip", "b.zip"}, false))
	if strings.Contains(strings.Join(lines, "\n"), "Ingested") {
		t.Fatalf("a 24-row terminal must omit the box, not clip the footer:\n%s", strings.Join(lines, "\n"))
	}
	if hint := lines[len(lines)-1]; !strings.Contains(hint, "ctrl+c to quit") {
		t.Fatalf("last frame row is not the ctrl+c hint (clipped?):\n%s", strings.Join(lines, "\n"))
	}
}

// TestMonitorTableBudgetReservesIngestedBox: the table budget reserves the
// second box's fixed height so the footer never clips.
func TestMonitorTableBudgetReservesIngestedBox(t *testing.T) {
	if avail, _ := monitorTableBudget(24, 1, 0, 0); avail != 11 {
		t.Fatalf("without the box: avail = %d, want 11", avail)
	}
	if avail, _ := monitorTableBudget(24, 1, 0, monitorIngestedBoxHeight); avail != 3 {
		t.Fatalf("with the box: avail = %d, want 3", avail)
	}
	if _, omit := monitorTableBudget(24, 1, 0, monitorIngestedBoxHeight); omit {
		t.Fatalf("the ingested box must never be omitted")
	}
}
