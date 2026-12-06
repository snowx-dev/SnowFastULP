package ulpengine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An all-unrepresentable input (no stored form round-trips to its key) must
// stay all-rejected on BOTH pipeline arms — the fast path ticks accepted (and
// inserts into its dedup seen map) only after representability, so a repeated
// unrepresentable key never becomes an accepted line. Ticking before the check
// let the second copy dodge it: AllRejected stayed false, history recorded the
// source, and -del destroyed the only copy with zero output.
func TestUnrepresentableRepeatStaysAllRejected(t *testing.T) {
	for _, fast := range []bool{true, false} {
		t.Run(map[bool]string{true: "fast", false: "bucketed"}[fast], func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "in.txt")
			if err := os.WriteFile(src, []byte(strings.Repeat("https://www.www.example.com:alice:pw\n", 2)), 0o600); err != nil {
				t.Fatal(err)
			}
			r, err := Resolve(Config{
				Inputs:      []string{src},
				Output:      filepath.Join(dir, "out.txt"),
				TempDir:     dir,
				FastPathOff: true,
				NoURI:       true,
			})
			if err != nil {
				t.Fatal(err)
			}
			r.UseFastPath = fast
			m := &Metrics{}
			if err := Run(context.Background(), r, m); err != nil {
				t.Fatal(err)
			}
			if !m.AllRejected() {
				t.Fatalf("repeated unrepresentable key dodged the reject: accepted=%d rejected=%d",
					m.LinesAccepted.Load(), m.LinesRejected.Load())
			}
			if got := m.LinesRejected.Load(); got != 2 {
				t.Fatalf("rejected = %d, want 2 (every repeat counts as rejected)", got)
			}
			if got := m.LinesUnrepresentable.Load(); got != 2 {
				t.Fatalf("unrepresentable = %d, want 2", got)
			}
			if got := m.LinesUnique.Load(); got != 0 {
				t.Fatalf("unique = %d, want 0 (nothing was written)", got)
			}
			if len(r.OutputPaths) != 0 {
				t.Fatalf("all-rejected run published outputs: %v", r.OutputPaths)
			}
			if _, err := os.Stat(filepath.Join(dir, "out.txt")); err == nil {
				t.Fatal("all-rejected run wrote an output file")
			}
		})
	}
}

// A single unrepresentable line beside a representable one still dedups the
// representable record normally: the reorder only moves the reject decision
// ahead of the accept tick and seen insert.
func TestUnrepresentableMixedKeepsRepresentable(t *testing.T) {
	for _, fast := range []bool{true, false} {
		t.Run(map[bool]string{true: "fast", false: "bucketed"}[fast], func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "in.txt")
			body := "https://www.www.example.com:alice:pw\n" +
				strings.Repeat("https://site-a.example:user:secret\n", 2)
			if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			r, err := Resolve(Config{
				Inputs:      []string{src},
				Output:      filepath.Join(dir, "out.txt"),
				TempDir:     dir,
				FastPathOff: true,
				NoURI:       true,
			})
			if err != nil {
				t.Fatal(err)
			}
			r.UseFastPath = fast
			m := &Metrics{}
			if err := Run(context.Background(), r, m); err != nil {
				t.Fatal(err)
			}
			if m.AllRejected() {
				t.Fatal("mixed input reported all-rejected")
			}
			// accepted ticks pre-dedup on both arms (shard's processLine does
			// the same): every representable parse counts, the duplicate is
			// dropped at dedup.
			if got := m.LinesAccepted.Load(); got != 2 {
				t.Fatalf("accepted = %d, want 2", got)
			}
			if got := m.LinesUnique.Load(); got != 1 {
				t.Fatalf("unique = %d, want 1 (the dup must still dedup)", got)
			}
			out, err := os.ReadFile(filepath.Join(dir, "out.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(out), "\n"); got != 1 {
				t.Fatalf("output lines = %d, want 1:\n%s", got, out)
			}
		})
	}
}
