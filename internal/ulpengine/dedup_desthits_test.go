package ulpengine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestDestBucketHitsMergeJoin pins the merge-join semantics: hits only, the
// input key set is never mutated, and the merge is correct even when the
// sidecars' bucket ranges are not globally ascending or contain duplicated
// keys across parts (each sidecar's merge restarts at its own range's first
// key via binary search, instead of assuming monotonic ranges).
func TestDestBucketHitsMergeJoin(t *testing.T) {
	dir := t.TempDir()
	archA := filepath.Join(dir, "sfu_a.txt.zst")
	archB := filepath.Join(dir, "sfu_b.txt.zst")
	archC := filepath.Join(dir, "sfu_c.txt.zst")
	writeSidecarKeysForTest(t, archA, []uint64{10, 20})
	writeSidecarKeysForTest(t, archB, []uint64{5, 15}) // below A's range: merge must restart
	writeSidecarKeysForTest(t, archC, []uint64{20})    // duplicate of A's key: still one hit

	paths := []string{
		sidecarPathForArchive(archA),
		sidecarPathForArchive(archB),
		sidecarPathForArchive(archC),
	}
	// input hashes: 3 and 7 miss; 5, 15, 20 hit; 20 duplicated in the input
	bucketPath := filepath.Join(dir, defaultBucketName(0))
	writeBucket(t, bucketPath, []bucketRecord{
		{hash: 3, line: "a.example.com:u:p"},
		{hash: 5, line: "a.example.com:u:p"},
		{hash: 15, line: "a.example.com:u:p"},
		{hash: 20, line: "a.example.com:u:p"},
		{hash: 7, line: "a.example.com:u:p"},
		{hash: 20, line: "a.example.com:u:p"},
	})
	bf, err := os.Open(bucketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer bf.Close()

	keys, err := destBucketHits(t.Context(), bf, paths, 0, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []uint64{5, 15, 20}
	if !slices.Equal(keys, want) {
		t.Fatalf("hits = %v, want %v", keys, want)
	}
}

// empty bucket: no input keys, no reads past pass 1, nil result.
func TestDestBucketHitsEmptyBucket(t *testing.T) {
	dir := t.TempDir()
	arch := filepath.Join(dir, "sfu_a.txt.zst")
	writeSidecarKeysForTest(t, arch, []uint64{1, 2, 3})
	paths := []string{sidecarPathForArchive(arch)}
	bucketPath := filepath.Join(dir, defaultBucketName(0))
	writeBucket(t, bucketPath, nil)
	bf, err := os.Open(bucketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer bf.Close()
	keys, err := destBucketHits(t.Context(), bf, paths, 0, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	if keys != nil {
		t.Fatalf("hits = %v, want nil", keys)
	}
}
