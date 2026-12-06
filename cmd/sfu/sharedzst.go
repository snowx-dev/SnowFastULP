package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/outdir"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// Shared .zst ingest (opt-in): the -shared-zst pro param admits .zst files in
// the input as ingest candidates; [sfu] shared_zst_ingest is the kill switch.
// See internal/ulpengine/zst_input.go for the decode/parse/sidecar mechanics.

// isZstCandidatePath reports whether p is a .zst input candidate (the same
// case-insensitive rule ulpengine's candidate collector uses).
func isZstCandidatePath(p string) bool {
	return strings.EqualFold(filepath.Ext(p), ".zst")
}

// resolveSharedZst combines the [sfu] shared_zst_ingest kill switch with the
// -shared-zst pro param (pinned precedence): config false BEATS the pro
// param — the kill switch disables the feature for the whole process and the
// ignored pro param gets one stderr notice, never silence; config true
// enables persistently (every run, no param needed); absent (nil) = default
// off, the pro param enables for this run.
func resolveSharedZst(cfgVal *bool, proParam bool) bool {
	if cfgVal != nil && !*cfgVal {
		if proParam {
			fmt.Fprintf(os.Stderr, "sfu: -shared-zst ignored: [sfu] shared_zst_ingest = false disables shared .zst ingest\n")
		}
		return false
	}
	if cfgVal != nil && *cfgVal {
		return true
	}
	return proParam
}

// rejectSharedZstOutputInInputTree is the shared-zst nesting guard: with the
// feature enabled, a .zst-output directory (-od library, or -o with .zst
// output) nested inside the scanned input tree would rediscover the
// sfu_*.txt.zst archives it published as ingest candidates — the RR-6.6
// class whose guard ("compressed output is not rescanned") this feature
// retires. Refusing the invocation keeps the no-partial promise instead of
// re-pipelining the library into itself every run.
func rejectSharedZstOutputInInputTree(outDirAbs, inputDir string) error {
	under, err := outputUnderInputTree(outDirAbs, inputDir)
	if err != nil {
		return err
	}
	if under {
		return fmt.Errorf("-shared-zst cannot nest the .zst-output directory inside the input tree: %s is the same as or inside %s; the library's own sfu_*.txt.zst output would be rediscovered as a candidate. Place the output outside the input tree.", outDirAbs, inputDir)
	}
	return nil
}

// sharedZstNestingOutputDir returns the ABSOLUTE resolved output directory
// when the shared-zst feature is enabled AND the output mode is a .zst-output
// mode (-od library, or -o with .zst output) AND that directory nests inside
// the scanned/watched input tree. Dry-run is exempt (nothing is written,
// nothing is re-ingested). "" = no guard fires; a resolution error also
// returns "" — the mode gate refuses it later, preserving today's ordering.
func sharedZstNestingOutputDir(cfg *runConfig, inputDir string) string {
	if !cfg.sharedZst {
		return ""
	}
	mode, err := resolveOutputMode(cfg.out, cfg.outDedup, cfg.outDryRun, cfg.odPassed, cfg.odrPassed, cfg.odrCfg)
	if err != nil || mode.dryRun {
		return ""
	}
	if !mode.destDedup && !cfg.zst {
		return "" // .txt output is never a .zst candidate
	}
	outDir, _, rerr := outdir.ResolveDir(mode.outFlagName, mode.outArg)
	if rerr != nil {
		return ""
	}
	outDirAbs, aerr := filepath.Abs(outDir)
	if aerr != nil {
		return ""
	}
	under, uerr := outputUnderInputTree(outDirAbs, inputDir)
	if uerr == nil && under {
		return outDirAbs
	}
	return ""
}

// foldZstRefusalCounters decides which parse counters a shared-.zst
// refusal folds into runResult. decoded (the foreign zero-parse gate, the
// only class decided after the archive fully read) KEEPS the counters: the
// parse deterministically accepted none, so the monitor park predicate
// (exit 4, read>0, accepted==0) is correct and retires the batch. Every
// other class (corrupt zstd reader, mid-stream truncated read) zero them:
// the archive was never fully read, the K lines that decoded before the
// failure are phantom, and carrying K/0 would park a torn share as a
// deterministic format rejection — a download problem the retry class
// must keep re-running until the completed re-download (a new identity,
// size+sha) ingests.
func foldZstRefusalCounters(decoded bool, read, accepted int64) (int64, int64) {
	if decoded {
		return read, accepted
	}
	return 0, 0
}

// verifySharedZstSidecars runs the pre-ingest validation over the run's
// .zst inputs: a ride-along sidecar that disagrees with the archive bytes
// refuses the run before anything opens, and a zero-byte candidate refuses
// too (the .txt size<=0 skip must not make an enabled .zst silently
// invisible; a zero-input run short-circuits before the shard ever builds).
func verifySharedZstSidecars(inputs []string) error {
	for _, in := range inputs {
		if !isZstCandidatePath(in) {
			continue
		}
		if fi, serr := os.Stat(in); serr == nil && fi.Size() == 0 {
			return fmt.Errorf("%s: corrupt archive: zstd reader: %v", in, io.ErrUnexpectedEOF)
		}
		if err := ulpengine.VerifySharedSidecars(in); err != nil {
			return err
		}
	}
	return nil
}

// excludeZstDeleteCandidates splits .zst sources out of a -del candidate
// set: -del's contract stays .txt-scoped, so a shared .zst is never deleted
// after ingest (it stays for its owner; later polls skip it via history or
// the poll-loop seen mark). Candidates are SPLIT, not dropped: a mixed
// member (a .txt beside a .zst under one identity) keeps its .txt paths so
// -del can still delete the raw dump it parsed.
func excludeZstDeleteCandidates(cands []history.Candidate) []history.Candidate {
	out := cands[:0:0]
	for _, c := range cands {
		if len(c.Paths) == 0 {
			out = append(out, c)
			continue
		}
		paths := make([]string, 0, len(c.Paths))
		snapshots := make([]history.Snapshot, 0, len(c.Snapshots))
		for i, p := range c.Paths {
			if isZstCandidatePath(p) {
				continue
			}
			paths = append(paths, p)
			// Paths and Snapshots are parallel arrays; a candidate whose
			// snapshots drifted keeps every snapshot when the arrays do not
			// line up (fail-safe: nothing extra is deleted)
			if len(c.Snapshots) == len(c.Paths) {
				snapshots = append(snapshots, c.Snapshots[i])
			}
		}
		if len(paths) == 0 {
			continue // .zst-only member: nothing -del may touch
		}
		c.Paths = paths
		c.Snapshots = snapshots
		out = append(out, c)
	}
	return out
}
