package main

import (
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

func TestRenderODFrameDiscoverShowsLegacyHint(t *testing.T) {
	m := &ulpengine.ODMetrics{}
	m.Phase.Store(int32(ulpengine.ODPhaseDiscover))
	m.ArchivesTotal.Store(5)
	m.PartsUpgradeTotal.Store(12)

	lines := renderODFrame(m, 0, 86, 0, "")
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "Library") {
		t.Errorf("discover frame missing Library title\nfull:\n%s", joined)
	}
	if !strings.Contains(joined, "5 archives") {
		t.Errorf("discover frame missing archive count\nfull:\n%s", joined)
	}
	// narration cut: no phase prose on the Library title row
	if strings.Contains(joined, "scanning library") {
		t.Errorf("discover frame must not narrate the phase\nfull:\n%s", joined)
	}
	for _, stale := range []string{
		"Destination dedup",
		"legacy index detected",
		"one-time upgrade next",
		"Legacy index format",
	} {
		if strings.Contains(joined, stale) {
			t.Errorf("discover should not use stale copy %q\nfull:\n%s", stale, joined)
		}
	}
}

// no -od work = nil frame. non-od runs see the same TUI as before
func TestRenderODFrameInactiveYieldsNil(t *testing.T) {
	if got := renderODFrame(nil, 0, 86, 0, ""); got != nil {
		t.Errorf("nil odMetrics: want nil, got %v", got)
	}
	idle := &ulpengine.ODMetrics{}
	if got := renderODFrame(idle, 0, 86, 0, ""); got != nil {
		t.Errorf("phaseIdle: want nil, got %v", got)
	}
	done := &ulpengine.ODMetrics{}
	done.Phase.Store(int32(ulpengine.ODPhaseDone))
	if got := renderODFrame(done, 0, 86, 0, ""); got != nil {
		t.Errorf("phaseDone: want nil, got %v", got)
	}
}

// regen phase: archive count, X/Y, bytes denom. substring-level
// checks survive border-rune fiddling
func TestRenderODFrameRegenContents(t *testing.T) {
	m := &ulpengine.ODMetrics{}
	m.Phase.Store(int32(ulpengine.ODPhaseRegen))
	m.ArchivesTotal.Store(12)
	m.ArchivesNeedRegen.Store(3)
	m.ArchivesRegenedDone.Store(1)
	m.RegenBytesTotal.Store(187 * 1024 * 1024 * 1024) // 187 GB
	m.RegenBytesRead.Store(62 * 1024 * 1024 * 1024)
	m.KeysTotalEstimate.Store(1_500_000_000)
	m.KeysLoaded.Store(500_000_000)

	lines := renderODFrame(m, 0, 86, 0, "")
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"Library",
		"one-time re-index",
		"1.50B lines",
		"12 archives",
		"1 / 3 indexing",
		"62.0 GB",
		"187.0 GB",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("regen frame missing %q\nfull:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "Destination dedup") || strings.Contains(joined, "indexing archives") {
		t.Errorf("regen frame still uses old dialect\nfull:\n%s", joined)
	}
	if strings.Contains(joined, "updating library") {
		t.Errorf("duplicated 'updating library' must not render under the Library-labeled header:\nfull:\n%s", joined)
	}
}

func TestRenderODFrameUpgradeContents(t *testing.T) {
	m := &ulpengine.ODMetrics{}
	m.Phase.Store(int32(ulpengine.ODPhaseUpgrade))
	m.ArchivesTotal.Store(38)
	m.FilesTotal.Store(66)
	m.PartsRegenTotal.Store(56)
	m.PartsRegenDone.Store(39)

	lines := renderODFrame(m, 0, 86, 0, "")
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"Library",
		"DO NOT INTERRUPT",
		"38 archives",
		"39 / 56 parts indexed",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("upgrade frame missing %q\nfull:\n%s", want, joined)
		}
	}
	for _, stale := range []string{
		"Destination dedup",
		"indexing archives + writing .idx",
		"upgrading index format",
		"One-time library upgrade",
		"your .zst archives are safe",
		"in-place re-sort",
		"upgrading library",
		"one-time re-index",
	} {
		if strings.Contains(joined, stale) {
			t.Errorf("upgrade frame still uses stale copy %q\nfull:\n%s", stale, joined)
		}
	}
}

