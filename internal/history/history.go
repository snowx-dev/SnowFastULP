package history

import (
	"context"
	"crypto/sha256"
	"os"
)

// Identity content-addresses a processed source: the truncated xxhash of its
// bytes plus its size. Two sources with equal identities are interchangeable
// by design — a source whose content matches a completed source is a hit and
// is skipped, and recording an identity marks every same-content source
// complete, regardless of path or file name.
type Identity struct {
	Hash uint64
	Size int64
}

type Snapshot struct {
	Path string
	info os.FileInfo
}

type Candidate struct {
	ID        Identity
	Paths     []string
	Snapshots []Snapshot
	Assembly  string
}

type ProgressFunc func(path string, bytesDone, bytesTotal int64)

type Store interface {
	Lookup(context.Context, []Identity) (map[Identity]struct{}, error)
	Record(context.Context, []Identity) error
	Close() error
}

// Entry is one recorded history entry's per-identity metadata.
type Entry struct {
	// PasswordHash is the password-file hash a password-missed run recorded
	// (nil = unconditional completion; a nil-hash entry never retries).
	PasswordHash *[sha256.Size]byte
	// ProcessedOK marks an entry recorded from a SUCCESSFUL run (verdict
	// round rec 1). Only processed-OK entries authorize -del deletion of a
	// matching history hit; every other entry — a failed run's record, an
	// identity-only record, a pre-upgrade row (column default 0) — is
	// seen-only and never authorizes deletion (fail-safe default).
	ProcessedOK bool
	// Outcome is the harmonize class the record carries (owner ruling 2):
	// completed for a success, failed-seen for a failure, rejected-seen
	// for the M01 lane (parse ran, every line rejected). The zero value
	// (completed) preserves the pre-ruling record shape for identity-only
	// records; on read a (completed, processed_ok=0) row maps to
	// failed-seen, so a zero Outcome on a failed record is equivalent.
	Outcome Outcome
}

// EntryStore exposes per-identity password-file metadata. A nil hash means
// unconditional completion; an absent map key means no history entry.
type EntryStore interface {
	Store
	LookupEntries(context.Context, []Identity) (map[Identity]*[sha256.Size]byte, error)
	// LookupProcessed reports, per matched identity, whether its entry was
	// recorded from a successful run (Entry.ProcessedOK). An absent map key
	// means no history entry.
	LookupProcessed(context.Context, []Identity) (map[Identity]bool, error)
	RecordEntries(context.Context, map[Identity]Entry) error
}
