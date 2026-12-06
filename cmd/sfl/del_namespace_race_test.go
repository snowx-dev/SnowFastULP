package main

// 07.6 needs-lane — deletion containment under a CHANGING namespace
// (synthetic-path review; run_523d23a1ae6f item 24, arcgen-verify round).
//
// This harness re-derives the del.go guard chain and simulates namespace
// races against a scratch tree only (t.TempDir — files are created, renamed
// and deleted inside the test's own fixture; nothing outside it is touched,
// and no live data is ever deleted).
//
// Guard chain re-derived at HEAD (cmd/sfl/del.go, commit 7a6812f):
//   1. input-root os.Stat at entry (line 28); file vs dir branch
//   2. lexical containment: filepath.Rel(absRoot, resultPath), reject "."/".."
//   3. protection: clean-string equality OR pathident.SameFile (inode)
//   4. coversProtected: lexical Rel of protected under the group child
//   5. per-group re-Stat at delete time (line 102)
//   6. candidate-backed groups -> history.DeleteStaged (staging container +
//      content validation against the scan-time fingerprint)
//   7. non-candidate groups -> os.Remove/RemoveAll BY PATH (no identity
//      anchor), volume siblings via removeVolumeSiblings BY PATH with NO
//      protection check
//
// Race findings (details in the round report §07.6):
//
//	R1  source renamed away mid-run        -> guard HOLDS (skip)
//	R2a source replaced, non-candidate     -> FAILS (impostor deleted)
//	R2b source replaced, candidate-backed  -> guard HOLDS (content refused)
//	R3  input root replaced mid-run        -> FAILS (impostor children deleted)
//	R4  case-only rename (CI mount)        -> isProtected holds via SameFile;
//	                                            volume-sibling path skips
//	                                            protection entirely (test 076d
//	                                            encodes the sibling gap)
//	R5a symlink swapped in as group child  -> guard HOLDS (link unlinked only)
//	R5b quarantine container swapped
//	    between validate and remove        -> narrowed by SameFile re-check;
//	    read-level only (no deterministic seam) — fd-pin recommendation
//
// RED tests (076a/076c/076d) encode the desired refusal and FAIL at HEAD.
// Green tests (076b/076e and the rename-away case of 076a) pin the guards
// that already hold so the fix round cannot regress them.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

func verdictFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func verdictResults(paths ...string) []sflog.SourceResult {
	out := make([]sflog.SourceResult, 0, len(paths))
	for _, p := range paths {
		// Capture the scan-time identity anchor HERE (before the test performs
		// its namespace change), the way the engine's addResult does — the
		// 07.6 guard compares this against the delete-time re-capture.
		out = append(out, sflog.SourceResult{Path: p, ScanID: sflog.NewSourceID(p)})
	}
	return out
}

// R1 — source renamed away between scan and delete. Desired: the delete
// skips it quietly (nothing at the path is ours anymore), other children are
// still handled, no error. Holds at HEAD (group re-Stat fails -> continue).
func TestVerdict076a_rename_away_skips(t *testing.T) {
	root := t.TempDir()
	a := verdictFile(t, root, "victim.log", "parsed content")
	if err := os.Rename(a, filepath.Join(root, "victim.log.moved")); err != nil {
		t.Fatal(err)
	}
	other := verdictFile(t, root, "keepme.log", "other")

	removed, err := deleteParsedSources(root, verdictResults(a), nil)
	if err != nil {
		t.Fatalf("rename-away must not error: %v", err)
	}
	for _, r := range removed {
		if strings.HasSuffix(r, "victim.log.moved") {
			t.Fatalf("the renamed-away source was followed to its new name: %q", r)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "victim.log.moved")); err != nil {
		t.Fatalf("renamed-away source must be left where it is: %v", err)
	}
	// A sibling that was never discovered is untouched — the dir branch only
	// deletes groups built from scan results.
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("undiscovered sibling must be untouched: %v", err)
	}
}

