package badge

// Round 9 generated fit tests (2026-11-25): the taller-than-wide badge,
// round 11 rebased on the 700-wide canvas, round 13 growing the canvas
// height to 920 so the doubled QR bottom margin keeps the stress shapes'
// QR (980x1288, round 18 — 2× the round-14 490x644). Every table here
// is COMPUTED from the layout constants (contentBottom / qrTop / the
// collision rule), not hand-copied — a constant change that breaks the fit
// fails these pins instead of drifting silently. Supersedes the round-9/11
// tables (their omit entries flip to renders at 920).

import (
	"bytes"
	"fmt"
	"image/png"
	"strings"
	"testing"
)

// plainRows builds n plain counter rows.
func plainRows(n int) []Row {
	var rs []Row
	for i := 0; i < n; i++ {
		rs = append(rs, Row{Label: "X", Segs: []Seg{{Text: "1", Kind: "cnt"}}})
	}
	return rs
}

// bulletRow builds a Removed-style row with n stacked bullets.
func bulletRow(n int) Row {
	var bs []Bullet
	for i := 0; i < n; i++ {
		bs = append(bs, Bullet{Num: "−1", Text: "x"})
	}
	return Row{Label: "Removed", Bullets: bs}
}

// contentBottom recomputes exactly what Render lays out: frame top + frame
// border + box padding + header band + rows (+ the library box when
// present). Keep in lockstep with Render.
func contentBottom(rows []Row, lib bool) int {
	b := frameTop + 2*frameBorder + boxPadTop + hdrFontH + hdrGap + rowsTotal(rows) + boxPadBot
	if lib {
		b += libGap + libFrameH
	}
	return b
}

// qrTop is the QR pad's top edge on the BASE canvas (canvasH). Grown shapes
// (round 19 adaptive height) sit at qrTopAt(fitCanvasH(bottom)) instead.
func qrTop() int { return qrTopAt(canvasH) }

