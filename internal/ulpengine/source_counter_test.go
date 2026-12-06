package ulpengine

// Per-source line counters (park/mixed issues detail, 2026-12-03 owner
// round): every source's read counter sums to the run-wide LinesRead, and a
// source's reject-tag counters always sum to its rejected total. Driven
// through the REAL Run on both parse paths (bucketed + fast path) with a
// clean input, an all-malformed input, a tagged-reject (password>64) input
// and a zero-byte input.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func writeSrcCounterFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSourceLineStatsPerSourceCounters(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fastPath bool
	}{
		{"bucketed", false},
		{"fastpath", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			clean := writeSrcCounterFile(t, d, "clean.txt",
				"https://site-a.example:alpha:secret-one\n"+
					"https://site-b.example:beta:secret-two\n"+
					"\n") // trailing blank: counted by NEITHER counter
			bad := writeSrcCounterFile(t, d, "bad.txt",
				"garbage line one\ngarbage line two\n")
			long := writeSrcCounterFile(t, d, "long.txt",
				"https://site-c.example:user:"+string(make([]byte, 65))+"\n") // >64-char password → tagged reject
			empty := writeSrcCounterFile(t, d, "empty.txt", "")

			cfg := Config{
				Inputs:       []string{clean, bad, long, empty},
				Output:       filepath.Join(d, "out.txt"),
				TempDir:      filepath.Join(d, "shards"),
				Workers:      2,
				DedupWorkers: 2,
				Buckets:      8,
				ChunkBytes:   1 << 20,
				FastPathOff:  !tc.fastPath,
			}
			r, err := Resolve(cfg)
			if err != nil {
				t.Fatal(err)
			}
			r.UseFastPath = tc.fastPath // force the path deterministically
			m := &Metrics{TotalInputBytes: r.TotalInputs}
			if err := Run(context.Background(), r, m); err != nil {
				t.Fatal(err)
			}

			statsFor := func(p string) (SourceLineStats, bool) {
				key, err := filepath.Abs(p)
				if err != nil {
					t.Fatalf("abs %s: %v", p, err)
				}
				return m.SourceLineStats(filepath.Clean(key))
			}

			// Clean: 2 read, none rejected.
			cs, ok := statsFor(clean)
			if !ok {
				t.Fatal("clean source has no parse evidence")
			}
			if cs.Read != 2 || cs.Rejected != 0 {
				t.Fatalf("clean source = %+v, want read 2 rejected 0", cs)
			}
			// All-malformed: 2 read, 2 malformed — the SourceAllRejected
			// verdict class the park records.
			bs, ok := statsFor(bad)
			if !ok {
				t.Fatal("malformed source has no parse evidence")
			}
			if bs.Read != 2 || bs.Malformed != 2 || bs.Rejected != 2 {
				t.Fatalf("malformed source = %+v, want read 2 rejected 2 (malformed)", bs)
			}
			if !m.SourceAllRejected(mustAbs(t, bad)) {
				t.Fatal("malformed source must be all-rejected")
			}
			// Tagged (password>64): one read, one tagged reject.
			ls, ok := statsFor(long)
			if !ok {
				t.Fatal("tagged source has no parse evidence")
			}
			if ls.Read != 1 || ls.Tagged != 1 || ls.Rejected != 1 {
				t.Fatalf("tagged source = %+v, want read 1 rejected 1 (tagged)", ls)
			}
			// Zero-byte: never parsed — either no evidence entry or an
			// all-zero one; either way never all-rejected (it records
			// completed, like a mixed batch's lineless member).
			if st, ok := statsFor(empty); ok && (st.Read != 0 || st.Rejected != 0) {
				t.Fatalf("zero-byte source = %+v, want all-zero counters", st)
			}
			if m.SourceAllRejected(mustAbs(t, empty)) {
				t.Fatal("zero-byte source must never classify all-rejected")
			}
			// Additivity: per-source reads sum to the run-wide LinesRead
			// (blanks and empty files excluded on BOTH sides).
			var sum int64
			for _, p := range []string{clean, bad, long, empty} {
				if st, ok := statsFor(p); ok {
					sum += st.Read
				}
			}
			if want := m.LinesRead.Load(); sum != want {
				t.Fatalf("per-source read sum = %d, want run-wide LinesRead %d", sum, want)
			}
		})
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	key, err := filepath.Abs(p)
	if err != nil {
		t.Fatalf("abs: %v", err)
	}
	return filepath.Clean(key)
}
