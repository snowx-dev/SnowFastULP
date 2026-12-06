package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/snowx-dev/SnowFastULP/internal/durablefs"
	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
	"github.com/snowx-dev/SnowFastULP/internal/tuibar"
)

var syncHistoryOutputs = durablefs.SyncPaths

// newSflHistoryBar builds the one-line history progress bar with sfl's
// palette. A nil writer — non-TTY stderr, -no-tui, or a legacy console —
// yields a silent no-op bar, so pipes and logs never receive \r junk.
//
// Both the checking phase (before the monitor starts) and the validating
// phase (after the monitor has been torn down) render through this bar.
func newSflHistoryBar(w io.Writer, phase string) *tuibar.Bar {
	if w == nil {
		return nil
	}
	return tuibar.New(w, tuibar.Style{
		Label: sflLabelStyle,
		Muted: sflMutedStyle,
		Count: sflCountStyle,
		Byte:  sflByteStyle,
		Bar:   gradientBar,
		Bytes: formatBytes,
		Rate: func(bps float64) string {
			if bps <= 0 {
				return "0B/s"
			}
			return formatBytes(int64(bps)) + "/s"
		},
	}, "history · "+phase, termWidthFull)
}

func commitHistory(ctx context.Context, store history.EntryStore, results []sflog.SourceResult, pwHashes map[string]*[sha256.Size]byte, dryRun bool, progressWriter io.Writer, outputPaths ...string) error {
	if dryRun || store == nil {
		return nil
	}
	if _, disabled := history.IsDisabled(store); disabled {
		// PER-RUN fail-open: a disabled history records nothing and runs no
		// validating pass (no history interaction at all for this run).
		return nil
	}
	if err := syncHistoryOutputs(outputPaths); err != nil {
		return fmt.Errorf("sync outputs before history record: %w", err)
	}
	candidates := make([]history.Candidate, 0, len(results))
	entries := make(map[history.Identity]history.Entry, len(results))
	for _, result := range results {
		// A still-downloading deferral (2026-12-01 owner ruling) rides a
		// stale prepare-time candidate: its file changed mid-run, so
		// validating it would abort the WHOLE commit (ValidateAllContext
		// returns on the first changed candidate) and strand healthy
		// siblings unrecorded with a 'history error' row. The deferred
		// unit's HistoryComplete is false, so it is not recordable either;
		// it re-approves next poll.
		if result.DownloadDeferred {
			continue
		}
		if len(result.HistoryCandidate.Paths) == 0 {
			continue
		}
		candidates = append(candidates, result.HistoryCandidate)
		if historyRecordable(result) {
			id := result.HistoryCandidate.ID
			hash := pwHashes[result.Path]
			// Harmonize class (owner ruling 2): a success completes, a
			// failure records failed-seen, and the M01-equivalent lane
			// (parse ran, every line rejected) records rejected-seen —
			// never completed. A rejected-seen record is never deletable
			// (sfu's contract): the processed-OK bit stays 0 there even
			// though the parse itself "succeeded".
			class, deletable := history.OutcomeCompleted, result.OK
			switch {
			case result.AllGateRejected:
				class = history.OutcomeRejectedSeen
				deletable = false
			case !result.OK:
				class = history.OutcomeFailedSeen
			}
			// Identical copies share a row. Don't let a copy with a
			// password miss override one that needed no retry. The
			// processed-OK bit records the winning copy's own outcome
			// (rec 1): it is what later authorizes -del deletion of a
			// history hit.
			if old, exists := entries[id]; !exists || old.PasswordHash != nil {
				entries[id] = history.Entry{PasswordHash: hash, ProcessedOK: deletable, Outcome: class}
			}
		}
	}
	// The validating pass re-fingerprints every source (sampled head+tail,
	// sub-second); surface it on the one-line
	// bar (the monitor is down by here) and make it cancellable so Ctrl-C
	// never hangs the record.
	var total int64
	for _, candidate := range candidates {
		total += candidate.ID.Size
	}
	bar := newSflHistoryBar(progressWriter, "validating")
	defer bar.Finish()
	seq := bar.SeqProgress(len(candidates), total)
	if err := history.ValidateAllContext(ctx, candidates, seq); err != nil {
		return fmt.Errorf("history validation after output commit: %w", err)
	}
	bar.Update(len(candidates), len(candidates), total, total)
	if err := store.RecordEntries(ctx, entries); err != nil {
		return fmt.Errorf("history record after output commit: %w", err)
	}
	return nil
}