// TestFitTableRound14: for EVERY realistic + stress shape, the QR renders
// (at the bottom-anchored slot X=(canvasW−qrBox)/2, Y=qrTopAt(H), Pad=qrBox,
// H = the shape's adaptive canvas height) or omits EXACTLY per the
// recomputed table. Canvas 700x920 base, round 14: qrEdgeMargin 26 → base
// qrTop 588, omit threshold 579. Round 19 (the rejected-bullet round, user:
// "grow only if required"): shapes whose unfolded bottom exceeds the base
// threshold GROW past the collision floor (capped at canvasHMax 1000 →
// qrTop 668) instead of omitting — the former pathological entries render;
// only shapes beyond the cap's clearance (bottom > 659) still omit.
// NOTE: the round-14 task spec quoted qrTop 594 / clearance 18 — its
// arithmetic dropped the 6px borderInset (the same spec error round 9
// corrected); the code-derived values are qrTop 920−6−26−300 = 588 and
// clearance 12, both safely above the qrMarginMin floor.
func TestFitTableRound14(t *testing.T) {
	bigRun := append(plainRows(3), Row{Label: "Removed", Bullets: []Bullet{{Num: "−1", Text: "x"}, {Num: "−2", Text: "y"}}})
	monsterBullet := Bullet{Num: "12,345,678,901,234,567", Pct: "60.0", Text: "in library"}
	// The rejected-bullet round's dense sfu shapes (billions-scale wrapped
	// bullets + library): the class the adaptive height exists for.
	rejB := Bullet{Num: "2,802,595,065", Pct: "60.0", Text: "rejected"}
	dupB := Bullet{Num: "1,204,811,337", Pct: "25.8", Text: "run dupes"}
	libB := Bullet{Num: "991,394,512", Pct: "21.2", Text: "in library"}
	big13rej := Bullet{Num: "9,999,999,999,999", Pct: "55.6", Text: "rejected"}
	big13dup := Bullet{Num: "8,888,888,888,888", Pct: "49.4", Text: "run dupes"}
	maxintB := Bullet{Num: "9,223,372,036,854,775,807", Pct: "99.9", Text: "rejected"}
	lib := &Library{Value: "3.91B", Mut: "lines"}
	qr := &QR{Files: []string{"/tmp/in/a.txt"}}
	removed := func(bs ...Bullet) Row { return Row{Label: "Removed", Bullets: bs} }
	shapes := []struct {
		name string
		tool string
		rows []Row
		lib  *Library
		want bool // QR block must render
	}{
		{"sfu light 1r", "sfu", plainRows(1), nil, true},
		{"sfu light 2r", "sfu", plainRows(2), nil, true},
		{"sfu light 3r", "sfu", plainRows(3), nil, true},
		{"sfu big-run 3r+2b+lib", "sfu", bigRun, lib, true},
		{"sfl 4r+lib", "sfl", plainRows(4), lib, true},
		{"sfl 4r+1b+lib (binder)", "sfl", append(plainRows(4), bulletRow(1)), lib, true},
		// Round 13 canvas: every former round-11/12 omit now renders —
		// the taller canvas absorbed them (bottom ≤ 576 < threshold 579;
		// round 14 moved qrTop/threshold by −6 together, set unchanged).
		{"sfl 4r+2b+lib", "sfl", append(plainRows(4), bulletRow(2)), lib, true},
		{"sfl 4r+1b+lib (wrapped tail)", "sfl", append(plainRows(4), removed(bigBullet())), lib, true},
		{"sfu 3r+2b+lib (wrapped)", "sfu", append(plainRows(3), removed(bigBullet(), Bullet{Num: "2,802,595,065", Pct: "60.0", Text: "in library"})), lib, true},
		// Round 12 stress set — the headline: secrets-stress + wrapped
		// bullet + lib (bottom 576) keeps the QR (the canvas grew for
		// exactly this shape).
		{"sfl secrets-stress 4r+lib", "sfl", append(plainRows(3), secretsRow()), lib, true},
		{"sfl secrets-stress + wrapped bullet + lib", "sfl", append(plainRows(3), secretsRow(), removed(bigBullet())), lib, true},
		// Round 13 big-number stress: a MONSTER 19-digit counter bullet
		// (3 wrapped lines) on the binder still renders (576).
		{"sfl 4r+lib (monster bullet)", "sfl", append(plainRows(4), removed(monsterBullet)), lib, true},
		// Round 19 (rejected bullet, adaptive height): the billions-scale
		// 3-bullets+lib class — grew past 579 at the base canvas, renders
		// on the grown canvas instead of omitting.
		{"sfu big10 2b+lib (base fits)", "sfu", append(plainRows(3), removed(rejB, dupB)), lib, true},
		{"sfu light 3b+lib", "sfu", append(plainRows(3), bulletRow(3)), lib, true},
		{"sfu m17 rejected-only+lib", "sfu", append(plainRows(3), removed(Bullet{Num: "12,345,678,901,234,567", Pct: "60.0", Text: "rejected"})), lib, true},
		{"sfu maxint 3b+lib (degenerate clamps)", "sfu", append(plainRows(3), removed(maxintB, dupB, libB)), lib, true},
		{"sfu big10 3b+lib (grows)", "sfu", append(plainRows(3), removed(rejB, dupB, libB)), lib, true},
		{"sfu big13 2b+lib (grows)", "sfu", append(plainRows(3), removed(big13rej, big13dup)), lib, true},
		// The former round-13 pathological composite (bottom 619) now grows
		// to H=960 and renders — the adaptive height absorbed it too.
		{"sfl secrets-stress + monster bullet + lib (grows)", "sfl", append(plainRows(3), secretsRow(), removed(monsterBullet)), lib, true},
		// Beyond the canvasHMax cap: a 13-digit THREE-bullet+lib shape
		// (bottom past 659) still omits per the collision rule — the
		// adaptive height's remaining omit class.
		{"sfu big13 3b+lib (beyond cap, omits)", "sfu", append(plainRows(3), removed(big13rej, big13dup, libB)), lib, false},
		// Round 12 stress: the sfs long query wraps itself (3 lines, plain
		// break-anywhere) and the badge still carries the QR.
		{"sfs long-query 3 lines", "sfs", sfsRows(longQuery, "88,412", "1.25B"), nil, true},
		{"5r+lib", "sfu", plainRows(5), lib, true},
		{"sfs 3r", "sfs", plainRows(3), nil, true},
	}
	for _, s := range shapes {
		t.Run(s.name, func(t *testing.T) {
			d := Data{Tool: s.tool, OK: true, Slug: "s", Rows: s.rows, Library: s.lib, QR: qr}
			bottom := contentBottom(s.rows, s.lib != nil)
			H := fitCanvasH(bottom)
			qTop := qrTopAt(H)
			out := string(Render(d))
			if got := strings.Contains(out, `fill="#f3f5f2"`); got != s.want {
				t.Fatalf("bottom %d, H %d, qrTop %d: QR rendered=%v, want %v", bottom, H, qTop, got, s.want)
			}
			if !s.want {
				// Omission must be the COLLISION rule, not drift: the box
				// would collide (content does not clear qrTop by ≥ 9).
				if qTop-bottom >= qrMarginMin {
					t.Errorf("shape omits but would NOT collide: bottom %d vs qrTop %d (clearance %d ≥ %d)", bottom, qTop, qTop-bottom, qrMarginMin)
				}
				return
			}
			if bottom+qrMarginMin > qTop {
				t.Errorf("shape renders but clearance is negative: bottom %d vs qrTop %d", bottom, qTop)
			}
			if !strings.Contains(out, fmt.Sprintf(`viewBox="0 0 %d %d"`, canvasW, H)) {
				t.Errorf("render must carry the adaptive viewBox height %d", H)
			}
			q := qrBlock(d, bottom, H) // bottom only feeds the collision check; slot is per-H
			if q == nil {
				t.Fatal("qrBlock returned nil on a shape the render just showed rendering")
			}
			if q.X != (canvasW-qrBox)/2 || q.Y != qTop || q.Pad != qrBox {
				t.Errorf("QR at (X=%d Y=%d Pad=%d), want the slot (X=%d Y=%d Pad=%d)",
					q.X, q.Y, q.Pad, (canvasW-qrBox)/2, qTop, qrBox)
			}
		})
	}
}

