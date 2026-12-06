package ulpengine

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"

	"github.com/snowx-dev/SnowFastULP/internal/index"
	"github.com/snowx-dev/SnowFastULP/internal/searchidx"
	"github.com/snowx-dev/SnowFastULP/internal/zstdframe"
	"github.com/snowx-dev/SnowFastULP/internal/zstdlimits"
)

// Shared .zst ingest (opt-in via the cmd/sfu -shared-zst pro param, kill
// switch [sfu] shared_zst_ingest): a .zst candidate is another library's
// ingest archive — zstd of canonical stored credential lines. This file
// owns the three pieces the enabled path needs: the zstd input decorator,
// the trusted stored-line parser, and the ride-along sidecar verification.

// isZstInput reports whether p is a .zst input candidate (case-insensitive
// ext, same rule the library readers use).
func isZstInput(p string) bool {
	return strings.EqualFold(filepath.Ext(p), ".zst")
}

// storedLineParser parses canonical stored records (FormatRecord layout and
// strict lines) with the trusted-archive decoder. Unlike the strict raw
// scanner it never applies isLikelyJunk and re-reads stored logins the
// scanner rejects (spaces, $, unicode) — a shared library archive is
// FormatRecordStable output, pre-verified to round-trip. Custom parsers and
// -loose stay raw-.txt concerns; .zst inputs always stored-parse.
type storedLineParser struct{}

func (storedLineParser) Parse(line string) (host, url, login, password string, ok bool) {
	return ParseStoredLine(line)
}

// zstRefusal is the typed marker for every deterministic shared-.zst
// refusal (corrupt reader, truncated read, foreign zero-parse archive,
// empty archive). The engine error funnel carries it up so cmd/sfu can
// classify the run as nothing-usable (exit 4) instead of a hard error —
// the same class a garbage .txt already lands in, which is what lets the
// monitor's park predicate (reads lines, accepts none) retire the batch
// instead of retrying it forever.
//
// decoded marks the ONE refusal class where the archive was fully read:
// the foreign zero-parse gate only fires after a clean decode, so its
// parse counters are deterministic and a parked batch stays parked. Every
// other class (corrupt reader, mid-stream truncated read) left the
// archive unread-in-full — any lines decoded before the failure are
// phantom evidence, and the folded counters are zeroed so the monitor
// keeps the retry class: a torn share is a download problem, and the
// completed re-download is a new identity (size+sha) that must ingest.
type zstRefusal struct {
	msg     string
	decoded bool
}

func (e *zstRefusal) Error() string { return e.msg }

// IsZstRefusal reports whether err is (or wraps) a shared-.zst refusal —
// the engine error funnel's contract for "this run produced nothing usable
// because a .zst candidate refused", which cmd/sfu classifies as the
// nothing-usable exit (the same class a garbage .txt lands in) instead of
// a hard error.
func IsZstRefusal(err error) bool {
	var z *zstRefusal
	return errors.As(err, &z)
}

// ZstRefusalDecoded reports whether the refusal came from a .zst source
// that decoded to completion — the foreign zero-parse gate (the only
// refusal decided after the full archive was read). cmd/sfu keeps the run
// counters when folding this class into runResult (the monitor park
// predicate is correct: the parse deterministically accepted none) and
// zeroes them for every other class, whose partial counters are phantom
// (the stream died mid-read) and would park a torn share that a
// re-download can still fix.
func ZstRefusalDecoded(err error) bool {
	var z *zstRefusal
	return errors.As(err, &z) && z.decoded
}

// newZstInputReader opens a bounded zstd decoder over r, wrapping failures
// with the archive path so the run surfaces the one-line refusal class:
// "<path>: corrupt archive: zstd reader: <err>" (the errCorruptArchive class
// the library regen path reports, named for the input candidate). The
// decoder mirrors the search scanner's shape: window capped, registered
// decoder dicts attached, window rejections explained via zstdlimits.
func newZstInputReader(r io.Reader, path string) (*zstd.Decoder, error) {
	decOpts := []zstd.DOption{
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(zstdlimits.MaxDecoderWindow),
	}
	if ids, contents := zstdframe.RegisteredDecoderDicts(); len(ids) > 0 {
		for i := range ids {
			decOpts = append(decOpts, zstd.WithDecoderDictRaw(ids[i], contents[i]))
		}
	}
	dec, err := zstd.NewReader(r, decOpts...)
	if err != nil {
		return nil, &zstRefusal{msg: fmt.Sprintf("%s: corrupt archive: zstd reader: %v", path, zstdlimits.Explain(err))}
	}
	return dec, nil
}

// zstReadError wraps a mid-stream zstd read failure with the archive path:
// "<path>: corrupt archive: read: <err>" (truncated stream class; window
// rejections are explained like every sibling decoder's).
func zstReadError(path string, err error) error {
	return &zstRefusal{msg: fmt.Sprintf("%s: corrupt archive: read: %v", path, zstdlimits.Explain(err))}
}

