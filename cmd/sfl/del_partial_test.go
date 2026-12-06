package main

// RED pin for the land-now correctness FOLD (2026-12-01): the C-03 partial
// source (a loose file with a >4MiB line, skipped+reported) must NOT be
// deleted by one-shot -del. deleteAuthorized consulted only HistoryHit +
// the processed-OK bit, so the run's own non-hit results passed
// unconditionally and -del removed the source right after logging the skip
// — the data was gone and the promised -history retry could never happen.
// The gate now also requires HistoryComplete (failed/open-error sources are
// stamped complete, so the locked delete-all policy for genuinely failed
// sources is untouched; only C-03 partial sources change behavior).

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/history"
)

// TestDelPartialSourceNotDeleted: one-shot -del over a source with one
// over-cap line among good lines must RETAIN the file (RED at b30d4fe, which
// deleted it with exit 0).
func TestDelPartialSourceNotDeleted(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "pws.txt")
	body := "a.example:u1:p1\nb.example:u2:p2\n" +
		"x.example:u3:" + strings.Repeat("z", 5<<20) + "\n" +
		"c.example:u4:p4\n"
	if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "history.sqlite3")
	cfg := historyRunConfig(dir, filepath.Join(dir, "out"), db)
	cfg.DeleteSources = true
	if err := run(cfg); err != nil {
		var outcome *runOutcome
		if !errors.As(err, &outcome) || outcome.code != exitcode.Clean {
			t.Fatalf("run: %v, want the done-with-warning run to complete", err)
		}
	}
	if _, statErr := os.Stat(src); statErr != nil {
		t.Fatalf("a tooLong-skipped (partial) source must be RETAINED by one-shot -del, not deleted: %v", statErr)
	}
	// The partial source is also not recorded: the promised -history retry
	// can find it as pending work.
	id := monitorHistoryCandidate(t, src)
	store, exists, err := history.OpenReadOnly(db)
	if err != nil || !exists {
		t.Fatalf("open history: exists=%v err=%v", exists, err)
	}
	defer store.Close()
	hits, err := store.LookupProcessed(t.Context(), []history.Identity{id})
	if err != nil {
		t.Fatal(err)
	}
	if hits[id] {
		t.Fatalf("partial source must not carry the processed-OK bit (it was skipped, not fully processed)")
	}
}