// R2a — source REPLACED between scan and delete (new file at the same path),
// group without a history candidate. Desired per 07.6: assert refusal on
// identity change — the impostor was never parsed, so nothing at that path
// may be deleted. At HEAD the group's delete-time re-Stat sees the impostor
// and deletes it BY PATH: the guard FAILS.
func TestVerdict076a_replace_nocandidate_impostor_deleted(t *testing.T) {
	root := t.TempDir()
	a := verdictFile(t, root, "victim.log", "parsed content")
	results := verdictResults(a)

	// The namespace change: original moved away, an unrelated file appears
	// at the same path.
	if err := os.Rename(a, filepath.Join(root, "victim.log.gone")); err != nil {
		t.Fatal(err)
	}
	impostor := verdictFile(t, root, "victim.log", "innocent replacement data")

	if _, err := deleteParsedSources(root, results, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := os.Stat(impostor); os.IsNotExist(err) {
		t.Fatalf("RED 07.6/R2a: replacement impostor at %s was deleted without any identity anchor — the run parsed different bytes; deletion must refuse", impostor)
	}
	if _, err := os.Stat(filepath.Join(root, "victim.log.gone")); err != nil {
		t.Fatalf("the originally parsed source must stay deletable-where-it-went (out of scope here): %v", err)
	}
}

// R2b — same replacement race, but the group carries a history candidate.
// Desired: refusal via content validation (the staged impostor's fingerprint
// does not match the scan-time candidate) and a clean restore. Holds at
// HEAD — pinned so the fix round cannot regress it.
func TestVerdict076b_replace_candidate_refused(t *testing.T) {
	root := t.TempDir()
	a := verdictFile(t, root, "victim.log", "parsed content")
	cand, err := history.FingerprintFile(context.Background(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	results := []sflog.SourceResult{{Path: a, HistoryCandidate: cand}}

	if err := os.Rename(a, filepath.Join(root, "victim.log.gone")); err != nil {
		t.Fatal(err)
	}
	impostor := verdictFile(t, root, "victim.log", "innocent replacement data")

	_, err = deleteParsedSources(root, results, nil)
	if err == nil {
		t.Fatalf("candidate-backed deletion of replaced content must fail validation")
	}
	if _, serr := os.Stat(impostor); serr != nil {
		t.Fatalf("staged impostor must be restored intact after the validation refusal: %v", serr)
	}
}

// R3 — the INPUT ROOT itself is replaced between scan and delete (the old
// root renamed away, a fresh directory placed at the same path, holding
// identically named children). Desired: refuse — the root's identity is not
// the one the scan authorized. At HEAD the entry Stat (line 28) sees the
// impostor root, the lexical Rel reproduces the same child strings, and the
// impostor's children are deleted BY PATH: the guard FAILS.
func TestVerdict076c_root_swapped_impostor_children(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "input")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	a := verdictFile(t, root, "victim.log", "parsed content")
	results := verdictResults(a)

	// The namespace change: the whole root is swapped.
	if err := os.Rename(root, filepath.Join(base, "input.real")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	impostor := verdictFile(t, root, "victim.log", "belongs to the impostor root")

	if _, err := deleteParsedSources(root, results, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := os.Stat(impostor); os.IsNotExist(err) {
		t.Fatalf("RED 07.6/R3: the swapped-in root's identically named child was deleted — root identity was never re-verified against the scan-time root")
	}
}

// R4/inferred-names — removeVolumeSiblings deletes VolumeSet-inferred paths
// with NO protection check (del.go:157-168). A protected file planted at a
// name the volume collector infers (here: a split-set sibling the collector
// carries, mirroring the CI-mount and stale-name cases that cannot be
// mounted in a test without root) is removed by path. Desired: protection
// applies to every inferred sibling before removal. FAILS at HEAD.
func TestVerdict076d_sibling_hits_protected(t *testing.T) {
	root := t.TempDir()
	head := verdictFile(t, root, "foo.zip.001", "part one")
	sib := verdictFile(t, root, "foo.zip.002", "part two")
	protected := []string{sib}

	if _, err := deleteParsedSources(root, verdictResults(head), protected); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := os.Stat(sib); os.IsNotExist(err) {
		t.Fatalf("RED 07.6/R4: protected path %s removed as an inferred volume sibling — removeVolumeSiblings never consults the protected set", sib)
	}
}

// R5a — group child swapped to a SYMLINK pointing at a foreign tree. Desired:
// the link itself is unlinked, the referent tree is untouched, the run's
// other children are unaffected. Holds at HEAD (os.Stat follows; RemoveAll
// on a symlink unlinks the link only) — pinned.
func TestVerdict076e_symlink_child_swap_foreign_target(t *testing.T) {
	root := t.TempDir()
	foreign := t.TempDir() // "protected" tree outside the input root
	foreignFile := verdictFile(t, foreign, "precious.txt", "not ours")

	a := verdictFile(t, root, "victim.d", "placeholder")
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, filepath.Join(root, "victim.d")); err != nil {
		t.Fatal(err)
	}

	if _, err := deleteParsedSources(root, verdictResults(filepath.Join(root, "victim.d")), nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, err := os.ReadFile(foreignFile); err != nil || string(got) != "not ours" {
		t.Fatalf("referent tree must be untouched after the symlink child is removed: got %q err=%v", got, err)
	}
}
