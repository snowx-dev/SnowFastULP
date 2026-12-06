package badge

// Round 16 (2026-11-26, user: "the darker ones shouldn't be dark green,
// more like light greyish") COUNTER-COLOR probes — env-gated, pure render,
// NOT a pin: renders the standard 3-tool sample set (probeSamples, the
// worst-realistic shapes, QR PRESENT) in the three candidates so the user
// can pick:
//   cur — pre-round-16 tree (sfu Lines cyan ice)
//   A   — LANDED default: sfu Lines → cntm light grey #c9ccc4 (sfl cyan)
//   B   — ice kind grey everywhere (sfu + sfl Lines; sfs has no ice seg)
// Set BADGE_CNT_PROBE_DIR to a writable path to run.

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCounterGreyVariantsProbe(t *testing.T) {
	dir := os.Getenv("BADGE_CNT_PROBE_DIR")
	if dir == "" {
		t.Skip("BADGE_CNT_PROBE_DIR not set (probe renders are opt-in)")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	type variant struct {
		name    string
		greySfu bool
		greySfl bool
	}
	variants := []variant{
		{"cur", false, false},
		{"a", true, false},
		{"b", true, true},
	}
	for _, v := range variants {
		for _, tool := range []string{"sfu", "sfl", "sfs"} {
			d := probeSamples()[tool]
			for i, r := range d.Rows {
				if r.Label != "Lines" {
					continue
				}
				grey := (tool == "sfu" && v.greySfu) || (tool == "sfl" && v.greySfl)
				kind := "ice"
				if grey {
					kind = "cntm"
				}
				for j := range r.Segs {
					if r.Segs[j].Kind == "ice" {
						d.Rows[i].Segs[j].Kind = kind
					}
				}
			}
			png, err := rasterize(Render(d))
			if err != nil {
				t.Fatalf("%s/%s: rasterize: %v", v.name, tool, err)
			}
			name := fmt.Sprintf("%s-%s.png", v.name, tool)
			if err := os.WriteFile(filepath.Join(dir, name), png, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}
