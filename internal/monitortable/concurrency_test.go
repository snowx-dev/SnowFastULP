package monitortable

import (
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// TestRenderStyledConcurrentWithSetters hammers Render/RenderStyled from
// several goroutines (the per-tick TTY compose and the post-transition
// renders can overlap) while SetPct/SetStep/Start/Finish mutate rows, under
// -race. RenderStyled's colW merge must be race-free.
func TestRenderStyledConcurrentWithSetters(t *testing.T) {
	tbl := New()
	var wg sync.WaitGroup
	stop := make(chan struct{})

	// renderer goroutines: ticker + transition frames overlap
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					tbl.Render(10, 0) // exercise the grow-only merge too
					tbl.Render(10, 61+10*g)
					tbl.RenderStyled(10, 72+10*g, DefaultStyles())
					tbl.Fingerprint()
				}
			}
		}()
	}
	// poll goroutine: live pct + step labels of varying widths (forces colW
	// growth per render)
	wg.Add(1)
	go func() {
		defer wg.Done()
		steps := []string{"", "extracting", "checking-history", "deduping-shards"}
		n := 0
		for {
			select {
			case <-stop:
				return
			default:
				tbl.SetPct(0, float64(n%101)/100)
				tbl.SetStep(0, steps[n%len(steps)])
				n++
			}
		}
	}()
	// lifecycle goroutine: Start/Finish/Fail rows keep appearing (grow-only colW
	// merge has real work every render)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				i := tbl.Start(2, 4096)
				if i%2 == 0 {
					tbl.Finish(i, 2, 4096, 12, 3, 1)
				} else {
					tbl.Fail(i, 2, 4096, 0, 0, 0, "bad archive")
				}
			}
		}
	}()

	time.Sleep(300 * time.Millisecond)
	close(stop)
	wg.Wait()
}

// TestRenderStyledTruncationFullyResetsSGR pins that a narrow-width styled
// render never leaves an SGR sequence open at end of line: whenever the cut
// lands inside a colored fragment, the emitted line must be closed by a
// reset so no color leaks into the rest of the terminal line.
func TestRenderStyledTruncationFullyResetsSGR(t *testing.T) {
	old := termenv.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(old)

	tbl := probeTable(t)
	sgr := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	full := tbl.RenderStyled(10, 0, DefaultStyles())
	for _, fullLine := range full {
		fullW := len([]rune(stripANSI(fullLine)))
		for width := 1; width < fullW; width++ {
			for _, line := range tbl.RenderStyled(10, width, DefaultStyles()) {
				open := false
				for _, seq := range sgr.FindAllString(line, -1) {
					open = seq != "\x1b[0m"
				}
				if open {
					t.Errorf("width %d leaves SGR open (color leak): %q", width, line)
				}
			}
		}
	}
}
