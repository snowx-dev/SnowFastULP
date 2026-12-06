package main

// Frontier-five verdict round RED tests (2026-11-30). O02.
//
// O01's wrong final precedence (a non-partial searchErr loses to a surviving
// index partial, main.go:1349-1363) is read-confirmed but has NO
// data-reachable trigger today: with a live context the search phase can
// only return a PartialScanError, and context cancellation returns earlier
// (main.go:1324-1326) — so its direct precedence test ships with the fix
// round, where the classifier is extracted. O02's two arms below ARE
// reachable and pin the acceptance "zero usable indexes cannot clobber
// prior content".

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/search"
)

// A canceled run must report the cancellation, not a fabricated "no indexes
// available" failure (indexArchives returns (empty, nil) on cancel, and
// run's zero-sidecar arm masks the interrupt with a fresh error).
func TestVerdictO02_CancelDuringIndexReportsInterrupt(t *testing.T) {
	dir := t.TempDir()
	arch := filepath.Join(dir, "valid.zst")
	writeZST(t, arch, []byte("example.com:user@example.com:needle\n"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the run is interrupted before any work starts

	err := run(ctx, runConfig{
		root:     dir,
		pattern:  "needle",
		archives: []string{arch},
		workers:  2,
		outFile:  filepath.Join(dir, "hits.txt"),
		stream:   false,
		started:  time.Now(),
		metrics:  &search.Metrics{},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled run returned %v (%T), want a context error (\"no indexes available\" masks the interrupt)", err, err)
	}
}

// Zero usable indexes must not destroy an existing -o file's content: the
// explicit output is opened (and truncated) before the run knows it has
// anything to write, so a run that fails during indexing loses the prior
// file. The explicit output is the user's; only owned, used output may be
// touched.
func TestVerdictO02_ZeroIndexesPreserveExistingOutput(t *testing.T) {
	dir := t.TempDir()
	arch := filepath.Join(dir, "valid.zst")
	writeZST(t, arch, []byte("example.com:user@example.com:needle\n"))

	outPath := filepath.Join(dir, "prior.txt")
	const prior = "prior content the run must not destroy\n"
	if err := os.WriteFile(outPath, []byte(prior), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_ = run(ctx, runConfig{
		root:     dir,
		pattern:  "needle",
		archives: []string{arch},
		workers:  2,
		outFile:  outPath,
		stream:   false,
		started:  time.Now(),
		metrics:  &search.Metrics{},
	})

	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("pre-existing output destroyed by a run that produced no indexes: %v", err)
	}
	if string(data) != prior {
		t.Fatalf("pre-existing output clobbered: got %q, want %q", data, prior)
	}
}

// --- O01: final-error precedence (fix round; the classifier is now
// extracted as classifyRunError so the precedence is directly testable —
// no data-reachable trigger exists for the old inline shape, see the
// header note above).

// fatalSentinel marks a non-partial search-phase error (a genuine fatal:
// it must keep its identity, never be relabeled a partial).
var fatalSentinel = errors.New("fatal: search phase failed")

func partialOf(t *testing.T, path, msg string) *search.PartialScanError {
	t.Helper()
	return &search.PartialScanError{Failures: []search.PartialFailure{
		{Path: path, ChunkID: -1, Err: errors.New(msg)},
	}}
}

// A non-partial (fatal) search error outranks a surviving index partial:
// the old inline classifier returned the index partial here, relabeling a
// genuine fatal as INCOMPLETE.
func TestO01_ClassifyFatalKeepsIdentityOverIndexPartial(t *testing.T) {
	indexP := partialOf(t, "b.zst", "index build failed")
	err := classifyRunError(indexP, fatalSentinel, false)
	if !errors.Is(err, fatalSentinel) {
		t.Fatalf("fatal demoted: got %v (%T), want the fatal search error itself", err, err)
	}
	var p *search.PartialScanError
	if errors.As(err, &p) {
		t.Fatalf("fatal relabeled as partial: %v", err)
	}
}

// Two partials merge: a search-phase partial and a surviving index partial
// both appear in the merged failure set — neither is dropped.
func TestO01_ClassifyPartialsMerge(t *testing.T) {
	indexP := partialOf(t, "b.zst", "index build failed")
	searchP := partialOf(t, "a.zst", "chunk decode failed")
	err := classifyRunError(indexP, searchP, false)
	var merged *search.PartialScanError
	if !errors.As(err, &merged) {
		t.Fatalf("two partials did not merge: %v (%T)", err, err)
	}
	if len(merged.Failures) != 2 {
		t.Fatalf("merged partial lost a failure: %d entries, want 2:\n%v", len(merged.Failures), merged)
	}
	seen := map[string]bool{}
	for _, f := range merged.Failures {
		seen[f.Path] = true
	}
	if !seen["a.zst"] || !seen["b.zst"] {
		t.Fatalf("merged partial missing a member: %v", seen)
	}
}

// A wrapped search partial stays discoverable through errors.As and still
// merges with the index partial.
func TestO01_ClassifyWrappedPartialStaysDiscoverable(t *testing.T) {
	indexP := partialOf(t, "b.zst", "index build failed")
	searchP := partialOf(t, "a.zst", "chunk decode failed")
	wrapped := fmt.Errorf("search phase: %w", searchP)
	err := classifyRunError(indexP, wrapped, false)
	var merged *search.PartialScanError
	if !errors.As(err, &merged) {
		t.Fatalf("wrapped partial not discoverable: %v (%T)", err, err)
	}
	if len(merged.Failures) != 2 {
		t.Fatalf("wrapped partial did not merge with the index partial: %v", merged)
	}
}

// The deliberate -l hit cap suppresses scan errors entirely (sink errors
// never reach the classifier; they return at their emit sites).
func TestO01_ClassifyLimitSuppressesScanErrors(t *testing.T) {
	indexP := partialOf(t, "b.zst", "index build failed")
	if err := classifyRunError(indexP, fatalSentinel, true); err != nil {
		t.Fatalf("limit run failed: %v, want nil (deliberate truncation is a clean exit)", err)
	}
}

// A surviving index partial is the run's failure when the search phase was
// clean; a clean scan is nil.
func TestO01_ClassifyIndexPartialAloneAndClean(t *testing.T) {
	indexP := partialOf(t, "b.zst", "index build failed")
	if err := classifyRunError(indexP, nil, false); !errors.As(err, new(*search.PartialScanError)) {
		t.Fatalf("surviving index partial dropped: %v, want a partial", err)
	}
	if err := classifyRunError(nil, nil, false); err != nil {
		t.Fatalf("clean scan failed: %v, want nil", err)
	}
}

// --- O03: run-created per-pattern dir release on the interrupt exit.

// The interrupt wiring end to end at release-path level: a canceled
// -f -o DIR run's per-pattern files are discarded by run (the interrupted-
// output defer now registers before the index phase, so a zero-index
// cancel still cleans the owned, unused reservations), the dir is left
// empty, and main's signal-exit release removes the run-created dir. A
// pre-existing dir is never removed, even when the run emptied its files.
func TestO03_InterruptPathReleasesRunCreatedPatternDir(t *testing.T) {
	dir := t.TempDir()
	arch := filepath.Join(dir, "valid.zst")
	writeZST(t, arch, []byte("example.com:user@example.com:needle\n"))

	for _, tc := range []struct {
		name     string
		preExist bool
	}{
		{name: "run-created dir released", preExist: false},
		{name: "pre-existing dir kept", preExist: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runDir := filepath.Join(dir, tc.name)
			patternDir := filepath.Join(runDir, "out")
			// The test simulates main's allocation: the per-pattern dir and
			// files exist when run() starts. "Run-created" vs pre-existing
			// is what main knows (patternDirExisted) and passes to the
			// signal-exit release below.
			if err := os.MkdirAll(patternDir, 0o755); err != nil {
				t.Fatal(err)
			}
			var files []*os.File
			for _, name := range []string{"keyword_a.txt", "keyword_b.txt"} {
				f, err := os.Create(filepath.Join(patternDir, name))
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, f)
			}

			ctx, cancel := context.WithCancel(context.Background())
			cancel() // interrupted before any work starts
			err := run(ctx, runConfig{
				root:      runDir,
				pattern:   "needle",
				archives:  []string{arch},
				workers:   2,
				multiSink: newDispatchSink(files, false),
				stream:    false,
				started:   time.Now(),
				metrics:   &search.Metrics{},
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled -f -o DIR run returned %v (%T), want a context error", err, err)
			}
			// run() discarded the per-pattern files (owned, unused
			// reservations); the dir main sees on the signal exit is empty.
			entries, rerr := os.ReadDir(patternDir)
			if rerr != nil {
				t.Fatalf("pattern dir unreadable after interrupted run: %v", rerr)
			}
			if len(entries) != 0 {
				t.Fatalf("interrupted run stranded per-pattern files: %v", entries)
			}
			// main's signal-exit release: only a run-created dir goes away.
			releaseRunCreatedDir(patternDir, tc.preExist)
			_, serr := os.Stat(patternDir)
			if tc.preExist {
				if serr != nil {
					t.Fatalf("pre-existing dir removed by the interrupt release: %v", serr)
				}
			} else if !os.IsNotExist(serr) {
				t.Fatalf("run-created empty dir stranded after interrupt: %v", serr)
			}
		})
	}
}

// releaseRunCreatedDir never touches a dir with content: os.Remove fails on
// a non-empty dir, so a dir that gained a file (another process, a leftover)
// survives even when this run created it.
func TestO03_ReleaseRunCreatedDirSparesNonEmpty(t *testing.T) {
	d := t.TempDir()
	patternDir := filepath.Join(d, "out")
	if err := os.MkdirAll(patternDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(patternDir, "other.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	releaseRunCreatedDir(patternDir, false)
	if _, err := os.Stat(patternDir); err != nil {
		t.Fatalf("non-empty run-created dir removed: %v", err)
	}
}
