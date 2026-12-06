package ulpengine

import "testing"

// TestShardChunkBytesHostShape pins the adaptive clamp at this host's 8C/16T
// shape: the crossover lands at 16 MiB per 1 GiB of input, which is what the
// perf-fold lane's shard benchmarks measured (16 MiB kept 16 workers busy).
// Also pins both clamp bounds.
func TestShardChunkBytesHostShape(t *testing.T) {
	const workers = 16 // 8C/16T host shape (runtime.NumCPU)
	if got := shardChunkBytes(1<<30, workers); got != 16<<20 {
		t.Fatalf("1 GiB / 16 workers: chunk = %d, want 16 MiB", got)
	}
	if got := shardChunkBytes(100<<20, workers); got != 8<<20 {
		t.Fatalf("small input: chunk = %d, want 8 MiB floor", got)
	}
	if got := shardChunkBytes(1<<40, workers); got != 100<<20 {
		t.Fatalf("huge input: chunk = %d, want 100 MiB cap", got)
	}
	// degenerate worker count must not divide by zero
	if got := shardChunkBytes(1<<30, 0); got != 100<<20 {
		t.Fatalf("workers=0: chunk = %d, want 100 MiB cap", got)
	}
}
