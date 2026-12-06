package main

// Round 13 review-lane C LOW-4: the sfu parity pin mirrored for sfs —
// every path the -json guard refuses, the badge guard refuses too, so the
// two sets cannot drift.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/badge"
)

func TestBadgeProtectedCoversJSONGuard(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(in, "dump.txt.zst")
	pat := filepath.Join(dir, "pats.txt")
	if err := os.WriteFile(pat, []byte("mail\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	debug := debugBasePath(time.Now(), dir)
	protected := sfsBadgeProtected(in, "", pat, "", "", debug, a)
	// The -json target guard's refusals (root, an archive input, a file
	// inside the root).
	for _, target := range []string{in, a, filepath.Join(in, "new.png")} {
		if err := rejectJSONOutTargetCollisions(target, "", in, a); err == nil {
			t.Fatalf("fixture: -json target guard must refuse %q", target)
		}
		if err := badge.CheckNoCollision(target, protected); err == nil {
			t.Errorf("badge guard accepts %q, which the -json guard refuses", target)
		}
	}
	// The -json preflight's refusals (the -f patterns file, the -debug log).
	for _, target := range []string{pat, debug} {
		if err := rejectJSONOutPreflightCollisions(target, pat, debug); err == nil {
			t.Fatalf("fixture: -json preflight must refuse %q", target)
		}
		if err := badge.CheckNoCollision(target, protected); err == nil {
			t.Errorf("badge guard accepts %q, which the -json guard refuses", target)
		}
	}
}
