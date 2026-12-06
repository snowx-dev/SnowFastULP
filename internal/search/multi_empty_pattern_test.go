package search_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/index"
	"github.com/snowx-dev/SnowFastULP/internal/search"
)

// SFS-10: NewMultiMatcher skips empty input patterns, but EachMatch reports
// ORIGINAL pattern indices (patternLen is indexed by original idx) while
// numPatterns counts only the non-empty survivors. multiPatternRegion sized
// its per-pattern bookkeeping by numPatterns, so a pattern after a skipped
// empty one indexed out of bounds and panicked the scan.
func TestMultiMatcherSkippedEmptyPatternDoesNotPanic(t *testing.T) {
	// pattern 0 is empty (skipped); pattern 1 carries the needle.
	matcher := search.NewMultiMatcher([][]byte{nil, []byte("needle")})
	if matcher.NumPatterns() != 1 {
		t.Fatalf("NumPatterns = %d, want 1 (semantics unchanged)", matcher.NumPatterns())
	}

	t.Run("txt", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "multi.txt")
		if err := os.WriteFile(p, []byte("needle line\nplain line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		hits := make(chan search.Hit, 8)
		err := search.RunTxt(search.TxtConfig{
			Ctx:          context.Background(),
			Pattern:      nil,
			MultiMatcher: matcher,
			Workers:      1,
			Files:        []string{p},
			ArchiveOrd:   map[string]int{p: 0},
			Hits:         hits,
		})
		close(hits)
		if err != nil {
			t.Fatalf("RunTxt: %v", err)
		}
		var got []search.Hit
		for h := range hits {
			got = append(got, h)
		}
		if len(got) != 1 {
			t.Fatalf("hits = %v, want exactly 1", got)
		}
		if got[0].PatternIdx != 1 {
			t.Fatalf("PatternIdx = %d, want 1 (original index of the surviving pattern)", got[0].PatternIdx)
		}
	})

	t.Run("zstd", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "multi.zst")
		writeMultiFrameZST(t, path, []byte("needle line\nplain line\n"))
		sc, err := index.Build(context.Background(), path, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		hits := make(chan search.Hit, 8)
		err = search.Run(search.Config{
			Pattern:      nil,
			MultiMatcher: matcher,
			Workers:      1,
			Archives:     []string{path},
			Sidecars:     map[string]*index.Sidecar{path: sc},
			Hits:         hits,
			ArchiveOrd:   map[string]int{path: 0},
		})
		close(hits)
		if err != nil {
			t.Fatalf("search.Run: %v", err)
		}
		var got []search.Hit
		for h := range hits {
			got = append(got, h)
		}
		if len(got) != 1 {
			t.Fatalf("hits = %v, want exactly 1", got)
		}
		if got[0].PatternIdx != 1 {
			t.Fatalf("PatternIdx = %d, want 1 (original index of the surviving pattern)", got[0].PatternIdx)
		}
	})
}
