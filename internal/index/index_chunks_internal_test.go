package index

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/searchidx"

	"github.com/klauspost/compress/zstd"
)

// validateChunks: gaps between compressed offsets are legal (skippable frames
// are not recorded as chunks); overlaps, unordered offsets, non-contiguous or
// non-zero-based uncompressed coverage, NEGATIVE uncompressed spans, and
// out-of-sequence IDs are all rejected. Zero-length uncompressed spans are
// ACCEPTED (decision 2a): a valid zstd encoding of empty content is exactly
// one such frame, and rejecting it forced a rebuild of a fresh sidecar on
// every run.
func TestValidateChunksAcceptsGaps(t *testing.T) {
	sc := &Sidecar{Chunks: []Chunk{
		{ChunkID: 0, CompressedOffset: 0, CompressedSize: 16, UncompressedStart: 0, UncompressedEnd: 100},
		{ChunkID: 1, CompressedOffset: 40, CompressedSize: 16, UncompressedStart: 100, UncompressedEnd: 220},
	}}
	if err := validateChunks(sc); err != nil {
		t.Fatalf("gap between chunks must be accepted: %v", err)
	}
}

// Zero-length spans are accepted anywhere in the map (decision 2a): an empty
// first frame, an empty frame between content frames, and an empty terminal
// frame are all structurally valid concatenated-zstd shapes.
func TestValidateChunksAcceptsEmptyFrameSpans(t *testing.T) {
	sc := &Sidecar{Chunks: []Chunk{
		{ChunkID: 0, CompressedOffset: 0, CompressedSize: 16, UncompressedStart: 0, UncompressedEnd: 0},
		{ChunkID: 1, CompressedOffset: 16, CompressedSize: 16, UncompressedStart: 0, UncompressedEnd: 100},
		{ChunkID: 2, CompressedOffset: 40, CompressedSize: 16, UncompressedStart: 100, UncompressedEnd: 100},
		{ChunkID: 3, CompressedOffset: 64, CompressedSize: 16, UncompressedStart: 100, UncompressedEnd: 220},
	}}
	if err := validateChunks(sc); err != nil {
		t.Fatalf("zero-length uncompressed span must be accepted: %v", err)
	}
}

func TestValidateChunksRejectsBrokenMaps(t *testing.T) {
	valid := []Chunk{
		{ChunkID: 0, CompressedOffset: 0, CompressedSize: 16, UncompressedStart: 0, UncompressedEnd: 100},
		{ChunkID: 1, CompressedOffset: 16, CompressedSize: 16, UncompressedStart: 100, UncompressedEnd: 220},
	}
	for _, tc := range []struct {
		name  string
		chunk Chunk
		index int // position to replace
	}{
		{"compressed overlap", Chunk{ChunkID: 1, CompressedOffset: 8, CompressedSize: 16, UncompressedStart: 100, UncompressedEnd: 220}, 1},
		{"unordered offsets", Chunk{ChunkID: 1, CompressedOffset: -1, CompressedSize: 16, UncompressedStart: 100, UncompressedEnd: 220}, 1},
		{"non-contiguous coverage", Chunk{ChunkID: 1, CompressedOffset: 16, CompressedSize: 16, UncompressedStart: 120, UncompressedEnd: 220}, 1},
		{"negative uncompressed span", Chunk{ChunkID: 1, CompressedOffset: 16, CompressedSize: 16, UncompressedStart: 100, UncompressedEnd: 99}, 1},
		{"out-of-sequence id", Chunk{ChunkID: 3, CompressedOffset: 16, CompressedSize: 16, UncompressedStart: 100, UncompressedEnd: 220}, 1},
		{"zero compressed size", Chunk{ChunkID: 1, CompressedOffset: 16, CompressedSize: 0, UncompressedStart: 100, UncompressedEnd: 220}, 1},
		{"non-zero first start", Chunk{ChunkID: 0, CompressedOffset: 0, CompressedSize: 16, UncompressedStart: 4, UncompressedEnd: 100}, 0},
	} {
		chunks := append([]Chunk(nil), valid...)
		chunks[tc.index] = tc.chunk
		if err := validateChunks(&Sidecar{Chunks: chunks}); err == nil {
			t.Fatalf("%s: validateChunks accepted a broken map", tc.name)
		}
	}
}

// End-to-end (decision 2a): a valid zstd encoding of empty content — one
// frame that decodes to zero uncompressed bytes — must build a LOADABLE
// sidecar. Pre-fix, Load rejected the zero-length span, so Ensure rebuilt a
// fresh, correct sidecar on every run.
func TestBuildLoadEmptyFrameArchive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.zst")
	var buf bytes.Buffer
	enc, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	sc, err := Build(context.Background(), path, nil, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(sc.Chunks) != 1 {
		t.Fatalf("chunks = %d, want 1 (the empty frame records as a chunk)", len(sc.Chunks))
	}
	if c := sc.Chunks[0]; c.UncompressedEnd != c.UncompressedStart {
		t.Fatalf("empty frame span = %d..%d, want zero-length", c.UncompressedStart, c.UncompressedEnd)
	}

	if _, err := Load(searchidx.WriteSidecarPath(path)); err != nil {
		t.Fatalf("Load of a fresh empty-frame sidecar: %v", err)
	}

	_, meta, err := Ensure(context.Background(), path, nil, nil)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if meta.Action != EnsureActionLoad {
		t.Fatalf("action = %q, want %q (no rebuild loop on a fresh sidecar)", meta.Action, EnsureActionLoad)
	}
}
