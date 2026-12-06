package tuiframe

import (
	"strings"
	"testing"
)

// Unit pins for the line-diff Emitter (frame-diff round, 2026-12-02). Every
// test builds its own Emitter — no package state, order-independent. The
// full-repaint path must be byte-identical to Compose for every shape.

func TestEmitterFirstEmitMatchesCompose(t *testing.T) {
	shapes := [][]string{
		{""},
		{"", "header"},
		{"a", "b"},
		{"x", "y", "z"},
		{"", "", ""},
	}
	for i, lines := range shapes {
		for _, maxRows := range []int{0, 1, 2, 3, -1} {
			e := &Emitter{}
			if got := e.Emit(lines, maxRows, 86); got != Compose(lines, maxRows) {
				t.Fatalf("shape %d maxRows %d: first Emit must be byte-identical to Compose:\n%q", i, maxRows, got)
			}
		}
	}
}

func TestEmitterClampMatchesCompose(t *testing.T) {
	lines := []string{"1", "2", "3", "4", "5"}
	e := &Emitter{}
	if got := e.Emit(lines, 3, 86); got != Compose(lines, 3) {
		t.Fatalf("clamped first Emit must equal Compose:\n%q", got)
	}
}

func TestEmitterIdenticalEmitsNothing(t *testing.T) {
	lines := []string{"a", "b", "c"}
	e := &Emitter{}
	e.Emit(lines, 0, 86)
	if got := e.Emit(lines, 0, 86); got != "" {
		t.Fatalf("unchanged frame must emit nothing: %q", got)
	}
}

func TestEmitterMidRowChangedFragment(t *testing.T) {
	e := &Emitter{}
	e.Emit([]string{"a", "b", "c"}, 0, 86)
	got := e.Emit([]string{"a", "b2", "c"}, 0, 86)
	want := cursorHome + "\x1b[2;1H" + clearLine + "b2"
	if got != want {
		t.Fatalf("one changed mid row must emit exactly CUP+clear+content:\n got %q\nwant %q", got, want)
	}
}

func TestEmitterFirstRowChangedFragment(t *testing.T) {
	e := &Emitter{}
	e.Emit([]string{"a", "b"}, 0, 86)
	got := e.Emit([]string{"a2", "b"}, 0, 86)
	// row 1 needs no CUP: cursorHome already anchors there.
	if want := cursorHome + clearLine + "a2"; got != want {
		t.Fatalf("first-row fragment must be cursorHome+clear+content:\n got %q\nwant %q", got, want)
	}
}

func TestEmitterLastRowChangedFragment(t *testing.T) {
	e := &Emitter{}
	e.Emit([]string{"a", "b"}, 0, 86)
	got := e.Emit([]string{"a", "b2"}, 0, 86)
	if want := cursorHome + "\x1b[2;1H" + clearLine + "b2"; got != want {
		t.Fatalf("last-row fragment must carry no eraseBelow:\n got %q\nwant %q", got, want)
	}
}

func TestEmitterShorterRewriteCoveredByClear(t *testing.T) {
	e := &Emitter{}
	e.Emit([]string{"aa", "bb"}, 0, 86)
	got := e.Emit([]string{"aa", "b"}, 0, 86)
	if want := cursorHome + "\x1b[2;1H" + clearLine + "b"; got != want {
		t.Fatalf("a shorter rewrite still emits clearLine+content (EL2 covers the stale tail):\n got %q\nwant %q", got, want)
	}
}

func TestEmitterCountChangeFullRepaint(t *testing.T) {
	e := &Emitter{}
	e.Emit([]string{"a", "b"}, 0, 86)
	shrink := e.Emit([]string{"a"}, 0, 86)
	if shrink != Compose([]string{"a"}, 0) {
		t.Fatalf("row-count shrink must be a full repaint:\n%q", shrink)
	}
	grow := e.Emit([]string{"a", "b", "c"}, 0, 86)
	if grow != Compose([]string{"a", "b", "c"}, 0) {
		t.Fatalf("row-count growth must be a full repaint:\n%q", grow)
	}
}

func TestEmitterMaxRowsAndWidthChangeFullRepaint(t *testing.T) {
	e := &Emitter{}
	e.Emit([]string{"a", "b"}, 5, 86)
	if got := e.Emit([]string{"a", "b"}, 4, 86); got != Compose([]string{"a", "b"}, 4) {
		t.Fatalf("maxRows change must be a full repaint:\n%q", got)
	}
	// same rows, new width: the terminal reflowed them — repaint.
	if got := e.Emit([]string{"a", "b"}, 4, 80); got != Compose([]string{"a", "b"}, 4) {
		t.Fatalf("width change must be a full repaint:\n%q", got)
	}
	// back to the remembered width: diffs again.
	if got := e.Emit([]string{"a2", "b"}, 4, 80); got == "" {
		t.Fatal("same-width changed row must still emit a fragment")
	}
	if got := e.Emit([]string{"a2", "b"}, 4, 86); got != Compose([]string{"a2", "b"}, 4) {
		t.Fatalf("returning to the previous width must repaint:\n%q", got)
	}
}

func TestEmitterResetForcesFullRepaint(t *testing.T) {
	e := &Emitter{}
	e.Emit([]string{"a", "b"}, 0, 86)
	e.Reset()
	if got := e.Emit([]string{"a", "b"}, 0, 86); got != Compose([]string{"a", "b"}, 0) {
		t.Fatalf("post-Reset Emit must be a full repaint:\n%q", got)
	}
}

func TestEmitterEmptyLinesLeavesState(t *testing.T) {
	e := &Emitter{}
	e.Emit([]string{"a", "b"}, 0, 86)
	if got := e.Emit(nil, 0, 86); got != "" {
		t.Fatalf("empty input must emit nothing: %q", got)
	}
	if got := e.Emit([]string{"a", "b"}, 0, 86); got != "" {
		t.Fatalf("state must survive an empty-frame call: %q", got)
	}
}

// Chain test: full → fragment → shrink → fragment over the new length — every
// emission must keep the screen consistent with a full repaint of the same
// sequence (the fragment's CUP lands on the row the full path would write).
func TestEmitterChainTracksState(t *testing.T) {
	e := &Emitter{}
	seq := []struct {
		lines []string
		full  bool
	}{
		{[]string{"h", "r1", "f"}, true},
		{[]string{"h", "r2", "f"}, false},
		{[]string{"h", "r2"}, true},
		{[]string{"h2", "r2"}, false},
	}
	for i, s := range seq {
		got := e.Emit(s.lines, 0, 86)
		if s.full {
			if got != Compose(s.lines, 0) {
				t.Fatalf("step %d must be a full repaint:\n%q", i, got)
			}
			continue
		}
		if got == "" {
			t.Fatalf("step %d must emit a fragment", i)
		}
		// fragment cursor discipline: starts at cursorHome, every row write
		// is CUP+clearLine+content with no eraseBelow.
		if !strings.HasPrefix(got, cursorHome) {
			t.Fatalf("step %d fragment must start at cursorHome: %q", i, got)
		}
		if strings.Contains(got, eraseBelow) {
			t.Fatalf("step %d fragment must not erase below: %q", i, got)
		}
	}
}
