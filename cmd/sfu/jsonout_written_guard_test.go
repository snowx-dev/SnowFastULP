package main

import (
	"bytes"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/tuistat"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// F-R2-1 (round-2 UX/sfu lanes): an interrupted run's summary claimed
// bytes.written == bytes.read while NO output file landed — the sink's staged
// write counter ticks for bytes the transactional abort then discards, so the
// frontend would misread output as existing. Written must ride the summary
// only when OutputPaths proves the commit; read stays.
func TestSFUJSONOutInterruptedSummaryOmitsWrittenWithoutCommit(t *testing.T) {
	newStop := func(committed bool) []map[string]any {
		buf := &bytes.Buffer{}
		j := &jsonOut{em: tuistat.NewEmitter(buf, time.Hour)}
		m := &ulpengine.Metrics{TotalInputBytes: 1000}
		m.Phase.Store(ulpengine.PhaseShard)
		m.BytesRead.Store(957399)
		m.BytesWritten.Store(890123) // staged sink writes, discarded on abort
		r := &ulpengine.Resolved{TotalInputs: 1000, Workers: 2, DedupWorkers: 1}
		if committed {
			r.OutputPaths = []string{"sfu_20261128_x.txt"}
		}
		j.setEngine(m, r)
		j.start()
		j.stop("interrupted", "")
		return decodeSfuJSONL(t, buf.String())
	}

	snaps := newStop(false)
	summary := snaps[len(snaps)-1]
	if summary["event"] != "summary" {
		t.Fatalf("last line = %v, want summary", summary["event"])
	}
	s, ok := summary["summary"].(map[string]any)
	if !ok {
		t.Fatalf("summary payload = %v, want an object", summary["summary"])
	}
	b, ok := s["bytes"].(map[string]any)
	if !ok || b["read"] == float64(0) {
		t.Fatalf("summary bytes = %v, want read carried", s["bytes"])
	}
	if wr, present := b["written"]; present {
		t.Fatalf("interrupted summary without commit carries written=%v — frontend misreads output as existing", wr)
	}

	snaps = newStop(true)
	summary = snaps[len(snaps)-1]
	s = summary["summary"].(map[string]any)
	b = s["bytes"].(map[string]any)
	if b["written"] != float64(890123) {
		t.Fatalf("committed summary bytes = %v, want written=890123 carried", b)
	}
}
