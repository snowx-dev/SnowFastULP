package badge

// Round 11 WRAP-VARIANT probes — env-gated (BADGE_WRAP_PROBE_DIR), pure
// render, NOT merged layout changes. The SAME big-number fixture (the
// user's example: a billions-scale Removed counter whose grey tail cannot
// fit the 700 value column, plus a long library count) renders four ways:
//   - single: the legacy render (detection off) — the "before" pair;
//   - A: wrapped lines flush with the number column (no indent);
//   - B: wrapped lines at the wrapIndent child indent;
//   - C: wrapped lines under the grey tail's own line-1 start column.
// measure.txt records lines, the line-2 x and the frame bottom per variant
// (the frame-height recompute: wrapped = single + wrapLines×(rowH+gap)).
// The montage labeling is left to the caller (ImageMagick over the PNGs).
// NOTHING here is user-facing; the pick stays open.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func wrapProbeFixture() Data {
	return Data{
		Tool: "sfl", OK: true, Slug: "20261126_48gsye", // real RunStamp shape, no HHMM (opsec lock)
		Rows: []Row{
			{Label: "Input", Segs: []Seg{{Text: "37", Kind: "cnt"}, {Text: " archives", Kind: "mut"}}},
			{Label: "Lines", Segs: []Seg{{Text: "4,812,553", Kind: "ice"}}},
			{Label: "Unique", Segs: []Seg{{Text: "2,802,595,065", Kind: "cnt"}, {Text: " (60.0%)", Kind: "mut"}}},
			{Label: "Removed", Bullets: []Bullet{
				{Num: "2,802,595,065", Pct: "60.0%", Text: "in library"},
				{Num: "1,204,881,913", Pct: "25.8%", Text: "run dupes"},
			}},
		},
		Library: &Library{Value: "302,918,447,210", Mut: "lines"},
		// No QR source: the probe compares TEXT variants; QR collision
		// behavior is the fit table's job (a wrapped lib shape omits).
	}
}

// TestRenderWrapVariantsProbe renders the four variants into dir.
func TestRenderWrapVariantsProbe(t *testing.T) {
	dir := os.Getenv("BADGE_WRAP_PROBE_DIR")
	if dir == "" {
		t.Skip("BADGE_WRAP_PROBE_DIR not set (probe renders are opt-in)")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	defer func(m string) { wrapMode = m }(wrapMode)
	d := wrapProbeFixture()
	var report strings.Builder
	report.WriteString("variant | removed lines | line-2 x | frame bottom | QR renders\n")
	for _, v := range []struct{ name, mode string }{
		{"single", "single"},
		{"A", "A"},
		{"B", "B"},
		{"C", "C"},
	} {
		wrapMode = v.mode
		out := Render(d)
		png, err := rasterize(out)
		if err != nil {
			t.Fatalf("%s: %v", v.mode, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "badge-wrap-"+v.name+".png"), png, 0o644); err != nil {
			t.Fatal(err)
		}
		s := string(out)
		frameH, _ := firstInt(s, `<rect x="46" y="60" width="608" height="(\d+)"`)
		// Count the Removed row's lines: <text> elements at wrap x carrying
		// mut fill between the Removed label and the library box.
		removed := s[strings.Index(s, ">Removed<"):]
		if i := strings.Index(removed, `<rect x="46"`); i >= 0 { // rows end at the library frame
			removed = removed[:i]
		}
		n := strings.Count(removed, "<text x=")
		line2x, ok2 := firstInt(removed, `x="(\d+)" y="\d+" font-size="26"><tspan fill="#8f8f97"`)
		qr := strings.Contains(s, `fill="#f3f5f2"`)
		report.WriteString(fmt.Sprintf("%-6s | %d | %d | %d | %v\n", v.name, n, line2x, frameH+60, qr))
		if v.mode != "single" && n == 2 {
			t.Logf("%s: 2 lines, line-2 x=%d", v.mode, line2x)
		}
		_ = ok2
	}
	if err := os.WriteFile(filepath.Join(dir, "measure.txt"), []byte(report.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Log("\n" + report.String())
}

// firstInt extracts the first capture group of a regex over s as an int.
func firstInt(s, re string) (int, bool) {
	m := regexp.MustCompile(re).FindStringSubmatch(s)
	if m == nil {
		return -1, false
	}
	var n int
	if _, err := fmt.Sscanf(m[1], "%d", &n); err != nil {
		return -1, false
	}
	return n, true
}
