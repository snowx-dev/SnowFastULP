package search_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/index"
	"github.com/snowx-dev/SnowFastULP/internal/search"
)

// The badge Scanned row renders Metrics.LinesScanned, so every scan path must
// feed it — the TXT path included — and a final line WITHOUT a trailing
// newline must still count as a line on BOTH paths, so a .zst archive and the
// identical content as .txt report the same Scanned.
func TestRunTxtCountsScannedLines(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want int64
	}{
		{"trailing-newline", []byte("a\nb\nc\n"), 3},
		{"unterminated-final-line", []byte("a\nb\nc"), 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), tc.name+".txt")
			if err := os.WriteFile(p, tc.data, 0o644); err != nil {
				t.Fatal(err)
			}
			metrics := &search.Metrics{}
			hitCh := make(chan search.Hit, 4)
			err := search.RunTxt(search.TxtConfig{
				Pattern:    []byte("c"),
				Workers:    1,
				Files:      []string{p},
				ArchiveOrd: map[string]int{p: 0},
				Metrics:    metrics,
				Hits:       hitCh,
			})
			close(hitCh)
			if err != nil {
				t.Fatal(err)
			}
			if got := metrics.LinesScanned.Load(); got != tc.want {
				t.Errorf("LinesScanned = %d, want %d", got, tc.want)
			}
		})
	}
}

// ZST mirror of the TXT pins: the per-chunk newline count plus the final
// unterminated line must equal the TXT total for identical content.
func TestSearchCountsScannedLinesFinalUnterminated(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want int64
	}{
		{"trailing-newline", []byte("aa\nneedle\nbb\n"), 3},
		{"unterminated-final-line", []byte("aa\nneedle\nbb"), 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tc.name+".zst")
			writeMultiFrameZST(t, path, tc.data)
			sc, err := index.Build(context.Background(), path, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			metrics := &search.Metrics{}
			hitCh := make(chan search.Hit, 4)
			err = search.Run(search.Config{
				Pattern:    []byte("needle"),
				Workers:    1,
				Archives:   []string{path},
				Sidecars:   map[string]*index.Sidecar{path: sc},
				Metrics:    metrics,
				Hits:       hitCh,
				ArchiveOrd: map[string]int{path: 0},
			})
			close(hitCh)
			if err != nil {
				t.Fatal(err)
			}
			if got := metrics.LinesScanned.Load(); got != tc.want {
				t.Errorf("LinesScanned = %d, want %d", got, tc.want)
			}
		})
	}
}