// -od: on the default 24-row test terminal the full shard frame leaves no
// room for the OD block, so the block collapses entirely and the footer (not
// the library box) wins the Compose clamp. Stacking with visible worker rows
// on taller budgets is covered by TestRenderPhase0LinesFooterSurvives24Rows.
func TestRenderShardLinesIncludesODFrame(t *testing.T) {
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 30, InputFileCount: 1, Workers: 4,
		DedupWorkers: 2, BucketCount: 64,
	}
	r.OdMetrics = &ulpengine.ODMetrics{}
	r.OdMetrics.Phase.Store(int32(ulpengine.ODPhaseRegen))
	r.OdMetrics.ArchivesTotal.Store(5)
	r.OdMetrics.KeysTotalEstimate.Store(2_400_000)

	lines := renderShardLines(time.Now(), time.Second, &ulpengine.Metrics{}, r, 100, 100, 1, 1, 0, 86)
	joined := strings.Join(lines, "\n")
	if len(lines) > 23 {
		t.Errorf("shard render grew past termHeight-1 (24): %d lines", len(lines))
	}
	tail := strings.Join(lines[len(lines)-3:], "\n")
	if !strings.Contains(tail, "https://snowx.dev") {
		t.Errorf("footer dropped on 24-row terminal:\nfull:\n%s", joined)
	}
	if strings.Contains(joined, "updating library — one-time re-index") {
		t.Errorf("OD block should collapse when the 24-row budget cannot fit it:\n%s", joined)
	}
	if strings.Contains(joined, "in library") {
		t.Errorf("relocated library total should collapse with the OD block:\n%s", joined)
	}
}

// -od off = zero TUI impact, not even spacer blank line
func TestRenderShardLinesNoODWhenInactive(t *testing.T) {
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 30, InputFileCount: 1, Workers: 4,
		DedupWorkers: 2, BucketCount: 64,
	}
	lines := renderShardLines(time.Now(), time.Second, &ulpengine.Metrics{}, r, 100, 100, 1, 1, 0, 86)
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "Destination dedup") || strings.Contains(joined, "updating library — one-time re-index") ||
		strings.Contains(joined, "in library") {
		t.Errorf("non-od run leaked OD frame into TUI\nfull:\n%s", joined)
	}
}

// OD library recap must follow main COMPLETE stats frame
func TestRenderFinalStdoutSummaryODBlockOrder(t *testing.T) {
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 30, InputFileCount: 1, Workers: 4,
		DedupWorkers: 2, BucketCount: 64,
	}
	r.Cfg.DestDedup = true
	r.OdResult = &ulpengine.ODResult{
		ArchivesTotal:   5,
		ArchivesFresh:   3,
		ArchivesRegen:   2,
		TotalKeysLoaded: 1_000_000,
		Elapsed:         30 * time.Second,
	}
	r.OutputPaths = []string{filepath.Join(t.TempDir(), "sfu_xyz.txt.zst")}

	out := renderFinalStdoutSummary(60*time.Second, &ulpengine.Metrics{}, r, 86, nil, "", "")
	joined := strings.Join(out, "\n")

	odIdx := strings.Index(joined, "lines in library")
	doneIdx := strings.Index(joined, "COMPLETE")
	if odIdx < 0 || doneIdx < 0 {
		t.Fatalf("missing sections; od=%d done=%d\nfull:\n%s", odIdx, doneIdx, joined)
	}
	if odIdx <= doneIdx {
		t.Errorf("library recap should follow COMPLETE; odIdx=%d doneIdx=%d", odIdx, doneIdx)
	}

	// no "Sidecar" path row, user maintains archives not index files
	if strings.Contains(joined, "Sidecar") {
		t.Errorf("post-run summary should NOT mention sidecar path (kept internal)\nfull:\n%s", joined)
	}

	// plural: "1 archive" not "1 archives"
	if strings.Contains(joined, "1 archives") {
		t.Errorf("plural bug: '1 archives' should be '1 archive'\nfull:\n%s", joined)
	}

	if !strings.Contains(joined, "1,000,000") {
		t.Errorf("library recap should show formatted entry count\nfull:\n%s", joined)
	}
}

