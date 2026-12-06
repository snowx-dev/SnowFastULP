package selfupdate

// Verdict U06 (frontier-five round, 2026-11-30): the crash-recovery envelope
// is a scope statement, not a single defect. Recovery claims exactly the
// journaled, existing-bin Windows swap: every decision comes from on-disk
// evidence for paths the journal names (validated same-directory, absolute,
// clean, distinct, hash-bearing). It claims nothing about — and pins here
// that it ignores — files that merely match the artifact shapes: an
// unowned .old/.new sibling not named by the journal, or a new-install temp
// (new installs are not journaled). See report-laneD-selfupdate.md for the
// full envelope statement.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVerdictU06_RecoveryScopeIsJournalEntriesOnly(t *testing.T) {
	dir, hooks, target, _ := crashShapedDir(t)
	decoys := []string{
		// Backup-shaped file NOT named by the journal: unowned, out of scope.
		filepath.Join(dir, ".sfu"+exeExt()+".old-dead"),
		// New-install temp: new installs are never journaled, so recovery
		// does not claim them.
		filepath.Join(dir, ".newbin-1234"),
	}
	for _, d := range decoys {
		if err := os.WriteFile(d, []byte("unowned"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := recoverInterruptedUpdate(dir, nil); err != nil {
		t.Fatalf("recovery of the valid journal: %v\nhooks=%+v", err, hooks)
	}
	// The journaled swap was repaired from evidence...
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("journaled target not restored: %v", err)
	}
	// ...and ONLY the journaled swap: out-of-envelope files are untouched.
	for _, d := range decoys {
		if _, err := os.Stat(d); err != nil {
			t.Fatalf("recovery touched an out-of-envelope file %s: %v", d, err)
		}
	}
	// The evidence is consumed once the entry is repaired.
	if _, err := os.Stat(filepath.Join(dir, journalFileName)); !os.IsNotExist(err) {
		t.Fatalf("repaired journal not dropped, err=%v", err)
	}
}