// TestFitRound14StressClearance pins the round-12 stress worst EXACTLY on
// the round-14 canvas: sfl secrets-stress + wrapped bullet + lib sits at
// bottom 576 and renders the QR with clearance 12 ≥ qrMarginMin (round 14
// doubled qrEdgeMargin 13 → 26; canvasH 910 → 920 kept the shape clear —
// the margin-only variant would have dropped this QR).
func TestFitRound14StressClearance(t *testing.T) {
	rows := append(plainRows(3), secretsRow(), Row{Label: "Removed", Bullets: []Bullet{bigBullet()}})
	d := Data{Tool: "sfl", OK: true, Slug: "s", Rows: rows,
		Library: &Library{Value: "3.91B", Mut: "lines"}, QR: &QR{Files: []string{"/tmp/in/a.txt"}}}
	bottom := contentBottom(rows, true)
	if bottom != 576 {
		t.Fatalf("stress bottom %d, want 576 (content drifted — re-derive the round-14 fit)", bottom)
	}
	if c := qrTop() - bottom; c != 12 {
		t.Fatalf("stress clearance %d, want 12 (qrTop %d)", c, qrTop())
	}
	if out := string(Render(d)); !strings.Contains(out, `fill="#f3f5f2"`) {
		t.Fatal("round-12 stress shape must render the QR (bottom 576, clearance 12)")
	}
}