// library line count on its own row, never ellipsised
func TestRenderODSummaryLargeCountNotTruncated(t *testing.T) {
	r := &ulpengine.Resolved{}
	r.OdResult = &ulpengine.ODResult{
		ArchivesTotal:   3,
		TotalKeysLoaded: 15_234_567_890_123,
	}
	out := strings.Join(renderODSummary(r, nil, 86), "\n")
	want := formatCount(15_234_567_890_123)
	if !strings.Contains(out, want) {
		t.Errorf("recap missing full count %q\nout:\n%s", want, out)
	}
	if strings.Contains(out, "…") {
		t.Errorf("recap must not ellipsize library count\nout:\n%s", out)
	}
}

func TestRenderODSummaryShowsUpgradeComplete(t *testing.T) {
	r := &ulpengine.Resolved{}
	r.OdResult = &ulpengine.ODResult{
		ArchivesTotal:    2,
		TotalKeysLoaded:  1000,
		ArchivesUpgraded: 3,
	}
	out := strings.Join(renderODSummary(r, nil, 86), "\n")
	if !strings.Contains(out, "Index format upgraded") {
		t.Errorf("summary missing upgrade line\nout:\n%s", out)
	}
	if !strings.Contains(out, "3 parts") {
		t.Errorf("summary missing part count\nout:\n%s", out)
	}
}

func TestRenderODSummaryIncludesNewlyAddedLines(t *testing.T) {
	r := &ulpengine.Resolved{}
	r.OdResult = &ulpengine.ODResult{
		ArchivesTotal:   3,
		TotalKeysLoaded: 1_000_000,
	}
	m := &ulpengine.Metrics{}
	m.LinesUnique.Store(42_500)
	out := strings.Join(renderODSummary(r, m, 86), "\n")
	want := formatCount(1_042_500)
	if !strings.Contains(out, want) {
		t.Errorf("recap should include prior library + new unique lines; want %q\nout:\n%s", want, out)
	}
	if strings.Contains(out, formatCount(1_000_000)) {
		t.Errorf("recap should not show pre-run count alone when new lines were added\nout:\n%s", out)
	}
}

// COMPLETE frame always shows lines read, not just when -od is on
func TestRenderDoneLinesIncludesLinesRead(t *testing.T) {
	m := &ulpengine.Metrics{}
	m.LinesRead.Store(1_234_567)
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 20, InputFileCount: 2, Workers: 1,
		DedupWorkers: 1, BucketCount: 1,
	}
	out := strings.Join(renderDoneLines(time.Second, m, r, 86), "\n")
	if !strings.Contains(out, "1,234,567") {
		t.Errorf("DONE frame should show lines read\nfull:\n%s", out)
	}
	if !strings.Contains(out, "read") {
		t.Errorf("DONE frame should label lines read\nfull:\n%s", out)
	}
}

// -del paths print before COMPLETE, summary stays visible at scale
func TestRenderFinalStdoutSummaryDeletedBeforeComplete(t *testing.T) {
	r := &ulpengine.Resolved{
		DeletedInputPaths: []string{"/data/in/a.txt", "/data/in/b.txt"},
	}
	out := strings.Join(renderFinalStdoutSummary(time.Second, &ulpengine.Metrics{}, r, 86, nil, "", ""), "\n")
	idxDel := strings.Index(out, "Deleted")
	idxDone := strings.Index(out, "COMPLETE")
	if idxDel < 0 || idxDone < 0 {
		t.Fatalf("expected Deleted and COMPLETE in summary\n%s", out)
	}
	if idxDel > idxDone {
		t.Fatalf("Deleted block should appear before COMPLETE\ndeleted@%d complete@%d\n%s", idxDel, idxDone, out)
	}
}

// -del paths use the same lean stack as output paths
func TestRenderDoneDeletedFooterListsAllPaths(t *testing.T) {
	r := &ulpengine.Resolved{}
	r.DeletedInputPaths = []string{
		"/data/in/a.txt",
		"/data/in/b.txt",
		"/data/in/c.txt",
	}
	out := strings.Join(renderDoneDeletedFooter(r), "\n")
	for _, p := range r.DeletedInputPaths {
		if !strings.Contains(out, p) {
			t.Errorf("deleted footer missing %q\nfull:\n%s", p, out)
		}
	}
	if !strings.Contains(out, "Deleted") {
		t.Errorf("deleted footer missing label\nfull:\n%s", out)
	}
}

