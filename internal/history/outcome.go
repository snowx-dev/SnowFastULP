package history

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"time"
)

// Outcome classifies what a history entry records about an identity.
type Outcome uint8

const (
	// OutcomeCompleted means the source was processed to completion. Every
	// pre-v4 entry (outcome defaults to 0) is completed.
	OutcomeCompleted Outcome = iota
	// OutcomeRejectedSeen means the source was seen and rejected; it never
	// satisfies the completed-hit path (Lookup/Select ignore it).
	OutcomeRejectedSeen
	// OutcomeFailedSeen marks a FAILED run's record (2026-12-01 owner
	// ruling 1): it SKIPS re-runs (the anti-loop guard stays) but is
	// content-addressed — a different identity never hits it, and the
	// same-identity file re-runs only via the password-file trigger.
	// Pre-v3 failed rows (outcome=0, processed_ok=0) map to failed-seen
	// ON READ, so the harmonize contract treats every recorded failure
	// as failed-seen and no binary reads another's failure as completed.
	OutcomeFailedSeen
)

// String renders the outcome for logs and reports.
func (o Outcome) String() string {
	switch o {
	case OutcomeRejectedSeen:
		return "rejected-seen"
	case OutcomeFailedSeen:
		return "failed-seen"
	default:
		return "completed"
	}
}

// completedBit is the processed_ok column value that makes an outcome=0 row
// a genuine completed hit (owner ruling 1's skip predicate: processed_ok=1
// hits plus failed-seen rows).
const completedBit = 1

// readOutcome maps a stored row to its contract class. Legacy failed rows
// (outcome=0, processed_ok=0 — everything the pre-failed-seen writers
// recorded for a failure, including identity-only records) read as
// failed-seen, never completed: harmonize (ruling 2) requires that no
// binary reads another binary's failure as a completion.
func readOutcome(outcome Outcome, processedOK int) Outcome {
	if outcome == OutcomeCompleted && processedOK != completedBit {
		return OutcomeFailedSeen
	}
	return outcome
}

// OutcomeStore is the additive rejected-seen contract (front5 H-contract for
// cmd/sfu). It is optional: Store and EntryStore are unchanged, so sfl/sfs and
// every existing consumer need no edits; callers that classify candidates into
// {completed, rejected-seen, not-recorded} type-assert an EntryStore to
// OutcomeStore. The suggested additive-Selection-field shape was not taken —
// a Selection field would couple the shared Select path to a schema v3 store
// and change what every consumer's Selection means.
type OutcomeStore interface {
	EntryStore
	// RecordRejectedSeen persists a rejected-seen outcome for each identity.
	// It never downgrades an existing completed entry and never overwrites a
	// recorded password hash.
	RecordRejectedSeen(ctx context.Context, identities []Identity) error
	// LookupOutcomes classifies identities: a present map key carries the stored
	// outcome (completed for pre-v4 rows and all recorded entries, rejected-seen
	// where recorded so); an absent key is not-recorded.
	LookupOutcomes(ctx context.Context, identities []Identity) (map[Identity]Outcome, error)
}

var _ OutcomeStore = (*sqliteStore)(nil)

// RecordRejectedSeen persists a rejected-seen outcome that survives restarts.
// DO NOTHING on conflict: a row that already exists is either completed (must
// not be downgraded) or already rejected-seen (nothing to change), and either
// way its pw_hash must stay untouched.
func (s *sqliteStore) RecordRejectedSeen(ctx context.Context, identities []Identity) error {
	if len(identities) == 0 {
		return nil
	}
	if !s.hasOutcomes() {
		// A read-only pre-v4 store cannot hold rejected-seen rows. Write
		// attempts on a writable store are impossible (pre-v4 stores are
		// migrated on open), so this only fires on a read-only legacy open.
		return fmt.Errorf("history: store schema version %d cannot record rejected-seen outcomes", s.version)
	}
	unique := deduplicateIdentities(identities)
	return retrySQLite(func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("history: begin rejected-seen record: %w", err)
		}
		defer tx.Rollback()
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO history_entries(digest,size_bytes,completed_at,pw_hash,outcome)
VALUES(?,?,?,NULL,1) ON CONFLICT(digest,size_bytes) DO NOTHING`)
		if err != nil {
			return fmt.Errorf("history: prepare rejected-seen record: %w", err)
		}
		defer stmt.Close()
		completedAt := time.Now().Unix()
		for _, id := range unique {
			if _, err := stmt.ExecContext(ctx, encodeDigest(id.Hash), id.Size, completedAt); err != nil {
				return fmt.Errorf("history: record rejected-seen identity: %w", err)
			}
		}
		if err := stmt.Close(); err != nil {
			return fmt.Errorf("history: close rejected-seen statement: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("history: commit rejected-seen record: %w", err)
		}
		return nil
	})
}

// LookupOutcomes classifies identities into completed / rejected-seen /
// not-recorded. Pre-v4 stores have no outcome column and no rejected-seen
// rows, so every recorded identity reports completed.
func (s *sqliteStore) LookupOutcomes(ctx context.Context, identities []Identity) (map[Identity]Outcome, error) {
	outcomes := make(map[Identity]Outcome, len(identities))
	unique := deduplicateIdentities(identities)
	for start := 0; start < len(unique); start += 400 {
		end := min(start+400, len(unique))
		chunk := unique[start:end]
		predicates := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)*2)
		for i, identity := range chunk {
			predicates[i] = "(digest = ? AND size_bytes = ?)"
			args = append(args, encodeDigest(identity.Hash), identity.Size)
		}
		columns := "digest, size_bytes"
		if s.hasOutcomes() {
			// v4 stores carry the outcome class and its processed-OK
			// provenance; legacy (outcome=0, ok=0) rows map to
			// failed-seen on read (owner ruling 1).
			columns += ", processed_ok, outcome"
		}
		rows, err := s.db.QueryContext(ctx, "SELECT "+columns+" FROM history_entries WHERE "+strings.Join(predicates, " OR "), args...)
		if err != nil {
			return nil, fmt.Errorf("history: lookup outcomes: %w", err)
		}
		for rows.Next() {
			var digest []byte
			var size int64
			var outcome Outcome
			var ok int
			if s.hasOutcomes() {
				err = rows.Scan(&digest, &size, &ok, &outcome)
				outcome = readOutcome(outcome, ok)
			} else {
				err = rows.Scan(&digest, &size)
				outcome = OutcomeCompleted
			}
			if err != nil {
				rows.Close()
				return nil, fmt.Errorf("history: scan lookup outcomes: %w", err)
			}
			if len(digest) != 8 {
				rows.Close()
				return nil, fmt.Errorf("history: invalid digest length %d in database", len(digest))
			}
			outcomes[Identity{Hash: binary.BigEndian.Uint64(digest), Size: size}] = outcome
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("history: lookup outcome rows: %w", err)
		}
		if err := rows.Close(); err != nil {
			return nil, fmt.Errorf("history: close lookup outcome rows: %w", err)
		}
	}
	return outcomes, nil
}