// zstRefuseIfForeign enforces the content-defined validity gate for a
// finished .zst source: a shared archive that decoded cleanly but produced
// zero parseable credential lines is not a SnowFast ingest archive and is
// refused with a one-line error (never silently ignored while enabled).
// There is no archive magic — decode + ≥1 parseStored hit is the only sound
// discriminator, so a legitimate archive whose every line the stored parser
// rejects is refused too, and an archive whose readable lines are ALL blank
// (zero non-empty lines) is refused with it (a blank frame is not an ingest
// archive). srcOut nil (metrics-free callers) cannot evaluate the gate and
// skips it.
func zstRefuseIfForeign(job chunkJob, srcOut *sourceOutcome) error {
	if job.enc != encZstd || srcOut == nil {
		return nil
	}
	if srcOut.read.Load() == 0 || !srcOut.accepted.Load() {
		// decoded: the gate only fires after the archive read to EOF, so
		// the parse outcome is deterministic — cmd/sfu KEEPS the counters
		// when folding this class (the park is correct).
		return &zstRefusal{msg: fmt.Sprintf("%s: not a SnowFast ingest archive (no parseable credential lines)", job.path), decoded: true}
	}
	return nil
}

// sharedSidecarPaths returns the paths where a ride-along sidecar for the
// archive at archivePath may live: the two library layouts and the legacy
// adjacent spellings. Missing paths are normal (sidecars are derived data).
func sharedSidecarPaths(archivePath string) []string {
	dir := filepath.Dir(archivePath)
	base := filepath.Base(archivePath)
	return []string{
		filepath.Join(dir, idxSubdirName, base+sidecarSuffix), // .idx, library layout
		archivePath + sidecarSuffix,                           // .idx, legacy adjacent
		searchidx.LibrarySidecarPath(archivePath),             // .sfsidx.json, library layout
		searchidx.LegacyAdjacentSidecarPath(archivePath),      // .sfsidx.json, legacy adjacent
	}
}

// VerifySharedSidecars verifies every sidecar riding along with a shared
// .zst candidate against the archive bytes. The identity binding is the
// load-bearing field (size + full SHA-256); the mtime and verify-cache
// shortcuts the library freshness checks use are deliberately skipped — a
// transported copy's mtime is not the archive's. Absence is normal;
// positive disagreement or an unreadable sidecar is a refusal naming the
// sidecar and the mismatched field, so a torn or cross-paired share never
// reaches ingest. Legacy v2/v3 .idx headers carry no archive binding and
// cannot prove or disprove anything — they are skipped as unverifiable
// derived data (a real library regenerates them; refusing a valid archive
// over a stale sidecar would block the sharing use case).
func VerifySharedSidecars(archivePath string) error {
	fi, err := os.Stat(archivePath)
	if err != nil {
		return err
	}
	ident, err := archiveSourceIdentity(archivePath)
	if err != nil {
		return err
	}
	wantSha, err := hex.DecodeString(ident.SHA256)
	if err != nil {
		return fmt.Errorf("%s: archive identity: %v", archivePath, err)
	}
	for _, sc := range sharedSidecarPaths(archivePath) {
		if _, serr := os.Stat(sc); serr != nil {
			// absent = normal; a dangling symlink where a sidecar would
			// live also lands here and disables that arm — accepted
			// residual: verification is corroboration of a share, not a
			// guarantee, and the TOCTOU window (sidecar appearing after
			// the check, or the archive swapped under the hash) is bounded
			// by the same derived-data caveat the library freshness checks
			// document.
			continue
		}
		rel := sc
		if r, rerr := filepath.Rel(filepath.Dir(archivePath), sc); rerr == nil {
			rel = r
		}
		if strings.HasSuffix(sc, searchidx.SidecarSuffix) {
			if err := verifySearchSidecar(sc, fi.Size(), ident.SHA256); err != nil {
				return fmt.Errorf("%s: sidecar mismatch: %s: %v", archivePath, rel, err)
			}
			continue
		}
		hdr, herr := readSidecarHeader(sc)
		if herr == errSidecarStale {
			continue // legacy header, no binding: unverifiable, harmless
		}
		if herr != nil {
			return fmt.Errorf("%s: sidecar mismatch: %s: %v", archivePath, rel, herr)
		}
		if hdr.archiveSize != fi.Size() {
			return fmt.Errorf("%s: sidecar mismatch: %s: archive size %d != sidecar %d", archivePath, rel, fi.Size(), hdr.archiveSize)
		}
		if !bytes.Equal(hdr.sha[:], wantSha) {
			return fmt.Errorf("%s: sidecar mismatch: %s: archive sha256 %s != sidecar %s", archivePath, rel, ident.SHA256, hex.EncodeToString(hdr.sha[:]))
		}
	}
	return nil
}

// verifySearchSidecar loads a .sfsidx.json ride-along and compares its
// recorded source identity against the archive (size + SHA-256; mtime is
// ignored for a transported copy, the source basename is not pinned so a
// legitimately renamed shared copy does not false-mismatch).
func verifySearchSidecar(scPath string, size int64, sha256Hex string) error {
	sc, err := index.Load(scPath)
	if err != nil {
		return err
	}
	ident := sc.SourceIdentity
	if ident.Size != size {
		return fmt.Errorf("archive size %d != sidecar %d", size, ident.Size)
	}
	if ident.SHA256 != sha256Hex {
		return fmt.Errorf("archive sha256 %s != sidecar %s", sha256Hex, ident.SHA256)
	}
	return nil
}
