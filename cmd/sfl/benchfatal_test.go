package main

import (
	"os"
	"strings"
	"testing"
)

// TestBenchFatalStubIsNoOp pins the normal-build stubs (item 119 row 8): the
// untagged benchFatal and benchFatalArmIngest are empty-bodied no-ops — every
// enum phase AND an unknown phase must be inert (no panic, no exit).
func TestBenchFatalStubIsNoOp(t *testing.T) {
	if benchTagged {
		t.Skip("stub shape is untagged-only; the tagged build's real benchFatal panics on a bogus phase by design")
	}
	for _, phase := range []string{"prep", "ingest", "finalize", "recap", "bogus", ""} {
		benchFatal(phase) // must not panic or exit
	}
	benchFatalArmIngest(nil, make(chan struct{}))
}

// TestBenchFatalCallSitesPinEnum pins the four call sites in run() to the
// FIXED enum {prep, ingest, finalize, recap} — the enum cannot widen silently
// because each phase appears at exactly its named site.
func TestBenchFatalCallSitesPinEnum(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	code := string(src)
	for _, phase := range []string{"prep", "finalize", "recap"} {
		if !strings.Contains(code, `benchFatal("`+phase+`")`) {
			t.Fatalf("run() is missing the %q benchFatal call site", phase)
		}
	}
	// The ingest arm is the watcher goroutine armed at the RunPrepared call
	// site — it fires on the first recorded result, not synchronously.
	if !strings.Contains(code, "benchFatalArmIngest(prog, ingestBenchDone)") {
		t.Fatalf("run() is missing the ingest benchFatal arm at the RunPrepared call site")
	}
	// 3 direct sites (prep/finalize/recap) + 1 arm site (ingest).
	if n := strings.Count(code, `benchFatal("`) + strings.Count(code, `benchFatalArmIngest(`); n != 4 {
		t.Fatalf("unexpected benchFatal call-site count in run(): %d, want 4", n)
	}
}