// openHistoryStore opens the run's history store, failing OPEN (owner
// contract, qa-bench item 119 row 1): an unusable database (corrupt file,
// read-only file or parent) is never fatal — the caller receives the
// history.Disabled sentinel for the whole run (PER-RUN: no dedup, no record,
// no retry) and the database file itself is left untouched. The nil store
// (dry-run open of a database that does not exist yet) keeps its meaning:
// nothing has ever been recorded, not a disabled history.
func openHistoryStore(path string, dryRun bool) (history.EntryStore, error) {
	store, err := history.OpenFailOpen(path, dryRun)
	if err != nil {
		return &history.Disabled{Err: err}, nil
	}
	entryStore, _ := store.(history.EntryStore)
	return entryStore, nil
}

func historyRecordable(result sflog.SourceResult) bool {
	return len(result.HistoryCandidate.Paths) != 0 && result.HistoryComplete && !result.HistoryHit
}

// loadHistoryPasswords matches sflog.LoadPasswords' file-or-literal syntax.
// Hash the bytes read by this scan, not a later version of the file the
// failed extraction never tried. Blank lines and whitespace still hash.
func loadHistoryPasswords(value string) ([]string, *[sha256.Size]byte, error) {
	passwords := []string{""}
	value = strings.TrimSpace(value)
	if value == "" {
		return passwords, nil, nil
	}
	f, err := os.Open(value)
	if os.IsNotExist(err) {
		// A literal password hashes its own bytes (2026-12-01 audit fix
		// 5): a nil hash records an unconditional entry, so a corrected
		// -p literal could never re-open a missed archive.
		sum := sha256.Sum256([]byte(value))
		return append(passwords, value), &sum, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var r io.Reader = f
	h := sha256.New()
	info, statErr := f.Stat()
	regular := statErr == nil && info.Mode().IsRegular()
	if regular {
		r = io.TeeReader(f, h)
	}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		if pw := strings.TrimSpace(scanner.Text()); pw != "" {
			passwords = append(passwords, pw)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, err
	}
	if !regular {
		return passwords, nil, nil
	}
	return passwords, (*[sha256.Size]byte)(h.Sum(nil)), nil
}

// currentPasswordFileHash is a poll snapshot. A non-regular path cannot
// match a stored file hash; a missing path is a LITERAL password and hashes
// its own bytes (2026-12-01 audit fix 5), mirroring loadHistoryPasswords.
func currentPasswordFileHash(value string) *[sha256.Size]byte {
	path := strings.TrimSpace(value)
	if path == "" {
		return nil
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		if os.IsNotExist(err) {
			sum := sha256.Sum256([]byte(path))
			return &sum
		}
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil
	}
	return (*[sha256.Size]byte)(h.Sum(nil))
}

// sourcePasswordHashes attributes streamed password-miss issues to the
// top-level result. For nested member paths, strip !member suffixes until
// a source path matches; prefer an exact path (which can also contain !).
func sourcePasswordHashes(results []sflog.SourceResult, misses map[string]struct{}, hash *[sha256.Size]byte) map[string]*[sha256.Size]byte {
	if len(misses) == 0 {
		return nil
	}
	byPath := make(map[string]bool, len(results))
	for _, result := range results {
		// History hits are seen-only (OK=false is "seen", not "failed"):
		// never attribute a password miss to one.
		byPath[result.Path] = !result.HistoryHit && (!result.OK || result.HadIssue)
	}
	hashes := make(map[string]*[sha256.Size]byte)
	for path := range misses {
		for {
			if failed, found := byPath[path]; found && failed {
				hashes[path] = hash
				break
			}
			i := strings.LastIndexByte(path, '!')
			if i < 0 {
				break
			}
			path = path[:i]
		}
	}
	return hashes
}

// pwHistory applies the password-pin override at every PrepareHistory call
// site (one-shot -history and -monitor, same semantics since 2026-12-05):
// an entry whose recorded password-file hash differs from the current one
// re-opens as pending — a completed archive included — so a changed password
// list can extract more from it. A mismatched entry must be pending in the
// run as well as in the probe, or the engine would skip it before trying
// the new passwords.
type pwHistory struct {
	history.EntryStore
	passwordHash   *[sha256.Size]byte
	conditionalHit bool
}

func (s *pwHistory) Lookup(ctx context.Context, ids []history.Identity) (map[history.Identity]struct{}, error) {
	entries, err := s.LookupEntries(ctx, ids)
	if err != nil {
		return nil, err
	}
	s.conditionalHit = false
	hits := make(map[history.Identity]struct{}, len(entries))
	for id, hash := range entries {
		if hash != nil {
			if s.passwordHash == nil {
				// No password file this session (never configured, or
				// removed): an encrypted unit can never retry without
				// one, so it skips unconditionally. With the pin-
				// preserving upsert (2026-12-01 audit fix 1) a failed
				// re-run can no longer settle the entry at nil, so the
				// settle lives here; a password file returning re-opens
				// the entry through the hash mismatch below.
				hits[id] = struct{}{}
				continue
			}
			if *hash != *s.passwordHash {
				continue
			}
			s.conditionalHit = true
		}
		hits[id] = struct{}{}
	}
	return hits, nil
}

func samePasswordHash(a, b *[sha256.Size]byte) bool {
	return a == b || (a != nil && b != nil && *a == *b)
}

// deleteAuthorized filters results down to those whose deletion -del may
// authorize (rec 1, 2026-11-30 owner decision; item 1B same day): a run's
// own processed sources always; a history hit ONLY when its matched entry
// was recorded from a successful run (processed-OK bit). Entries without
// the bit — a failed run's record, an identity-only record, a pre-upgrade
// row — are seen-only and are dropped, so deleteParsedSources never touches
// them. A lookup error is fail-safe UNIFORM with sfu's processedOKAuthorized:
// it refuses the WHOLE set — this run's own sources included — so a
// half-answering history never half-authorizes a deletion. A nil store is
// history simply being off this run (no gate to answer; hits are impossible
// then): the locked one-shot policy stands for the run's own sources.
func deleteAuthorized(store history.EntryStore, results []sflog.SourceResult) []sflog.SourceResult {
	if store == nil {
		return results
	}
	var hitIDs []history.Identity
	for _, r := range results {
		if r.HistoryHit {
			hitIDs = append(hitIDs, r.HistoryCandidate.ID)
		}
	}
	ok := map[history.Identity]bool{}
	if len(hitIDs) > 0 {
		looked, err := store.LookupProcessed(context.Background(), hitIDs)
		if err != nil {
			return nil
		}
		ok = looked
	}
	out := make([]sflog.SourceResult, 0, len(results))
	for _, r := range results {
		// A partially-processed source (C-03: over-cap lines skipped, data
		// lost) is never delete-eligible — only fully-processed sources
		// stay eligible. Failed/open-error sources are stamped
		// HistoryComplete=true (engine.go), so the locked delete-all policy
		// for genuinely failed sources is untouched; this gate changes
		// behavior only for C-03 partial sources.
		if r.HistoryComplete && (!r.HistoryHit || ok[r.HistoryCandidate.ID]) {
			out = append(out, r)
		}
	}
	return out
}
