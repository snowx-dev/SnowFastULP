package ulpengine

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fast-path parse must honor ctx cancel mid-file: the hot loop returns
// context.Canceled within a bounded deadline (mirroring the bucketed shard
// loop) and commits no output (deferred sink.abort runs).
func TestFastPathFileHonorsCtxCancel(t *testing.T) {
	d := t.TempDir()
	in := filepath.Join(d, "in.txt")
	const line = "https://a.example.com:user:p\n"
	f, err := os.Create(in)
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriterSize(f, 1<<20)
	target := int64(150 << 20)
	var n int64
	for n < target {
		nn, werr := w.WriteString(line)
		if werr != nil {
			t.Fatal(werr)
		}
		n += int64(nn)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	r := &Resolved{
		Cfg: Config{
			Inputs: []string{in},
			Output: filepath.Join(d, "out.txt"),
		},
		TotalInputs: n,
		UseFastPath: true,
	}
	m := &Metrics{}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct{ err error }
	done := make(chan result, 1)
	start := time.Now()
	go func() { done <- result{Run(ctx, r, m)} }()
	time.Sleep(300 * time.Millisecond)
	cancel()

	// bounded: RED without the fix = the parse runs to completion and
	// returns nil; GREEN = returns promptly with context.Canceled
	const deadline = 60 * time.Second
	select {
	case res := <-done:
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("want context.Canceled after mid-parse cancel, got %v (elapsed %s)", res.err, time.Since(start))
		}
	case <-time.After(deadline):
		t.Fatalf("Run did not return within %s after cancel", deadline)
	}
	if len(r.OutputPaths) != 0 {
		t.Fatalf("output committed on cancel: %v", r.OutputPaths)
	}
	if _, err := os.Stat(r.Cfg.Output); !os.IsNotExist(err) {
		t.Fatalf("output file exists after cancel, stat err = %v", err)
	}
}
