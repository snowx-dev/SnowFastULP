package main

// Verdict follow-up item 1B (2026-11-30 owner, option B): sfl's delete gate
// goes fail-safe UNIFORM with sfu — on a nil store or a processed-OK lookup
// failure NOTHING deletes, including the run's own sources. RED first: the
// old gate kept this run's own sources on every failure path.

import (
	"context"
	"errors"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// brokenHistoryStore fails every processed-OK lookup.
type brokenHistoryStore struct{ history.EntryStore }

func (brokenHistoryStore) LookupProcessed(context.Context, []history.Identity) (map[history.Identity]bool, error) {
	return nil, errors.New("store broken")
}

// TestVerdict1B_broken_store_refuses_own_sources: a processed-OK lookup
// failure must refuse the whole set — own sources included — matching sfu's
// processedOKAuthorized. A nil store is history being OFF (no gate to
// answer; hits are impossible then): the locked one-shot policy stands.
func TestVerdict1B_broken_store_refuses_own_sources(t *testing.T) {
	own := sflog.SourceResult{}
	hit := sflog.SourceResult{HistoryHit: true, HistoryCandidate: history.Candidate{ID: history.Identity{Hash: 1, Size: 2}}}
	if got := deleteAuthorized(brokenHistoryStore{}, []sflog.SourceResult{own, hit}); len(got) != 0 {
		t.Fatalf("lookup failure authorized %d source(s); want 0 (uniform fail-safe retain)", len(got))
	}
	if got := deleteAuthorized(nil, []sflog.SourceResult{own}); len(got) != 1 {
		t.Fatalf("history-off run must keep the locked one-shot policy for its own source, got %d", len(got))
	}
}
