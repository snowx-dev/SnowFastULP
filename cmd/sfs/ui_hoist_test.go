package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/index"
	"github.com/snowx-dev/SnowFastULP/internal/search"
)

// Issue (hoist-statsstartup): `sfs "x" -stats` sat silent for almost a minute
// before the live stats screen came up, because main() pre-computes
// indexBytesTotal with one index.ArchiveSize call (real file open + footer
// seek) per archive BEFORE runUI ever launches.
//
// The fix re-homes the zst denominator measurement into run(), after the alt
// screen (runUI) is up, updating metrics.IndexBytesTotal live. The contract
// pin: a zst run whose caller supplies NO pre-computed total still ends with
// a non-zero IndexBytesTotal — run() measured the denominator itself.
//
// RED on the old shape: run() only ever stored cfg.indexBytesTotal, so a
// zero pre-computed total stayed zero and this test failed.
func TestRunZstMeasuresIndexTotalAfterUIScreen(t *testing.T) {
	dir := t.TempDir()
	arch := filepath.Join(dir, "sample.zst")
	writeZST(t, arch, []byte("example.com:user@example.com:needle\n"))

	if _, err := index.Build(context.Background(), arch, nil, nil); err != nil {
		t.Fatal(err)
	}

	metrics := &search.Metrics{}
	err := run(context.Background(), runConfig{
		root:     dir,
		pattern:  "needle",
		archives: []string{arch},
		workers:  1,
		started:  time.Now(),
		metrics:  metrics,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := metrics.IndexBytesTotal.Load(); got <= 0 {
		t.Fatalf("zst run with no pre-computed total left IndexBytesTotal=%d; run() must measure the denominator itself (after the screen is up)", got)
	}
}

// Ordering instrument: the live per-archive size measurement must happen
// strictly AFTER runUI is launched inside run — that is the whole point of
// the hoist (the screen must be up while the crawl runs). Asserted by the
// probe hooks, not wall-clock.
func TestRunZstSizesMeasuredAfterUILaunch(t *testing.T) {
	dir := t.TempDir()
	arch := filepath.Join(dir, "sample.zst")
	writeZST(t, arch, []byte("example.com:user@example.com:needle\n"))

	if _, err := index.Build(context.Background(), arch, nil, nil); err != nil {
		t.Fatal(err)
	}

	var uiLaunched bool
	var order []string
	prevUI := uiLaunchedProbe
	prevSize := indexSizeProbe
	defer func() {
		uiLaunchedProbe = prevUI
		indexSizeProbe = prevSize
	}()
	uiLaunchedProbe = func() {
		uiLaunched = true
		order = append(order, "ui")
	}
	indexSizeProbe = func(string) {
		if !uiLaunched {
			order = append(order, "sizes_before_ui")
		}
		order = append(order, "size")
	}
	metrics := &search.Metrics{}
	err := run(context.Background(), runConfig{
		root:     dir,
		pattern:  "needle",
		archives: []string{arch},
		workers:  1,
		started:  time.Now(),
		metrics:  metrics,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range order {
		if ev == "sizes_before_ui" {
			t.Fatalf("a per-archive size measurement ran BEFORE runUI launched (order %v)", order)
		}
	}
	if len(order) == 0 || order[0] != "ui" {
		t.Fatalf("ordering probe did not observe the ui-launch event first: %v", order)
	}
}
