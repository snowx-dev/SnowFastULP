package search_test

// Frontier-five verdict round RED tests (2026-11-30). S01/S02.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/snowx-dev/SnowFastULP/internal/index"
	"github.com/snowx-dev/SnowFastULP/internal/search"
)

// S01: after a failed chunk, the published boundary state is a ZERO
// lineAsmState, so the successor chunk treats the TAIL of the failed chunk's
// line as a fresh complete line and can emit it as a hit. RED shape: a line
// straddling a frame boundary ("alpha NEED" | "NEEDLE beta\n") where frame 1
// fails to decode must produce no hit at all — never a fabricated
// "NEEDLE beta" line from the successor.
func TestVerdictS01_FailedChunkNeighborDoesNotInventLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "failcarry.zst")
	// CRC-enabled frames: any corruption of frame 1's payload is a
	// deterministic decode failure at the checksum.
	writeConcatFramesCRC(t, path, []byte("alpha NEED"), []byte("NEEDLE beta\n"))

	sc, err := index.Build(context.Background(), path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Chunks) != 2 {
		t.Fatalf("fixture precondition: got %d indexed chunks, want 2 (one per frame)", len(sc.Chunks))
	}

	// Corrupt frame 1 in place, same length: the sidecar's chunk geometry
	// stays valid, but chunk 0 now fails to decode at search time.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var magic = []byte{0x28, 0xB5, 0x2F, 0xFD}
	frame2 := bytes.LastIndex(data, magic)
	if frame2 <= 12 {
		t.Fatalf("fixture precondition: second frame magic at %d", frame2)
	}
	data[12] ^= 0xFF // one flipped byte inside frame 1's first block → CRC failure
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	hits := collectSearchHits(t, path, sc, []byte("NEEDLE"))
	if len(hits) != 0 {
		t.Fatalf("failed chunk's successor invented a line: hits = %v", hits)
	}
}

// S02: exact fill on the LAST decoded read returns early through the H-08
// cap stop and skips the lastChunk finalization, so a matching unterminated
// tail is silently unscanned — no cap event fires and the final line is
// never counted. RED shape: one matched complete line + one matching
// unterminated tail, MaxHitsPerChunk=1: still exactly one hit, but the run
// MUST report the cap (the tail's match status is unknown) and count the
// tail line.
func TestVerdictS02_ExactFillLastReadReportsUnscannedTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "exactfill-tail.zst")
	writeBytesZST(t, path, []byte("needle one\nneedle two"))

	sc, err := index.Build(context.Background(), path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Chunks) != 1 {
		t.Fatalf("fixture precondition: got %d indexed chunks, want 1", len(sc.Chunks))
	}

	metrics := &search.Metrics{}
	capEvents := 0
	hits := runSearchCollect(t, search.Config{
		Pattern:         []byte("needle"),
		Workers:         1,
		Archives:        []string{path},
		Sidecars:        map[string]*index.Sidecar{path: sc},
		Metrics:         metrics,
		ArchiveOrd:      map[string]int{path: 0},
		MaxHitsPerChunk: 1,
		OnChunkCapped: func(archive string, chunkID, emitted int) {
			capEvents++
		},
	})
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1 (the one-hit limit is retained)", len(hits))
	}
	if capEvents != 1 {
		t.Fatalf("OnChunkCapped fired %d times, want 1 (the unterminated tail's match status is unscanned — silent incompleteness)", capEvents)
	}
	if got := metrics.LinesScanned.Load(); got != 2 {
		t.Fatalf("LinesScanned = %d, want 2 (the final unterminated line must count)", got)
	}
}

// --- helpers ---

// writeConcatFramesCRC writes len(frames) independent zstd frames (content
// checksum enabled) concatenated back to back, so corrupting any frame's
// payload deterministically fails that frame's decode.
func writeConcatFramesCRC(t *testing.T, path string, frames ...[]byte) {
	t.Helper()
	var buf bytes.Buffer
	for _, body := range frames {
		enc, err := zstd.NewWriter(&buf, zstd.WithEncoderCRC(true))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := enc.Write(body); err != nil {
			t.Fatal(err)
		}
		if err := enc.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// runSearchCollect runs search.Run, tolerating a PartialScanError, and
// returns the emitted hits.
func runSearchCollect(t *testing.T, cfg search.Config) []search.Hit {
	t.Helper()
	hitCh := make(chan search.Hit, 64)
	cfg.Hits = hitCh
	var hits []search.Hit
	done := make(chan struct{})
	go func() {
		for h := range hitCh {
			hits = append(hits, h)
		}
		close(done)
	}()
	err := search.Run(cfg)
	close(hitCh)
	<-done
	if err != nil {
		var partial *search.PartialScanError
		if !errors.As(err, &partial) {
			t.Fatalf("search.Run: %v", err)
		}
	}
	return hits
}

// collectSearchHits indexes path and runs a single-worker search for
// pattern, tolerating a partial (failed-chunk) error.
func collectSearchHits(t *testing.T, path string, sc *index.Sidecar, pattern []byte) []search.Hit {
	t.Helper()
	return runSearchCollect(t, search.Config{
		Pattern:    pattern,
		Workers:    1,
		Archives:   []string{path},
		Sidecars:   map[string]*index.Sidecar{path: sc},
		ArchiveOrd: map[string]int{path: 0},
	})
}
