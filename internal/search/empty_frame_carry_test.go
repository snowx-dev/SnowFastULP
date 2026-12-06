package search_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/index"
	"github.com/snowx-dev/SnowFastULP/internal/search"
)

// Decision 2b: an archive whose final line is unterminated and whose final
// frame is EMPTY (decodes to zero bytes) must still count and emit that last
// line. Pre-fix, the per-chunk sawAny/lastNL bookkeeping reset per chunk, so
// the empty terminal chunk read nothing and the final unterminated line was
// never counted — the badge rendered "Scanned 0 lines" beside a hit.
func TestSearchCountsFinalLineBehindEmptyTerminalFrame(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tail.zst")
	// frame 1: "needle" with no trailing newline; frame 2: empty content.
	writeConcatFramesZST(t, path, []byte("needle"), nil)

	sc, err := index.Build(context.Background(), path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Chunks) != 2 {
		t.Fatalf("fixture precondition: chunks = %d, want 2 (content frame + empty terminal frame)", len(sc.Chunks))
	}
	if c := sc.Chunks[1]; c.UncompressedEnd != c.UncompressedStart {
		t.Fatalf("fixture precondition: terminal frame span = %d..%d, want zero-length", c.UncompressedStart, c.UncompressedEnd)
	}

	metrics := &search.Metrics{}
	hits := runArchiveSearchWithMetrics(t, path, sc, []byte("needle"), metrics)
	if len(hits) != 1 {
		t.Fatalf("hits = %v, want exactly the final unterminated line", hits)
	}
	if hits[0].Line != "needle" {
		t.Fatalf("hit line = %q, want %q", hits[0].Line, "needle")
	}
	if hits[0].ChunkID != 1 {
		t.Fatalf("hit chunk = %d, want 1 (the empty terminal frame flushes the carried line)", hits[0].ChunkID)
	}
	if got := metrics.LinesScanned.Load(); got != 1 {
		t.Fatalf("LinesScanned = %d, want 1 (the final unterminated line must survive the empty terminal frame)", got)
	}
}

func runArchiveSearchWithMetrics(t *testing.T, path string, sc *index.Sidecar, pattern []byte, metrics *search.Metrics) []search.Hit {
	t.Helper()
	hitCh := make(chan search.Hit, 64)
	var hits []search.Hit
	done := make(chan struct{})
	go func() {
		for h := range hitCh {
			hits = append(hits, h)
		}
		close(done)
	}()
	err := search.Run(search.Config{
		Pattern:    pattern,
		Workers:    1,
		Archives:   []string{path},
		Sidecars:   map[string]*index.Sidecar{path: sc},
		Metrics:    metrics,
		Hits:       hitCh,
		ArchiveOrd: map[string]int{path: 0},
	})
	close(hitCh)
	<-done
	if err != nil {
		t.Fatalf("search.Run: %v", err)
	}
	return hits
}
