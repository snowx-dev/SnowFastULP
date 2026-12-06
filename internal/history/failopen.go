package history

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

// Disabled is the fail-open sentinel a run carries when its history database
// could not be opened (corrupt file, read-only file, read-only parent). The
// owner contract: a run that ingested anything is a win — the history path is
// skipped safely for the WHOLE run (PER-RUN: no dedup against history, no
// record, no retry of the open), and the database file itself is never
// modified or deleted by the failed-open path (quarantine-by-ignoring).
//
// Every operation reports no knowledge: lookups return empty, records no-op,
// Close is a no-op. Disabled implements EntryStore's no-knowledge arms too so
// the monitor wrappers (which require the wider interface) keep working; it
// deliberately does NOT implement OutcomeStore, so outcome-lane capability
// assertions upstream fall through and skip naturally.
type Disabled struct {
	// Err is the underlying open failure, carried verbatim for the run's
	// warn line and issue row.
	Err error
}

func (d *Disabled) Lookup(context.Context, []Identity) (map[Identity]struct{}, error) {
	return map[Identity]struct{}{}, nil
}

func (d *Disabled) Record(context.Context, []Identity) error { return nil }

func (d *Disabled) Close() error { return nil }

func (d *Disabled) LookupEntries(context.Context, []Identity) (map[Identity]*[sha256.Size]byte, error) {
	return map[Identity]*[sha256.Size]byte{}, nil
}

func (d *Disabled) LookupProcessed(context.Context, []Identity) (map[Identity]bool, error) {
	return map[Identity]bool{}, nil
}

func (d *Disabled) RecordEntries(context.Context, map[Identity]Entry) error { return nil }

// IsDisabled reports whether store is the fail-open sentinel, returning it so
// callers can read the underlying open error for their warn line.
func IsDisabled(store Store) (*Disabled, bool) {
	d, ok := store.(*Disabled)
	return d, ok
}

// WritableProbe reports why the database path is not writable, or nil when a
// write would succeed. The probe exists so the fail-open wrapper can disable
// history BEFORE any partial interaction: sqlite opens a valid read-only file
// lazily and only surfaces "attempt to write a readonly database" at the
// first record, which is a degraded commit outcome, not a clean skip. An
// existing file is probed by opening it write-only and closing (no content
// is touched); a missing file is probed through its parent directory with a
// create-and-remove scratch file. Unix-verified (owner ruling qa-bench item
// 119 A10); Windows ACL semantics are the documented carve-out.
func WritableProbe(path string) error {
	// Resolve through the same rule history.Open applies (an existing
	// directory adopts the default database name inside it, a trailing
	// separator is a conflict), so the probe tests the file the open would
	// actually touch — never the spelling.
	effective, err := resolveDatabasePath(path)
	if err != nil {
		return fmt.Errorf("history: %w", err)
	}
	if _, serr := os.Stat(effective); serr == nil {
		f, oerr := os.OpenFile(effective, os.O_WRONLY, 0o666)
		if oerr != nil {
			return fmt.Errorf("history database is not writable: %s: %v", effective, oerr)
		}
		_ = f.Close()
		return nil
	}
	dir := filepath.Dir(effective)
	// A missing database means the parent may not exist either — create it
	// exactly like history.Open would (store.go MkdirAll), so a fresh
	// -history-path under a new directory still creates its database instead
	// of being wrongly disabled by the probe.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("history directory is not writable: %s: %v", dir, err)
	}
	f, cerr := os.CreateTemp(dir, ".snowfast-wprobe-*")
	if cerr != nil {
		return fmt.Errorf("history directory is not writable: %s: %v", dir, cerr)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// OpenFailOpen opens the history database with the owner's fail-open contract
// (qa-bench item 119 row 1): an unusable database — corrupt file, read-only
// file, read-only parent — returns the Disabled sentinel instead of an error.
// The database file itself is never modified by the failed-open path
// (quarantine-by-ignoring). DRY-RUN keeps the read-only open semantics; a nil
// store with a nil error (read-only open of a database that does not exist)
// means "nothing has ever been recorded", NOT a disabled history.
func OpenFailOpen(path string, dryRun bool) (Store, error) {
	if !dryRun {
		if err := WritableProbe(path); err != nil {
			return &Disabled{Err: err}, nil
		}
		store, err := Open(path)
		if err != nil {
			return &Disabled{Err: err}, nil
		}
		return store, nil
	}
	store, _, err := OpenReadOnly(path)
	if err != nil {
		return &Disabled{Err: err}, nil
	}
	return store, nil
}