// skipped archive paths must appear in final summary
func TestRenderODSkippedPathsListed(t *testing.T) {
	r := &ulpengine.Resolved{TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1, DedupWorkers: 1, BucketCount: 1}
	r.Cfg.DestDedup = true
	r.OdResult = &ulpengine.ODResult{
		ArchivesTotal:       3,
		ArchivesSkipped:     2,
		SkippedArchivePaths: []string{"/lib/sfu_a.txt.zst", "/lib/sfu_b.txt.zst"},
	}
	out := strings.Join(renderFinalStdoutSummary(time.Second, &ulpengine.Metrics{}, r, 86, nil, "", ""), "\n")
	for _, p := range r.OdResult.SkippedArchivePaths {
		if !strings.Contains(out, p) {
			t.Errorf("skipped archive path %q must appear in summary; got:\n%s", p, out)
		}
	}
}

// >5 skipped = truncate w/ "and N more" trailer
func TestRenderODSkippedPathsTruncated(t *testing.T) {
	paths := []string{}
	for i := 0; i < 12; i++ {
		paths = append(paths, fmt.Sprintf("/lib/sfu_%02d.txt.zst", i))
	}
	r := &ulpengine.Resolved{TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1, DedupWorkers: 1, BucketCount: 1}
	r.Cfg.DestDedup = true
	r.OdResult = &ulpengine.ODResult{
		ArchivesTotal:       12,
		ArchivesSkipped:     12,
		SkippedArchivePaths: paths,
	}
	out := strings.Join(renderODSkippedPaths(r, 86), "\n")
	if !strings.Contains(out, "and 7 more") {
		t.Errorf("expected 'and 7 more' trailer; got:\n%s", out)
	}
}

// -od skipped lines = DONE Removed row gets "already in library" bullet
func TestRenderDoneLinesIncludesLibrarySkipped(t *testing.T) {
	m := &ulpengine.Metrics{}
	m.LinesAccepted.Store(100)
	m.LinesUnique.Store(80)
	m.LinesRejected.Store(5)
	m.LinesSkippedByDest.Store(15)
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1,
		DedupWorkers: 1, BucketCount: 1,
	}
	out := renderDoneLines(time.Second, m, r, 86)
	joined := strings.Join(out, "\n")
	if !strings.Contains(joined, "already in library") {
		t.Errorf("DONE row should include 'already in library' when linesSkippedByDest > 0\nfull:\n%s", joined)
	}
	if !strings.Contains(joined, "15") {
		t.Errorf("DONE row should show 15 as the dest-skipped count\nfull:\n%s", joined)
	}
}

// 2026-12-01 owner decision: every Removed bullet shares ONE denominator —
// lines read. Each expectation is COMPUTED from the fixture's own numbers
// (sharePctOf = round(n/read*100, 1)); it deliberately re-derives the share
// instead of calling tuistat.ShareParen so a formatter regression fails the
// compare. Unique keeps its accepted share (recap-parity with the badge).
func sharePctOf(n, of int64) string {
	if of <= 0 {
		return ""
	}
	return fmt.Sprintf("(%.1f%%)", float64(n)/float64(of)*100)
}

func TestRenderDoneLinesPartitionShares(t *testing.T) {
	const (
		read     = int64(200)
		uniq     = int64(80)
		rej      = int64(20)
		skip     = int64(15)
		dup      = int64(5)
		accepted = uniq + dup + skip // 100
	)
	m := &ulpengine.Metrics{}
	m.LinesRead.Store(read)
	m.LinesAccepted.Store(accepted)
	m.LinesUnique.Store(uniq)
	m.LinesRejected.Store(rej)
	m.LinesSkippedByDest.Store(skip)
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1,
		DedupWorkers: 1, BucketCount: 1,
	}
	joined := stripANSI(strings.Join(renderDoneLines(time.Second, m, r, 100), "\n"))
	for _, want := range []string{
		sharePctOf(rej, read),      // rejected of read:        20/200 → (10.0%)
		sharePctOf(dup, read),      // run dupes of read:        5/200 → (2.5%)
		sharePctOf(skip, read),     // already in library read: 15/200 → (7.5%)
		sharePctOf(uniq, accepted), // unique keeps its accepted share: (80.0%)
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("DONE shares missing %q:\n%s", want, joined)
		}
	}
}

