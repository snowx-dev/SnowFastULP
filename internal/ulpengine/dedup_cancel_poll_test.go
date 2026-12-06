package ulpengine

import (
	"context"
	"path/filepath"
	"testing"
)

// A duplicate-dominated bucket scan must still poll for cancellation: the
// poll fires per DECODED record (before the in-run dup and dest-hit
// continues), so Ctrl-C stops bucket work within one bounded batch instead
// of after a whole multi-GB bucket.
func TestDedupBucketPollsOnDuplicates(t *testing.T) {
	const line = "a.example.com:user:p"
	recs := make([]bucketRecord, 10_000)
	for i := range recs {
		recs[i] = bucketRecord{hash: 1, line: line}
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "bucket")
	writeBucket(t, p, recs)

	sink, err := newOutputSink(filepath.Join(dir, "out"), false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer sink.abort()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	dedupPollHook = func() { calls++; cancel() }
	defer func() { dedupPollHook = nil }()

	err = dedupBucket(ctx, newDedupWorkState(), p, 0, 1, nil, sink, &Metrics{}, nil)
	if calls == 0 {
		t.Fatal("10000 duplicates scanned without a single cancellation poll")
	}
	if err != context.Canceled {
		t.Fatalf("canceled scan returned %v, want context.Canceled", err)
	}
}

// A scan that begins just before cancellation takes effect must stop at the
// FIRST record-interval poll, not after draining the bucket: bytes read stay
// bounded by one poll interval of records.
func TestDedupBucketStopsSoonAfterCancel(t *testing.T) {
	const line = "a.example.com:user:p"
	recs := make([]bucketRecord, 10_000)
	for i := range recs {
		recs[i] = bucketRecord{hash: 1, line: line}
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "bucket")
	writeBucket(t, p, recs)

	sink, err := newOutputSink(filepath.Join(dir, "out"), false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer sink.abort()

	base, cancel := context.WithCancel(context.Background())
	defer cancel()
	// cancels on the FIRST Err() call (dedupBucket's entry check), so the
	// scan runs until the first record-interval poll notices.
	ctx := &cancelAfterFirstCheck{Context: base, cancel: cancel}
	m := &Metrics{}

	err = dedupBucket(ctx, newDedupWorkState(), p, 0, 1, nil, sink, m, nil)
	if err != context.Canceled {
		t.Fatalf("returned %v, want context.Canceled", err)
	}
	if bound := int64((bucketRecordHeaderBytes + len(line)) * dedupRecordPollInterval); m.BucketsBytesRead.Load() > bound {
		t.Fatalf("read %d bytes after cancellation, want <= %d (one poll interval)",
			m.BucketsBytesRead.Load(), bound)
	}
}

// cancelAfterFirstCheck wraps a context that reports nil exactly once (at the
// callee's entry check) and cancels behind it; every later Err() call reports
// the wrapped context's canceled state.
type cancelAfterFirstCheck struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *cancelAfterFirstCheck) Err() error {
	c.checks++
	if c.checks == 1 {
		c.cancel()
		return nil
	}
	return c.Context.Err()
}
