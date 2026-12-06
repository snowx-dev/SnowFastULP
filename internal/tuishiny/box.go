// Package tuishiny renders the F-style shiny unlock box for sfu/sfl summaries.
package tuishiny

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/lucasb-eyer/go-colorful"
)

const (
	Title = "HQ INPUT UNLOCK"
	// Body is two fixed lines so "high quality" never wraps mid-phrase.
	bodyLead = "You unlocked a shiny badge because of"
	hqPhrase = "high quality"
)

var (
	holoA, _ = colorful.Hex("#00E7FF")
	holoB, _ = colorful.Hex("#FF00E7")
)

// Box returns the cyan→magenta F unlock frame. Empty shinyPath → nil.
// uniquePct is 0–100 (e.g. 84.2). outerWidth is the terminal content width.
func Box(uniquePct float64, shinyPath string, outerWidth int) []string {
	if shinyPath == "" {
		return nil
	}
	if outerWidth < 40 {
		outerWidth = 40
	}
	boxW := outerWidth - 8
	if boxW < 36 {
		boxW = outerWidth
	}
	inner := boxW - 6

	title := gradRunes(Title, true)
	line1 := plain(bodyLead)
	line2 := styledBodyTail()
	stats := muted(fmt.Sprintf("unique %.1f%% ≥ 70%%", uniquePct))
	path := muted(trimPath(shinyPath, inner))

	rows := []string{title, line1, line2, stats, path}
	return prefix("    ", gradientBox(rows, boxW))
}

func gradientBox(innerLines []string, outerWidth int) []string {
	mid := holoA.BlendLuv(holoB, 0.5)
	midStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(mid.Hex()))
	inner := outerWidth - 6

	buildBorder := func(left, right string) string {
		var b strings.Builder
		for i := 0; i < outerWidth; i++ {
			t := 0.0
			if outerWidth > 1 {
				t = float64(i) / float64(outerWidth-1)
			}
			c := holoA.BlendLuv(holoB, t)
			ch := "─"
			switch i {
			case 0:
				ch = left
			case outerWidth - 1:
				ch = right
			}
			b.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(c.Hex())).Render(ch))
		}
		return b.String()
	}

	out := make([]string, 0, len(innerLines)+2)
	out = append(out, buildBorder("╭", "╮"))
	for _, ln := range innerLines {
		pad := inner - lipgloss.Width(ln)
		if pad < 0 {
			pad = 0
			ln = truncate(ln, inner)
		}
		out = append(out, midStyle.Render("│")+"  "+ln+strings.Repeat(" ", pad)+"  "+midStyle.Render("│"))
	}
	out = append(out, buildBorder("╰", "╯"))
	return out
}

func gradRunes(text string, bold bool) string {
	run := []rune(text)
	var b strings.Builder
	for i, r := range run {
		t := 0.0
		if len(run) > 1 {
			t = float64(i) / float64(len(run)-1)
		}
		c := holoA.BlendLuv(holoB, t)
		st := lipgloss.NewStyle().Foreground(lipgloss.Color(c.Hex()))
		if bold {
			st = st.Bold(true)
		}
		b.WriteString(st.Render(string(r)))
	}
	return b.String()
}

func styledBodyTail() string {
	// "the " + gradient("high quality") + "!"
	pre := plain("the ")
	mid := gradRunes(hqPhrase, false)
	suf := plain("!")
	return pre + mid + suf
}

func plain(s string) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color("#F2F8FC")).Render(s)
}

func muted(s string) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color("#888888")).Render(s)
}

func prefix(p string, lines []string) []string {
	out := make([]string, len(lines))
	for i, ln := range lines {
		out[i] = p + ln
	}
	return out
}

func trimPath(p string, max int) string {
	base := filepath.Base(p)
	if lipgloss.Width(base) <= max {
		return base
	}
	return truncate(base, max)
}

func truncate(s string, max int) string {
	if max <= 1 {
		return "…"
	}
	run := []rune(s)
	if len(run) <= max {
		return s
	}
	return string(run[:max-1]) + "…"
}