// Owner QA fixture (real run, 2026-12-01): the old mixed denominators
// rendered 3.3% / 19.6% / 0.1% / 96.7% — 119.7% total. With the shared
// lines-read denominator the Removed group is 19.6% + 0.1% + 77.5%, and the
// old accepted-share 96.7% must be gone.
func TestRenderDoneLinesRemovedSharesOneDenominatorRead(t *testing.T) {
	const (
		read = int64(117_748_532)
		uniq = int64(3_085_179)
		rej  = int64(23_094_121)
		dup  = int64(74_162)
		skip = int64(91_310_249)
	)
	accepted := uniq + dup + skip // 94,469,590 — renderDoneLines derives dup back out
	m := &ulpengine.Metrics{}
	m.LinesRead.Store(read)
	m.LinesAccepted.Store(accepted)
	m.LinesUnique.Store(uniq)
	m.LinesRejected.Store(rej)
	m.LinesSkippedByDest.Store(skip)
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1,
		DedupWorkers: 1, BucketCount: 1,
	}
	joined := stripANSI(strings.Join(renderDoneLines(time.Second, m, r, 120), "\n"))
	for _, want := range []string{
		sharePctOf(rej, read),      // 23,094,121/117,748,532 → (19.6%)
		sharePctOf(dup, read),      //     74,162/117,748,532 → (0.1%)
		sharePctOf(skip, read),     // 91,310,249/117,748,532 → (77.5%)
		sharePctOf(uniq, accepted), //  3,085,179/ 94,469,590 → (3.3%)
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Removed group missing computed share %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "(96.7%)") {
		t.Errorf("old accepted-denominator share 96.7%% must be gone:\n%s", joined)
	}
}

// Sum property: on a fixture whose rejected/run-dupes/in-library partition
// lines read exactly, the three rendered shares must sum to 100% (±0.2).
func TestRenderDoneLinesRemovedSharesSumToRead(t *testing.T) {
	const (
		read = int64(1_000)
		rej  = int64(400)
		dup  = int64(250)
		skip = int64(350)
	)
	m := &ulpengine.Metrics{}
	m.LinesRead.Store(read)
	m.LinesAccepted.Store(dup + skip) // accepted = dup + skip (uniq = 0)
	m.LinesRejected.Store(rej)
	m.LinesSkippedByDest.Store(skip)
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1,
		DedupWorkers: 1, BucketCount: 1,
	}
	joined := stripANSI(strings.Join(renderDoneLines(time.Second, m, r, 100), "\n"))
	re := regexp.MustCompile(`\((\d+\.\d)%\)`)
	sum, n := 0.0, 0
	for _, mm := range re.FindAllStringSubmatch(joined, -1) {
		v, err := strconv.ParseFloat(mm[1], 64)
		if err != nil {
			t.Fatalf("unparseable share %q:\n%s", mm[1], joined)
		}
		sum += v
		n++
	}
	if n != 3 {
		t.Fatalf("want exactly 3 rendered shares (rejected/dupes/in-library), got %d:\n%s", n, joined)
	}
	if diff := math.Abs(sum - 100.0); diff > 0.2 {
		t.Errorf("Removed shares sum to %.1f%%, want 100.0%% ±0.2 (read=%d):\n%s", sum, read, joined)
	}
}

// Zero-division guard: read == 0 → counts only, no percentage anywhere.
func TestRenderDoneLinesZeroReadNoShares(t *testing.T) {
	m := &ulpengine.Metrics{}
	m.LinesSkippedByDest.Store(10)
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1,
		DedupWorkers: 1, BucketCount: 1,
	}
	out := stripANSI(strings.Join(renderDoneLines(time.Second, m, r, 86), "\n"))
	if strings.Contains(out, "%") {
		t.Errorf("read==0 must render counts only, no shares:\n%s", out)
	}
	if !strings.Contains(out, "10 already in library") {
		t.Errorf("count must still render without its share:\n%s", out)
	}
}

