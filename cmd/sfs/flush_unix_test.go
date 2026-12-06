//go:build unix

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/search"
)

// gatedWriter counts Write calls; the first Write blocks until release closes,
// so the test can queue a burst behind it.
type gatedWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	writes  int
	release chan struct{}
}

func (g *gatedWriter) Write(p []byte) (int, error) {
	g.mu.Lock()
	g.writes++
	n := g.writes
	g.buf.Write(p)
	g.mu.Unlock()
	if n == 1 {
		<-g.release
	}
	return len(p), nil
}

func (g *gatedWriter) snapshot() (int, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.writes, g.buf.String()
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Stream mode flushes when the hit queue is empty: a lone hit surfaces while
// the producer is still blocked on input (liveness), and a burst queued behind
// a slow write coalesces into ONE more write instead of one per hit.
func TestRunStreamFlushOnEmptyQueue(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "a.txt")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	gw := &gatedWriter{release: make(chan struct{})}
	metrics := &search.Metrics{}
	cfg := runConfig{
		root:     dir,
		pattern:  "hit",
		archives: []string{fifo},
		txtMode:  true,
		workers:  1,
		stream:   true,
		started:  time.Now(),
		metrics:  metrics,
		stdout:   gw,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- run(context.Background(), cfg) }()

	w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
	if err != nil {
		close(gw.release)
		t.Fatal(err)
	}
	want := "hit0\n"
	if _, err := w.WriteString(want); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "lone hit flushed", func() bool {
		_, s := gw.snapshot()
		return s == want
	})

	var burst strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&burst, "hit%d\n", i)
	}
	if _, err := w.WriteString(burst.String()); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	want += burst.String()
	waitFor(t, "burst queued", func() bool { return metrics.Hits.Load() == 101 })
	close(gw.release)

	if err := <-errCh; err != nil {
		t.Fatalf("run: %v", err)
	}
	writes, got := gw.snapshot()
	if got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if writes != 2 {
		t.Fatalf("writes = %d, want 2 (lone hit + one coalesced burst)", writes)
	}
}
