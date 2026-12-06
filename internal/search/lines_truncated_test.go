package search

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/index"
)

// SFS-5: a line longer than the 4 MiB maxLineBytes cap is truncated (prefix
// force-emitted, remainder dropped to the next newline — LOCKED behavior),
// but the truncation must not be silent: Metrics.LinesTruncated counts each
// force-emitted over-long line so callers can surface that bytes were
// omitted. The suffix needle (past the cap) is lost by the locked prefix
// semantics; the telemetry is what makes that loss visible.
func TestOversizedLineSurfacesLinesTruncated(t *testing.T) {
	// One over-long line: HEAD inside the kept prefix, a needle in the
	// dropped suffix, then a plain needle line after the resync newline.
	var line []byte
	line = append(line, bytes.Repeat([]byte("x"), maxLineBytes+100)...)
	copy(line[100:], []byte("HEAD"))
	copy(line[maxLineBytes+50:], []byte("needle"))
	body := append(line, '\n')
	body = append(body, []byte("plain needle tail\n")...)

	cases := []struct {
		pattern  []byte
		wantHits []string
	}{{[]byte("HEAD"), []string{string(line[:maxLineBytes])}},
		{[]byte("needle"), []string{"plain needle tail"}}}

	runTxt := func(t *testing.T, pattern []byte, want []string) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "huge.txt")
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
		m := &Metrics{}
		hits := make(chan Hit, 8)
		err := RunTxt(TxtConfig{
			Ctx:        context.Background(),
			Pattern:    pattern,
			Workers:    1,
			Files:      []string{p},
			ArchiveOrd: map[string]int{p: 0},
			Metrics:    m,
			Hits:       hits,
		})
		close(hits)
		if err != nil {
			t.Fatalf("RunTxt(%q): %v", pattern, err)
		}
		var got []string
		for h := range hits {
			got = append(got, h.Line)
		}
		if m.LinesTruncated.Load() != 1 {
			t.Errorf("pattern %q: LinesTruncated = %d, want 1 (the over-long line)", pattern, m.LinesTruncated.Load())
		}
		if len(got) != len(want) {
			t.Fatalf("pattern %q: hits = %d (%v), want %v", pattern, len(got), got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("pattern %q: hit[%d] = %.40q…, want %.40q…", pattern, i, got[i], want[i])
			}
		}
	}

	runZst := func(t *testing.T, pattern []byte, want []string) {
		t.Helper()
		dir := t.TempDir()
		path := filepath.Join(dir, "huge.zst")
		writeZSTFile(t, path, body)
		sc, err := index.Build(context.Background(), path, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		m := &Metrics{}
		hits := make(chan Hit, 8)
		err = Run(Config{
			Pattern:    pattern,
			Workers:    1,
			Archives:   []string{path},
			Sidecars:   map[string]*index.Sidecar{path: sc},
			Metrics:    m,
			Hits:       hits,
			ArchiveOrd: map[string]int{path: 0},
		})
		close(hits)
		if err != nil {
			t.Fatalf("search.Run(%q): %v", pattern, err)
		}
		var got []string
		for h := range hits {
			got = append(got, h.Line)
		}
		if m.LinesTruncated.Load() != 1 {
			t.Errorf("pattern %q: LinesTruncated = %d, want 1 (the over-long line)", pattern, m.LinesTruncated.Load())
		}
		if len(got) != len(want) {
			t.Fatalf("pattern %q: hits = %d (%v), want %v", pattern, len(got), got, want)
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("pattern %q: hit[%d] = %.40q…, want %.40q…", pattern, i, got[i], want[i])
			}
		}
	}

	for _, tc := range cases {
		t.Run(string(tc.pattern)+"-txt", func(t *testing.T) { runTxt(t, tc.pattern, tc.wantHits) })
		t.Run(string(tc.pattern)+"-zstd", func(t *testing.T) { runZst(t, tc.pattern, tc.wantHits) })
	}
}