func TestRenderDoneLinesOmitsShareWhenAllUnique(t *testing.T) {
	m := &ulpengine.Metrics{}
	m.LinesRead.Store(50)
	m.LinesAccepted.Store(50)
	m.LinesUnique.Store(50)
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1,
		DedupWorkers: 1, BucketCount: 1,
	}
	joined := strings.Join(renderDoneLines(time.Second, m, r, 86), "\n")
	if strings.Contains(joined, "%") {
		t.Fatalf("all-unique DONE must omit 100%% share:\n%s", joined)
	}
}

// -odr dry-run: the live header carries a DRY RUN badge, the COMPLETE frame is
// relabeled, an explicit "nothing written" banner sits inside the box, the
// output footer states the dry-run, and the library recap reports the
// unchanged pre-run total (not total + would-be-added).
func TestRenderDryRunSummary(t *testing.T) {
	m := &ulpengine.Metrics{}
	m.LinesAccepted.Store(100)
	m.LinesUnique.Store(7) // would-be-added; must NOT inflate the library total
	m.LinesRejected.Store(3)
	m.LinesSkippedByDest.Store(20)
	r := &ulpengine.Resolved{
		TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1,
		DedupWorkers: 1, BucketCount: 1,
	}
	r.Cfg.DestDedup = true
	r.Cfg.Compress = true
	r.Cfg.DryRun = true
	r.OdResult = &ulpengine.ODResult{
		ArchivesTotal:   4,
		TotalKeysLoaded: 1_000_000,
	}

	// live header badge
	if badges := renderDedupHeaderBadges(r); !strings.Contains(badges, "DRY RUN") {
		t.Errorf("dry-run header missing DRY RUN badge; got %q", badges)
	}

	// A dry run that parsed nothing must keep the warning mark AND state the
	// nothing-parsed outcome; DRY RUN must not mask it.
	empty := &ulpengine.Metrics{}
	empty.LinesRejected.Store(5)
	header := strings.Join(renderDoneLines(time.Second, empty, r, 100), "\n")
	if !strings.Contains(header, "COMPLETE · NOTHING PARSED · DRY RUN") {
		t.Errorf("nothing-parsed dry-run title incoherent; got %q", header)
	}
	if strings.Contains(header, "✓") {
		t.Errorf("nothing-parsed title must not read success; got %q", header)
	}
	if strings.Contains(header, "NOTHING PARSED") && !strings.Contains(header, "⚠") {
		t.Errorf("nothing-parsed title missing warning mark; got %q", header)
	}

	out := renderFinalStdoutSummary(time.Second, m, r, 100, nil, "", "")
	joined := strings.Join(out, "\n")
	for _, want := range []string{
		"COMPLETE · DRY RUN",
		"DRY RUN — nothing written to the library",
		"(dry run — nothing written)",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("dry-run summary missing %q\nfull:\n%s", want, joined)
		}
	}
	// library recap = unchanged pre-run total (1,000,000), not 1,000,007
	if strings.Contains(joined, "1,000,007") {
		t.Errorf("dry-run library total must stay unchanged; got 1,000,007\nfull:\n%s", joined)
	}
	if !strings.Contains(joined, "1,000,000") {
		t.Errorf("dry-run library total should show unchanged 1,000,000\nfull:\n%s", joined)
	}
}

// The Input row must read as English for a single input file ("1 file"),
// not the "1 files" grammar bug.
func TestRenderDoneLinesSingularInputFile(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{1, "1 file"},
		{2, "2 files"},
	} {
		r := &ulpengine.Resolved{TotalInputs: 1 << 20, InputFileCount: tc.n, Workers: 1, DedupWorkers: 1, BucketCount: 1}
		out := stripANSI(strings.Join(renderDoneLines(time.Second, &ulpengine.Metrics{}, r, 86), "\n"))
		if !strings.Contains(out, tc.want) {
			t.Errorf("InputFileCount=%d: missing %q in summary:\n%s", tc.n, tc.want, out)
		}
	}
	out := stripANSI(strings.Join(renderDoneLines(time.Second, &ulpengine.Metrics{},
		&ulpengine.Resolved{TotalInputs: 1 << 20, InputFileCount: 1, Workers: 1, DedupWorkers: 1, BucketCount: 1}, 86), "\n"))
	if strings.Contains(out, "1 files") {
		t.Errorf("singular InputFileCount still rendered '1 files':\n%s", out)
	}
}
