package sflog

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

func TestHistoryHitSkipsLooseParsing(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "Passwords.txt")
	if err := os.WriteFile(p, []byte("URL: a.com\nUSER: u\nPASS: p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate, err := history.FingerprintFile(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(filepath.Join(t.TempDir(), "history.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Record(context.Background(), []history.Identity{candidate.ID}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	stats, results, err := (&Engine{Workers: 1, History: store}).Run(context.Background(), root, &out)
	if err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 || stats.FilesScanned != 0 || stats.HistoryChecked != 1 || stats.HistorySkipped != 1 {
		t.Fatalf("out=%q stats=%+v", out.String(), stats)
	}
	if len(results) != 1 {
		t.Fatalf("results=%+v", results)
	}
	r := results[0]
	// A hit is seen-only (rec 1): OK=false — it was never processed this
	// run, only recognized in history.
	if r.OK || r.HadIssue || !r.HistoryComplete || !r.HistoryHit || r.HistoryCandidate.ID != candidate.ID {
		t.Fatalf("result=%+v", r)
	}
}

func TestHistoryMultipartGroupedBeforeFingerprint(t *testing.T) {
	root := t.TempDir()
	whole := filepath.Join(root, "logs.zip")
	writeTestZip(t, whole, map[string]string{"Passwords.txt": "URL: a.com\nUSER: u\nPASS: p\n"})
	data, err := os.ReadFile(whole)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(whole); err != nil {
		t.Fatal(err)
	}
	cut := len(data) / 2
	parts := []string{filepath.Join(root, "logs.zip.001"), filepath.Join(root, "logs.zip.002")}
	if err := os.WriteFile(parts[0], data[:cut], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(parts[1], data[cut:], 0o600); err != nil {
		t.Fatal(err)
	}
	candidate, err := history.FingerprintMultipart(context.Background(), "split-parts", parts, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(filepath.Join(t.TempDir(), "history.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Record(context.Background(), []history.Identity{candidate.ID}); err != nil {
		t.Fatal(err)
	}
	stats, results, err := (&Engine{Workers: 1, History: store}).Run(context.Background(), root, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if stats.HistoryChecked != 1 || stats.HistorySkipped != 1 || len(results) != 1 {
		t.Fatalf("stats=%+v results=%+v", stats, results)
	}
	if got := len(results[0].HistoryCandidate.Paths); got != 2 {
		t.Fatalf("candidate paths=%d want 2", got)
	}
}

// Incomplete multipart sets (missingFirstVolume) are fingerprinted like any
// other source since 2026-10-01 (user decision): the first run reports the
// missing first volume and records the source; later -history runs skip it
// by content. Identity covers only the parts on disk, so completing the set
// changes the fingerprint and the full set is processed normally.
func TestHistorySkipsMissingFirstVolumeAfterRecord(t *testing.T) {
	root := t.TempDir()
	orphan := filepath.Join(root, "logs.zip.002")
	if err := os.WriteFile(orphan, []byte("same bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(filepath.Join(t.TempDir(), "history.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// First run: not in history yet — the orphan is reported, not skipped.
	stats, results, err := (&Engine{Workers: 1, History: store}).Run(context.Background(), root, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if stats.HistorySkipped != 0 || stats.MissingVolumes != 1 {
		t.Fatalf("stats=%+v, want first-run missing-volume report", stats)
	}
	if len(results) != 1 || results[0].HistoryHit || !results[0].HadIssue || !results[0].HistoryComplete {
		t.Fatalf("results=%+v, want reported-and-recorded incomplete multipart", results)
	}
	// Mirror cmd/sfl commitHistory: HistoryComplete sources record their
	// identity after the run.
	if err := store.Record(context.Background(), []history.Identity{results[0].HistoryCandidate.ID}); err != nil {
		t.Fatal(err)
	}

	// Second run: the recorded orphan is a history hit, so the recap stops
	// showing a phantom archive every run.
	stats2, results2, err := (&Engine{Workers: 1, History: store}).Run(context.Background(), root, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if stats2.HistoryChecked != 1 || stats2.HistorySkipped != 1 || stats2.MissingVolumes != 0 {
		t.Fatalf("stats=%+v, want recorded orphan skipped by content", stats2)
	}
	if len(results2) != 1 || !results2[0].HistoryHit {
		t.Fatalf("results=%+v, want history hit", results2)
	}
}

// F1 pin: a gapped split set records under a parts-aware identity covering
// EVERY part present on disk — never the head alone — under its own
// "-incomplete" assembly label, so a later complete set (or the head alone,
// after the gap part went away) is a different identity, gets processed, and
// can never be deleted unread by a -del run.
func TestHistoryGappedSetIdentityCoversAllPresentParts(t *testing.T) {
	root := t.TempDir()
	// .001 carries a whole standalone zip (it parses alone and emits one
	// credential); .003 orphans the set (part .002 absent).
	whole := filepath.Join(root, "data.zip")
	writeTestZip(t, whole, map[string]string{"Passwords.txt": "URL: https://example.com\nUSER: alice\nPASS: example\n"})
	data, err := os.ReadFile(whole)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(whole); err != nil {
		t.Fatal(err)
	}
	p1 := filepath.Join(root, "data.zip.001")
	p3 := filepath.Join(root, "data.zip.003")
	if err := os.WriteFile(p1, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p3, []byte("synthetic orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(filepath.Join(t.TempDir(), "history.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// First run: the gapped set is reported (not skipped) and its candidate
	// covers both present parts under the incomplete-set label.
	var out bytes.Buffer
	stats, results, err := (&Engine{Workers: 1, History: store}).Run(context.Background(), root, &out)
	if err != nil {
		t.Fatal(err)
	}
	if stats.MissingVolumes != 1 || len(results) != 1 || results[0].HistoryHit {
		t.Fatalf("stats=%+v results=%+v, want reported gapped set", stats, results)
	}
	cand := results[0].HistoryCandidate
	if len(cand.Paths) != 2 || cand.Paths[0] != p1 || cand.Paths[1] != p3 {
		t.Fatalf("candidate paths = %v, want both present parts ordered [%s %s]", cand.Paths, p1, p3)
	}
	if cand.Assembly != "split-parts-incomplete" {
		t.Fatalf("assembly = %q, want split-parts-incomplete", cand.Assembly)
	}
	if out.Len() != 0 {
		t.Fatalf("gapped set emitted output before deletion was possible: %q", out.String())
	}
	// Mirror cmd/sfl commitHistory: the incomplete source records its identity.
	if err := store.Record(context.Background(), []history.Identity{cand.ID}); err != nil {
		t.Fatal(err)
	}

	// The gap closes (.003 removed): the head alone is a DIFFERENT identity —
	// not a history hit — so it is parsed instead of deleted unread.
	if err := os.Remove(p3); err != nil {
		t.Fatal(err)
	}
	var out2 bytes.Buffer
	stats2, _, err := (&Engine{Workers: 1, History: store}).Run(context.Background(), root, &out2)
	if err != nil {
		t.Fatal(err)
	}
	if stats2.HistorySkipped != 0 || stats2.Emitted == 0 || out2.Len() == 0 {
		t.Fatalf("head alone must reprocess: stats=%+v out=%q", stats2, out2.String())
	}
}

// F8 pin: incomplete sets ride inside the history-progress denominator —
// their weight (the sum of the parts present on disk) is exactly what
// selectHistory fingerprints, so the checking bar completes instead of
// rendering done > total = 0.
func TestHistoryProgressTotalIncludesIncompleteSet(t *testing.T) {
	root := t.TempDir()
	orphan := filepath.Join(root, "logs.zip.002")
	if err := os.WriteFile(orphan, []byte("synthetic orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(filepath.Join(t.TempDir(), "history.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	p := NewProgress()
	if _, err := (&Engine{Workers: 1, History: store, Progress: p}).PrepareHistory(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	total := p.HistoryBytesTotal()
	if total == 0 {
		t.Fatal("history total = 0, want the orphan part's weight included")
	}
	if got := p.HistoryBytesDone(); got != total {
		t.Fatalf("history done = %d, want %d (the fingerprinted bytes)", got, total)
	}
}

func TestHistoryExcludesEnvAndTdataWork(t *testing.T) {
	store, err := history.Open(filepath.Join(t.TempDir(), "history.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	items := []workItem{{path: filepath.Join(t.TempDir(), ".env"), kind: kindEnvCopy}, {path: t.TempDir(), kind: kindTelegramCopy}}
	pending, hits, checked, skipped, err := (&Engine{History: store}).selectHistory(context.Background(), items)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 || len(hits) != 0 || checked != 0 || skipped != 0 {
		t.Fatalf("pending=%d hits=%d checked=%d skipped=%d", len(pending), len(hits), checked, skipped)
	}
}

func TestHistoryHitSkipsArchiveExtraction(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "logs.zip")
	writeTestZip(t, p, map[string]string{"Passwords.txt": "URL: a.com\nUSER: u\nPASS: p\n"})
	candidate, err := history.FingerprintFile(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := history.Open(filepath.Join(t.TempDir(), "history.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Record(context.Background(), []history.Identity{candidate.ID}); err != nil {
		t.Fatal(err)
	}
	stats, results, err := (&Engine{Workers: 1, History: store}).Run(context.Background(), root, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if stats.ArchivesScanned != 0 || stats.HistoryChecked != 1 || stats.HistorySkipped != 1 {
		t.Fatalf("stats=%+v", stats)
	}
	if len(results) != 1 || !results[0].HistoryHit || !results[0].IsArchive {
		t.Fatalf("results=%+v", results)
	}
}
