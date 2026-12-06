package search

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/index"

	"github.com/klauspost/compress/zstd"
)

// writeFramesZST writes one .zst of len(frames) INDEPENDENT concatenated
// frames (each frame its own stream) — the multi-frame archive shape.
func writeFramesZST(t *testing.T, path string, frames ...[]byte) {
	t.Helper()
	var buf bytes.Buffer
	for _, body := range frames {
		enc, err := zstd.NewWriter(&buf)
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

// SFS-4 (RED): a capped chunk must never publish its partial-line assembler
// state across unconsumed compressed data. Pre-fix, the cap early-return
// handed the pending carry (A×4092) to the next frame's chunk, whose first
// line joined it into a fabricated "A×4092B" line never present in the
// archive — and OMITTED-ORIGINAL, inside the unread remainder, never
// surfaced. Post-fix the next chunk gets a resync state: it drops its head
// through its first real newline (conservative loss of "B", already beyond
// the cap's declared-incomplete point) and re-aligns — "SECOND", a complete
// line after the resync newline, is emitted correctly.
func TestCappedChunkPublishesResyncNotPartialCarry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "capped.zst")
	frame1 := append(append([]byte("hit\n"), bytes.Repeat([]byte("A"), 4092)...), []byte("OMITTED-ORIGINAL\n")...)
	frame2 := []byte("B\nSECOND\n")
	writeFramesZST(t, path, frame1, frame2)

	sc, err := index.Build(context.Background(), path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Chunks) != 2 {
		t.Fatalf("fixture precondition: chunks = %d, want 2 (one per frame)", len(sc.Chunks))
	}

	hitCh := make(chan Hit, 16)
	var capEvents int32
	err = Run(Config{
		MatchAll:        true,
		DecodeStep:      4096,
		MaxHitsPerChunk: 1,
		Workers:         1,
		Archives:        []string{path},
		Sidecars:        map[string]*index.Sidecar{path: sc},
		Hits:            hitCh,
		ArchiveOrd:      map[string]int{path: 0},
		OnChunkCapped: func(archive string, chunkID, emitted int) {
			atomic.AddInt32(&capEvents, 1)
		},
	})
	close(hitCh)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var got []string
	for h := range hitCh {
		got = append(got, h.Line)
	}

	fabricated := string(bytes.Repeat([]byte("A"), 4092)) + "B"
	for _, line := range got {
		if line == fabricated {
			t.Fatalf("synthetic line emitted: 4092×A+B (stale carry joined across the capped chunk's unread remainder); all hits = %q", got)
		}
	}
	want := []string{"hit", "SECOND"}
	if len(got) != len(want) {
		t.Fatalf("hits = %d (%v), want %v", len(got), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hit[%d] = %q, want %q (all hits = %v)", i, got[i], want[i], got)
		}
	}
	if capEvents != 1 {
		t.Fatalf("OnChunkCapped fired %d times, want exactly 1 (chunk 0 capped; cap classification unchanged)", capEvents)
	}
}

// Invariant lock for the SFS-4 fix's fully-consumed branch (green before AND
// after — it pins that the resync only replaces the state when the chunk was
// genuinely left unconsumed): a cap return that consumed the whole chunk is a
// clean scan (H-08: capped stays false) and its assembler state stays exact —
// the next chunk's handoff joins normally.
func TestCappedFullyConsumedChunkPublishesExactCarry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "exact.zst")
	writeFramesZST(t, path, []byte("needle one\nneedle two\n"), []byte("tail needle"))

	sc, err := index.Build(context.Background(), path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Chunks) != 2 {
		t.Fatalf("fixture precondition: chunks = %d, want 2", len(sc.Chunks))
	}

	hitCh := make(chan Hit, 16)
	var capEvents int32
	err = Run(Config{
		Pattern:         []byte("needle"),
		MaxHitsPerChunk: 2,
		Workers:         1,
		Archives:        []string{path},
		Sidecars:        map[string]*index.Sidecar{path: sc},
		Hits:            hitCh,
		ArchiveOrd:      map[string]int{path: 0},
		OnChunkCapped: func(archive string, chunkID, emitted int) {
			atomic.AddInt32(&capEvents, 1)
		},
	})
	close(hitCh)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var got []string
	for h := range hitCh {
		got = append(got, h.Line)
	}
	want := []string{"needle one", "needle two", "tail needle"}
	if len(got) != len(want) {
		t.Fatalf("hits = %d (%v), want %v", len(got), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hit[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if capEvents != 0 {
		t.Fatalf("OnChunkCapped fired %d times, want 0 (both chunks fully consumed at their caps)", capEvents)
	}
}