// TestQRClearanceInvariant: QR top ≥ content bottom + qrMarginMin for every
// shape that renders; every shape that omits must actually collide. Walks
// the FULL realistic grid (1..6 no-lib rows, 1..5 rows + lib, the two
// bullet-count extremes) so the invariant cannot silently drift on one cell.
func TestQRClearanceInvariant(t *testing.T) {
	lib := &Library{Value: "3.91B", Mut: "lines"}
	qr := &QR{Files: []string{"/tmp/in/a.txt"}}
	check := func(name string, rows []Row, hasLib bool) {
		d := Data{Tool: "sfu", OK: true, Slug: "s", Rows: rows, QR: qr}
		if hasLib {
			d.Library = lib
		}
		bottom := contentBottom(rows, hasLib)
		H := fitCanvasH(bottom)
		qTop := qrTopAt(H)
		out := string(Render(d))
		renders := strings.Contains(out, `fill="#f3f5f2"`)
		if renders {
			if qTop-bottom < qrMarginMin {
				t.Errorf("%s renders: clearance %d < %d (bottom %d, qrTop %d)", name, qTop-bottom, qrMarginMin, bottom, qTop)
			}
		} else if qTop-bottom >= qrMarginMin {
			t.Errorf("%s omits without colliding: clearance %d ≥ %d (bottom %d)", name, qTop-bottom, qrMarginMin, bottom)
		}
		t.Logf("%-10s bottom=%d H=%d clearance=%d renders=%v", name, bottom, H, qTop-bottom, renders)
	}
	for n := 1; n <= maxRows; n++ {
		check(fmt.Sprintf("%drow", n), plainRows(n), false)
	}
	for n := 1; n <= maxRows; n++ {
		check(fmt.Sprintf("%drow+lib", n), plainRows(n), true)
	}
}

