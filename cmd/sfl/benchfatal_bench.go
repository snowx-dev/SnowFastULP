//go:build snowfast_bench

// Test-only mid-run fatal trigger for the qa-bench fatal-arm scenarios
// (item 119 row 8). SNOWFAST_TEST_SFL_FATAL_PHASE selects one phase from the
// FIXED enum {"prep", "ingest", "finalize", "recap"} — documented in the
// round report (qa-bench-fixes/impl-display.md); any other value panics so
// the enum cannot widen silently. Production builds never compile this file,
// so no os.Getenv read exists in a normal build.

package main

import (
	"os"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

const benchFatalPhaseEnv = "SNOWFAST_TEST_SFL_FATAL_PHASE"

// benchTagged is true only in the tagged build; the stub no-op test skips on it.
const benchTagged = true

// benchFatalPhases is the fixed enum; extend it only together with the call
// sites in run() and the round report.
var benchFatalPhases = map[string]bool{
	"prep":     true,
	"ingest":   true,
	"finalize": true,
	"recap":    true,
}

// Read ONCE (package var, not per-call): the phase is fixed for the process.
var benchFatalPhase = os.Getenv(benchFatalPhaseEnv)

func init() {
	if benchFatalPhase != "" && !benchFatalPhases[benchFatalPhase] {
		panic("sfl benchfatal: unknown " + benchFatalPhaseEnv + " value " +
			benchFatalPhase + " (fixed enum: prep, ingest, finalize, recap)")
	}
}

// benchFatal fatalf's mid-run when phase matches the injected phase. An
// unknown phase argument panics: the enum cannot widen silently.
func benchFatal(phase string) {
	if !benchFatalPhases[phase] {
		panic("sfl benchfatal: unknown phase " + phase +
			" (fixed enum: prep, ingest, finalize, recap)")
	}
	if benchFatalPhase == phase {
		fatalf("bench: injected fatal at phase %s", phase)
	}
}

// benchFatalArmIngest arms the ingest-phase watcher: it fires on the FIRST
// recorded result (the engine's own Progress counters — an observed
// condition, never a timer) and exits when RunPrepared returns (done closed)
// or once it fired. No-op unless the injected phase is "ingest".
func benchFatalArmIngest(prog *sflog.Progress, done <-chan struct{}) {
	if benchFatalPhase != "ingest" {
		return
	}
	go func() {
		for {
			select {
			case <-done:
				return
			default:
			}
			if prog.Emitted() > 0 || prog.Archives() > 0 {
				benchFatal("ingest")
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
}
