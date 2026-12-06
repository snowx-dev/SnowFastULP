package outdir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An inaccessible path (EACCES on stat) is NOT a missing one: EnsureReady must
// propagate the error instead of letting the run proceed against a directory it
// never read — a dry run would silently preview "all new" over an unreadable
// library. Only fs.ErrNotExist is absence. Skipped under root (chmod 0000 does
// not block root).
func TestEnsureReadyPropagatesInaccessibleStat(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged user")
	}
	parent := filepath.Join(t.TempDir(), "blocked")
	lib := filepath.Join(parent, "library")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	// fixture guard: the stat must fail with EACCES, not something else
	if _, serr := os.Stat(lib); serr == nil || !os.IsPermission(serr) {
		t.Fatalf("fixture stat = %v, need EACCES", serr)
	}

	for _, create := range []bool{false, true} {
		if err := EnsureReady("-odr", lib, create); err == nil {
			t.Fatalf("create=%v: inaccessible path treated as ready", create)
		} else if !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("create=%v: error = %v, want the propagated EACCES", create, err)
		}
	}
}
