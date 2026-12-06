package sflog

// Fix-round tests for the findings that had no data-reachable RED trigger at
// the verify base (round report §1: 01.3, 06.1). Their tests belong with the
// fix (verify round, item 24 → fix round 2026-11-30, owner: "all recs").

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/nwaples/rardecode/v2"
)

// fix013SinkFailProcessor simulates the only data-reachable 01.3 combo (a
// sink write failure AFTER the salvageReader already converted a
// missing-volume read into EOF): it drains the wrapped reader — which sets the
// gap flag when the member's bytes cross into an absent part — then fails.
type fix013SinkFailProcessor struct{}

func (fix013SinkFailProcessor) Process(r io.Reader, _ string) ([]Credential, bool, error) {
	_, _ = io.Copy(io.Discard, r)
	return nil, false, errors.New("verdict 01.3: sink write failure")
}

func (fix013SinkFailProcessor) ProcessStream(r io.Reader, _, _ string, _ func(Credential) error) (bool, error) {
	_, _ = io.Copy(io.Discard, r)
	return false, errors.New("verdict 01.3: sink write failure")
}

// 01.3 — a nonfatal member parse error must not swallow a gap flag: when the
// salvageReader already hit the missing continuation volume, the attempt ends
// with the missing-volume error (routing to salvage classification), not by
// draining or advancing a decoder that can no longer align.
func TestFix013_gap_flag_on_nonfatal_parse_error(t *testing.T) {
	dir := t.TempDir()
	parts := buildVerdictRarSet(t, dir, "", map[string][]byte{
		"Passwords.txt": verdictCreds(300, 180_000), // spans volumes
	})
	for _, p := range parts[len(parts)-2:] {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	present := parts[:len(parts)-2]

	rc, err := rardecode.OpenReader(present[0])
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()

	var issues []Issue
	p := NewProgress()
	ec := extractCtx{
		passwords: []string{""},
		tempDir:   t.TempDir(),
		display:   present[0],
		p:         p,
		emit:      func(Credential) {},
		onIssue:   func(pi string, k IssueKind, e error) { issues = append(issues, Issue{Path: pi, Kind: k, Err: e}) },
		processor: fix013SinkFailProcessor{},
	}
	_, err = readRarVolumeStream(context.Background(), ec, rc, newCreditor(p, 1_000_000, 1), len(parts))
	if !isMissingVolume(err) {
		t.Fatalf("FIX 01.3: nonfatal parse error after a missing-volume read must end the attempt with the missing-volume error (routes to salvage); got %v", err)
	}
	found := false
	for _, is := range issues {
		if is.Kind == IssueParseError {
			found = true
		}
	}
	if !found {
		t.Errorf("FIX 01.3: the recorded parse issue must be preserved alongside the gap; issues=%+v", issues)
	}
}

// 06.1 — the engine stats path reads the sink through counts(), which returns
// scalars under the lock without snapshot()'s name rendering or row/victim
// copies. Contract: counts agrees with snapshot()'s scalar returns, non-matched
// rows and victims never enter the counts, and no row value leaves the sink.
func TestFix061_cookie_counts_without_snapshot(t *testing.T) {
	s := newCookieSink(NewCookieDomainFilter([]string{"example.com"}), NewProgress())
	matchTSV := ".example.com\tTRUE\t/\tFALSE\t1900000000\tsid\tv1\n"
	otherTSV := "other.net\tTRUE\t/\tFALSE\t1900000000\tsid\tv2\n"
	if _, m, _, _ := s.addCookieFile("/vic1/Browsers/Chrome/Default/Cookies.txt", "/vic1", 0, []byte(matchTSV), 0, "", ""); m != 1 {
		t.Fatalf("setup: matched rows = %d, want 1", m)
	}
	if _, m, _, _ := s.addCookieFile("/vic2/Browsers/Chrome/Default/Cookies.txt", "/vic2", 0, []byte(otherTSV), 0, "", ""); m != 0 {
		t.Fatalf("setup: non-matching domain counted %d matched rows", m)
	}
	files, rows, victims := s.counts()
	if files != 2 || rows != 1 || victims != 1 {
		t.Fatalf("FIX 06.1: counts() = (%d, %d, %d), want (2, 1, 1)", files, rows, victims)
	}
	// Equivalence with the full snapshot's scalar returns (the stats path may
	// not drift from what the rendered sinks would report).
	_, _, snapFiles, snapVictims := s.snapshot()
	snapRows, _, _, _ := s.snapshot()
	if snapFiles != files || snapVictims != victims || len(snapRows) != rows {
		t.Fatalf("FIX 06.1: counts() disagrees with snapshot(): (%d,%d,%d) vs (%d,%d,%d)",
			files, rows, victims, snapFiles, len(snapRows), snapVictims)
	}
	// Nil sink is a zero-value read, never a panic.
	nf, nr, nv := (*cookieSink)(nil).counts()
	if nf != 0 || nr != 0 || nv != 0 {
		t.Fatalf("nil sink counts = (%d, %d, %d), want zeros", nf, nr, nv)
	}
}
