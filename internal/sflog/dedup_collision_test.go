package sflog

// RED pins for the land-now correctness round (C-06, 2026-12-01): sfl's
// extraction writer deduplicated on the bare 64-bit dedup key, so an exact
// xxHash64 collision between two distinct credentials silently dropped the
// second record with NO report. The fix adopts the library's strong-ID shape:
// every key carries a 128-bit identity; a repeat of any retained identity
// dedups, a distinct identity under a collided key is emitted. Written
// against the new keyer signature — RED at base by construction (the base
// writer had no identity); the base-RED variant of the pair pin was proven
// against 1ee894d in a scratch-module probe.
//
// The collision pair is the same one the v0.3 deep review (C-02) proved for
// the library: internal/ulpengine/dedup_collision_test.go pins the premise
// there; the constants are duplicated here because they are test-only.

import (
	"bytes"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

const (
	sflCollisionLine1 = "a.co:u:aaaaaaa"
	sflCollisionLine2 = "f.co:f:\xd1\x1f\xa0\xba\xbb\x7a\x1f"
)

// strongKeyer is the production sfl keyer shape (cmd/sfl buildEngine).
func strongKeyer(line string) (uint64, [16]byte, bool) {
	return ulpengine.DedupKeyStrongForLine(line, false)
}

func runWriterKeyedCollect(t *testing.T, in []string) (string, WriteStats) {
	t.Helper()
	ch := make(chan keyedLine, len(in))
	for _, l := range in {
		ch <- keyLineWith(strongKeyer, l)
	}
	close(ch)
	var buf bytes.Buffer
	stats, err := runWriterKeyed(ch, &buf, nil)
	if err != nil {
		t.Fatal(err)
	}
	return buf.String(), stats
}

// TestSFLCollisionPairKeepsBothCredentials: the two review credentials share
// one 64-bit dedup key but carry distinct identities — the writer must emit
// BOTH, never silently drop one.
func TestSFLCollisionPairKeepsBothCredentials(t *testing.T) {
	k1, id1, ok1 := strongKeyer(sflCollisionLine1)
	k2, id2, ok2 := strongKeyer(sflCollisionLine2)
	if !ok1 || !ok2 {
		t.Fatalf("collision lines do not parse")
	}
	if k1 != k2 {
		t.Fatalf("review pair no longer collides: %016x != %016x", k1, k2)
	}
	if id1 == id2 {
		t.Fatalf("identities of distinct credentials must differ")
	}
	out, stats := runWriterKeyedCollect(t, []string{sflCollisionLine1, sflCollisionLine2})
	if stats.Emitted != 2 || stats.Duplicates != 0 {
		t.Fatalf("stats = %+v, want 2 emitted 0 dups (distinct credentials must survive an exact key collision)", stats)
	}
	if !strings.Contains(out, "aaaaaaa") || !strings.Contains(out, "\xd1\x1f\xa0\xba\xbb\x7a\x1f") {
		t.Fatalf("one collision credential missing from output: %q", out)
	}
}

// TestSFLCollisionRepeatDedups: under the collision, a REPEAT of a retained
// identity still dedups (A,B,B → 2 lines) — the strong ID must not turn
// known dups into over-counts.
func TestSFLCollisionRepeatDedups(t *testing.T) {
	out, stats := runWriterKeyedCollect(t, []string{
		sflCollisionLine1, sflCollisionLine2, sflCollisionLine2,
	})
	if stats.Emitted != 2 || stats.Duplicates != 1 {
		t.Fatalf("A,B,B: stats = %+v, want 2 emitted 1 dup", stats)
	}
	if strings.Count(strings.TrimSuffix(out, "\n"), "\n") != 1 || !strings.Contains(out, "aaaaaaa") {
		t.Fatalf("A,B,B: output = %q, want 2 lines", out)
	}
}

// TestSFLExactDuplicateLineDedups: the fallback (nil-keyer) path keeps its
// true-duplicate fast path — byte-identical lines dedup on key+identity.
func TestSFLExactDuplicateLineDedups(t *testing.T) {
	ch := make(chan keyedLine, 2)
	const l = "plain.example:u:p\n"
	ch <- keyLineWith(nil, l)
	ch <- keyLineWith(nil, l)
	close(ch)
	var buf bytes.Buffer
	stats, err := runWriterKeyed(ch, &buf, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Emitted != 1 || stats.Duplicates != 1 {
		t.Fatalf("stats = %+v, want 1 emitted 1 dup for a byte-identical repeat", stats)
	}
}
