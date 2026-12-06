package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/snowx-dev/SnowFastULP/internal/cliargs"
	"github.com/snowx-dev/SnowFastULP/internal/config"
	"github.com/snowx-dev/SnowFastULP/internal/version"
	"golang.org/x/term"
)

// hand-rolled help (not flag.PrintDefaults) so we control placeholders,
// muted suffixes, and 80-col layout. args[] tables mirror flag.* in main()
// and are kept in sync by hand.

// -h/--help → stdout, parse-error usage → stderr. non-TTY flips lipgloss
// profile to Ascii so log files dont fill with ANSI escapes.
func printHelp(bin string, w io.Writer) {
	if w == nil {
		w = helpDefaultWriter()
	}
	if f, ok := w.(*os.File); ok && !term.IsTerminal(int(f.Fd())) {
		prev := lipgloss.DefaultRenderer().ColorProfile()
		lipgloss.DefaultRenderer().SetColorProfile(termenv.Ascii)
		defer lipgloss.DefaultRenderer().SetColorProfile(prev)
	}
	fmt.Fprint(w, renderHelp(bin))
}

// swappable for tests
var helpDefaultWriter = func() io.Writer { return os.Stderr }

func renderHelp(bin string) string {
	type argDef struct{ flag, ph, desc string }

	primary := []argDef{
		{"-o", "DIR", "Write output files to this folder. Must be an existing directory or end with `/`."},
		{"-od", "DIR", "Antipublic Library. Write and dedup against previous compressed results in this folder; this also compresses output."},
		{"-zst", "", "One time compress the output with zstd."},
		{"-del", "", "Delete input .txt files after a successful run."},
		{"-no-uri", "", "Save only host:login:password."},
		{"-no-tui", "", "Use plain text output instead of the live screen."},
		{"-bell", "", "Play a short sound when the run finishes."},
	}
	nerds := []argDef{
		{"-odr", "DIR", "Dry run. Like -od but write nothing; preview what a run would add to the library."},
		{"-workers", "N", "Set parser worker count."},
		{"-j", "N", "Alias for -workers."},
		{"-dedup", "N", "Set dedup worker count."},
		{"-buckets", "N", "Set the number of temp buckets."},
		{"-temp-dir", "PATH", "Store temp files in this folder."},
		{"-split-zst", "N", "Split compressed output every N unique lines."},
		{"-shared-zst", "", "Also ingest shared .zst archives in the input (opt-in; config can disable)."},
		{"-loose", "", "Accept more input formats, with less strict parsing."},
		{"-parse-delims", "SEP", "Replace the parser: split lines as url<SEP>login<SEP>password (exactly 3 fields)."},
		{"-parse-rules", "FILE", "Replace the parser: regexps with named groups url|host/login/password, one per line."},
		{"-no-encoding-sniff", "", "Skip encoding checks and read files as UTF-8."},
		{"-no-fast-path", "", "Disable the single-goroutine fast path (debugging)."},
		{"-history", "", "Skip sources already completed in the shared history database."},
		{"-history-path", "PATH", "Use this history database file (does not enable history)."},
		{"-json", "", "Stream live stats as NDJSON (stdout, or a file with -json FILE)."},
		{"-json-every", "DURATION", "Update interval for -json (default 800ms, minimum 200ms)."},
		{"-badge", "[PATH]", "Write a badge of the run results to this file or directory; bare -badge uses the CWD."},
		{"-monitor", "[TIME]", "Watch the input directory: poll every TIME (default 30s, bare number = seconds)"},
		{"-silent", "", "Quiet mode: suppress live TUI, recaps, and interrupt prose; usage errors and -json survive."},
	}
	devs := []argDef{
		{"-debug", "", "Write a debug log for this run."},
		{"-debug-reject", "", "Write rejected input lines to a debug file."},
		{"-no-update-check", "", "Disable background update availability check."},
	}

	// fixed flag col, computed off unstyled length (SGR escapes would skew)
	flagCol := 0
	for _, a := range append(append(append([]argDef{}, primary...), nerds...), devs...) {
		w := len(a.flag)
		if a.ph != "" {
			w += 1 + len(a.ph)
		}
		if w > flagCol {
			flagCol = w
		}
	}
	flagCol += 4

	var b strings.Builder

	b.WriteString(phaseStyle.Render("SnowFastULP") + " " + mutedStyle.Render(version.String) + "\n")
	b.WriteString("\nTurbo ULP filter & de-duper.\nFire-and-forget: defaults are auto-tuned.\n\n")

	b.WriteString(labelStyle.Render("Usage:") + "\n")
	b.WriteString("    " + phaseStyle.Render(bin) + " " +
		byteStyle.Render("INPUT_PATH") + " " +
		mutedStyle.Render("[-o DIR]") + "\n")
	b.WriteString(mutedStyle.Render("    Optional config: "+config.DefaultPathHint()) + "\n\n")

	b.WriteString(labelStyle.Render("Commands:") + "\n")
	b.WriteString("    " + phaseStyle.Render(bin) + " update   " +
		mutedStyle.Render("# upgrade sfu, sfs & sfl to the latest release; --dry-run previews") + "\n\n")

	b.WriteString(labelStyle.Render("Examples:") + "\n")
	b.WriteString("    " + phaseStyle.Render(bin) + " ./logins.txt\n")
	b.WriteString("    " + phaseStyle.Render(bin) + " ./mydir/ -o ./out/\n")
	b.WriteString("    " + phaseStyle.Render(bin) + " ./mydir/ -o ./cleaned/\n")
	b.WriteString("    " + phaseStyle.Render(bin) + " ./mydir/ -zst -split-zst 0\n")
	b.WriteString("    " + phaseStyle.Render(bin) + " ./mydir/ -zst -no-uri\n")
	b.WriteString("    " + phaseStyle.Render(bin) + " ./mydir/ -od ./library/   " +
		mutedStyle.Render("# dedup against past archives in ./library/") + "\n\n")

	b.WriteString(labelStyle.Render("Args:") + "\n")
	for _, a := range primary {
		b.WriteString(renderArgLine(a.flag, a.ph, a.desc, flagCol, countStyle, byteStyle) + "\n")
	}

	// nerds + devs render muted so the eye lands on primary first
	b.WriteString("\n" + labelStyle.Render("Args (for nerds):") + "\n")
	for _, a := range nerds {
		b.WriteString(renderArgLine(a.flag, a.ph, a.desc, flagCol, mutedStyle, mutedStyle) + "\n")
	}

	b.WriteString("\n" + labelStyle.Render("Args (for devs):") + "\n")
	for _, a := range devs {
		b.WriteString(renderArgLine(a.flag, a.ph, a.desc, flagCol, mutedStyle, mutedStyle) + "\n")
	}
	return b.String()
}

// "    -flag PH    desc (suffix)". trailing parens always muted.
// padding off unstyled len so SGR doesnt skew alignment.
func renderArgLine(flagName, ph, desc string, flagCol int, flagStyle, phStyle lipgloss.Style) string {
	flagText := flagName
	styled := flagStyle.Render(flagName)
	if ph != "" {
		flagText += " " + ph
		styled += " " + phStyle.Render(ph)
	}
	main, suffix := cliargs.SplitTrailingParen(desc)
	line := "    " + styled + strings.Repeat(" ", flagCol-len(flagText)) + main
	if suffix != "" {
		line += mutedStyle.Render(suffix)
	}
	return line
}