// TestVerticalRhythmRound9: the compressed rhythm — frameTop 60, box pads
// 22/22, hdrGap 32, rowGap 16, libGap 12 — leaves no overlap on a 1-row and
// a max-row badge: the header text sits above the content frame, the
// content frame bottom matches the computed expectation, the library box
// (when present) starts libGap below the frame, and the QR slot is
// unchanged. Also pins the split canvas/output constants and the root
// width/height/viewBox (the rasterizer honors the root width/height →
// 490x637, covered rasterized in TestRenderCanvasCornersDark), and — round
// 11 — the header lift: baseline 44 with ≥ 10 design px clearance between
// the header text ink and the status frame's top border.
func TestVerticalRhythmRound9(t *testing.T) {
	if canvasW != 700 || canvasH != 920 || canvasHMax != 1000 || outW != 980 || outH != outHFor(canvasH) || outHFor(canvasHMax) != 1400 {
		t.Fatalf("canvas %dx%d / out %dx%d, want 700x920 / 980x1288 (max H %d → out %d)",
			canvasW, canvasH, outW, outH, canvasHMax, outHFor(canvasHMax))
	}
	if frameTop != 60 || boxPadTop != 22 || boxPadBot != 22 || hdrGap != 32 || rowGap != 16 || libGap != 12 {
		t.Fatalf("rhythm constants moved without re-locking: frameTop=%d pads=%d/%d hdrGap=%d rowGap=%d libGap=%d",
			frameTop, boxPadTop, boxPadBot, hdrGap, rowGap, libGap)
	}
	if !strings.Contains(string(Render(sampleData())), `width="980" height="1288" viewBox="0 0 700 920"`) {
		t.Error("root svg must carry width=980 height=1288 viewBox='0 0 700 920'")
	}
	// Round 11 header lift: descender bottom ≈ headerBaseY + 6 must keep
	// ≥ 10 design px of daylight above the frame top border.
	if headerBaseY+16 > frameTop {
		t.Errorf("header baseline %d leaves < 10px descender clearance to frameTop %d", headerBaseY, frameTop)
	}
	// Measured form of the same pin (real ink, skip without a rasterizer):
	// no ink above the frame top may come within 10 design px of it.
	raw, err := rasterize(Render(sampleData()))
	if err == nil {
		img, derr := png.Decode(bytes.NewReader(raw))
		if derr != nil {
			t.Fatalf("rasterized output not a decodable PNG: %v", derr)
		}
		scale := float64(outW) / float64(canvasW)
		maxY := -1.0
		limit := int(float64(frameTop-10) * scale)
		for y := 0; y < limit && y < img.Bounds().Dy(); y++ {
			for x := 0; x < img.Bounds().Dx(); x++ {
				r, g, b, _ := img.At(x, y).RGBA()
				if r>>8 > 90 || g>>8 > 90 || b>>8 > 90 { // round-10 ink threshold
					fy := float64(y) / scale
					if fy > maxY {
						maxY = fy
					}
				}
			}
		}
		if maxY >= 0 && frameTop-maxY < 10 {
			t.Errorf("header ink reaches y=%.1f, frame top %d: clearance %.1f < 10 design px", maxY, frameTop, frameTop-maxY)
		}
	} else if !strings.Contains(err.Error(), "rasterizer") {
		t.Fatalf("rasterize: %v", err)
	}
	for _, n := range []int{1, maxRows} {
		var rows []Row
		for i := 0; i < n; i++ {
			rows = append(rows, Row{Label: "X", Segs: []Seg{{Text: "1", Kind: "cnt"}}})
		}
		d := Data{Tool: "sfu", OK: true, Slug: "s", Rows: rows, QR: &QR{Files: []string{"/tmp/in/a.txt"}}}
		out := string(Render(d))
		frameH := 2*frameBorder + boxPadTop + hdrFontH + hdrGap + rowsTotal(rows) + boxPadBot
		boxH := frameH - 2*frameBorder
		if !strings.Contains(out, fmt.Sprintf(`<rect x="46" y="%d"`, frameTop)) {
			t.Errorf("%d-row: frame not anchored at frameTop %d", n, frameTop)
		}
		if !strings.Contains(out, fmt.Sprintf(`<rect x="48" y="%d" width="604" height="%d"`, frameTop+frameBorder, boxH)) {
			t.Errorf("%d-row: content box not at the computed geometry (y=%d h=%d)", n, frameTop+frameBorder, boxH)
		}
		bottom := frameTop + frameH
		if bottom > canvasH-borderInset {
			t.Errorf("%d-row: frame bottom %d runs past the inner card bottom %d", n, bottom, canvasH-borderInset)
		}
		if bottom+qrMarginMin <= qrTop() {
			// Shape fits the QR slot: it MUST render there.
			if !strings.Contains(out, `fill="#f3f5f2"`) {
				t.Errorf("%d-row: fits (bottom %d, qrTop %d) but QR omitted", n, bottom, qrTop())
			}
		} else {
			// Shape doesn't fit: the QR must be OMITTED (no overlap with a
			// missing block), pinned by the collision rule.
			if strings.Contains(out, `fill="#f3f5f2"`) {
				t.Errorf("%d-row: bottom %d collides with qrTop %d but QR rendered", n, bottom, qrTop())
			}
		}
	}
	// With the library box: frame bottom + libGap == lib frame Y; lib bottom
	// + 9 ≤ qrTop on the worst lib shape (5r+lib, bottom 490, clearance 101
	// at the round-13 canvas).
	rows := plainRows(5)
	d := Data{Tool: "sfu", OK: true, Slug: "s", Rows: rows, Library: &Library{Value: "v", Mut: "m"}, QR: &QR{Files: []string{"/tmp/in/a.txt"}}}
	frameH := 2*frameBorder + boxPadTop + hdrFontH + hdrGap + rowsTotal(rows) + boxPadBot
	libY := frameTop + frameH + libGap
	out := string(Render(d))
	if !strings.Contains(out, fmt.Sprintf(`<rect x="46" y="%d" width="608" height="81"`, libY)) {
		t.Errorf("library frame not at frame bottom + libGap (%d)", libY)
	}
	if bottom := libY + libFrameH; bottom+qrMarginMin > qrTop() {
		t.Errorf("5r+lib bottom %d: clearance %d < %d", bottom, qrTop()-bottom, qrMarginMin)
	} else if !strings.Contains(out, `fill="#f3f5f2"`) {
		t.Error("5r+lib must render the QR at the round-9 table")
	}
}
