package main

// Unit pins for the park-class vocabulary and rendering (monitor-exit4-park,
// 2026-12-03). These reference the NEW symbols (monitorNotULPFormat,
// runResult.linesRead/linesAccepted, monitorFailure.render) — at the pre-fix
// tip this file does not compile ("unknown field linesRead"), which is the
// documented compile-level RED; the behavioral RED lives in
// monitor_park_test.go, written against existing API only.

import (
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

// TestMonitorNotULPReasonRender: the park class renders the parameterized
// reason; every legacy class renders its static String() unchanged.
func TestMonitorNotULPReasonRender(t *testing.T) {
	if got := monitorNotULPFormat.render(302740); got != "not ULP format (0/302740 lines parsed)" {
		t.Fatalf("park render = %q", got)
	}
	if got := monitorNotULPFormat.render(3); got != "not ULP format (0/3 lines parsed)" {
		t.Fatalf("park render(3) = %q", got)
	}
	for _, f := range []monitorFailure{monitorNoFailure, monitorRunError, monitorNoLines, monitorHistoryError} {
		if got := f.render(3); got != f.String() {
			t.Fatalf("legacy %d render = %q, want String() %q", f, got, f.String())
		}
	}
	if got := monitorNotULPFormat.String(); got != "not ULP format" {
		t.Fatalf("park String() = %q", got)
	}
}

// TestMonitorParkReasonCarriesExitFour: the park class is reachable only
// through exit 4 — an exit-1 arm with read evidence (impossible through the
// real producers, but a future one must stay in the retry class) keeps the
// legacy reason.
func TestMonitorParkReasonCarriesExitFour(t *testing.T) {
	res := runResult{exit: exitcode.Error, linesRead: 9, linesAccepted: 0}
	if got := res.monitorReason(); got != monitorRunError {
		t.Fatalf("exit-1 with read evidence classified %v, want monitorRunError", got)
	}
}

// TestMemberRejectDetailFragment: the issues-line counters fragment lists
// lines-read, parsed, rejected and the nonzero reject classes in fixed
// order; zero classes are omitted.
func TestMemberRejectDetailFragment(t *testing.T) {
	st := sourceStatsForTest(302740, 302740, 0, 0, 0)
	want := "lines-read=302740 parsed=0 rejected=302740 malformed=302740"
	if got := memberRejectDetail(st); got != want {
		t.Fatalf("detail = %q, want %q", got, want)
	}
	mixed := sourceStatsForTest(100, 4, 3, 1, 2)
	wantMixed := "lines-read=100 parsed=90 rejected=10 malformed=4 too-long=3 password>64=1 unrepresentable=2"
	if got := memberRejectDetail(mixed); got != wantMixed {
		t.Fatalf("mixed detail = %q, want %q", got, wantMixed)
	}
}

func sourceStatsForTest(read, malformed, tooLong, tagged, unrepresentable int64) ulpengine.SourceLineStats {
	return ulpengine.SourceLineStats{
		Read:            read,
		Rejected:        malformed + tooLong + tagged + unrepresentable,
		Malformed:       malformed,
		TooLong:         tooLong,
		Tagged:          tagged,
		Unrepresentable: unrepresentable,
	}
}
