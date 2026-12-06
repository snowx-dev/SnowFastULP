package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"github.com/snowx-dev/SnowFastULP/internal/config"
	"github.com/snowx-dev/SnowFastULP/internal/version"
	"golang.org/x/term"
)

// -h/--help → stdout, parse-error usage → stderr. Non-TTY flips the lipgloss
// profile to Ascii so redirected help/log files don't fill with ANSI escapes.
func printHelp(bin string, w io.Writer) {
	if w == nil {
		w = os.Stderr
	}
	if f, ok := w.(*os.File); ok && !term.IsTerminal(int(f.Fd())) {
		prev := lipgloss.DefaultRenderer().ColorProfile()
		lipgloss.DefaultRenderer().SetColorProfile(termenv.Ascii)
		defer lipgloss.DefaultRenderer().SetColorProfile(prev)
	}
	fmt.Fprint(w, renderHelp(bin))
}

func renderHelp(bin string) string {
	type argDef struct{ flag, ph, desc string }
	primary := []argDef{
		{"-o", "DIR", "Write extracted ULP lines to this folder. Must be an existing directory or end with `/` to create new dir."},
		{"-od", "DIR", "Ingest extracted ULP lines into a new or existing sfu library."},
		{"-p", "PASSWORD_OR_FILE", "Archive password or password-list file (one per line)."},
		{"-zst", "", "Compress classic output with zstd."},
		{"-no-uri", "", "Save only host:login:password."},
		{"-no-tui", "", "Use plain text output instead of the live screen."},
		{"-bell", "", "Play a short sound when the run finishes."},
	}
	nerds := []argDef{
		{"-odr", "DIR", "Dry run. Like -od but write nothing; preview what a run would add to the library."},
		{"-workers", "N", "Set parser/archive worker count."},
		{"-j", "N", "Alias for -workers."},
		{"-temp-dir", "PATH", "Store temp files in this folder."},
		{"-del", "", "Delete source archives/files after a successful run."},
		{"-loose", "", "High-recall parser: also accept bare host/IP forms and other less precise shapes."},
		{"-history", "", "Skip sources already completed in the shared history database."},
		{"-history-path", "PATH", "Use this history database file (does not enable history)."},
	}
	nerds = append(nerds,
		argDef{"-env", "", "Capture env files, API key files, and tdata dirs into <out>/sfl_<date>_<id>_secrets/. Full list in docs."},
		argDef{"-cookies", "FILE", "Extract cookie sessions for these domains (one domain per line)."},
		argDef{"-json", "", "Stream live stats as NDJSON (stdout, or a file with -json FILE)."},
		argDef{"-json-every", "DURATION", "Update interval for -json (default 800ms, minimum 200ms)."},
		argDef{"-badge", "[PATH]", "Write a badge of the run results to this file or directory; bare -badge uses the CWD."},
		argDef{"-monitor", "[TIME]", "Watch the input directory: poll every TIME (default 30s, bare number = seconds)"},
		argDef{"-silent", "", "Quiet mode: suppress live TUI, recaps, and interrupt prose; usage errors and -json survive."},
	)
	devs := []argDef{
		{"-debug", "", "Write a debug log for this run."},
		{"-debug-reject", "", "Append library-ingest rejected lines to a file next to the ingest debug log."},
		{"-no-update-check", "", "Disable background update availability check."},
	}

	// fixed flag col, computed off unstyled length (SGR escapes would skew it)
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
	b.WriteString(sflTitleStyle.Render("SnowFastLog") + " " + sflMutedStyle.Render(version.String) + "\n")
	b.WriteString("\nExtract stealer logs into clean ULP lines.\n\n")

	b.WriteString(sflLabelStyle.Render("Usage:") + "\n")
	b.WriteString("    " + sflOkStyle.Render(bin) + " " + sflWarnStyle.Render("INPUT_PATH") + " " +
		sflMutedStyle.Render("[-o DIR]") + "\n")
	b.WriteString("    " + sflOkStyle.Render(bin) + " " + sflWarnStyle.Render("INPUT_PATH") + " " +
		sflMutedStyle.Render("[-od DIR] [-p PASSWORD_OR_FILE]") + "\n")
	b.WriteString(sflMutedStyle.Render("    Optional config: "+config.DefaultPathHint()) + "\n\n")

	b.WriteString(sflLabelStyle.Render("Commands:") + "\n")
	b.WriteString("    " + sflOkStyle.Render(bin) + " update   " +
		sflMutedStyle.Render("# upgrade sfu, sfs & sfl to the latest release; --dry-run previews") + "\n\n")

	b.WriteString(sflLabelStyle.Render("Examples:") + "\n")
	b.WriteString("    " + sflOkStyle.Render(bin) + " ./extracted-log/ -o ./ulp/\n")
	b.WriteString("    " + sflOkStyle.Render(bin) + " ./archives/ -od ./library/ -p common-passwords.txt\n\n")

	appendSection := func(title string, args []argDef, flagStyle, phStyle lipgloss.Style) {
		b.WriteString(sflLabelStyle.Render(title+":") + "\n")
		for _, a := range args {
			b.WriteString(renderArgLine(a.flag, a.ph, a.desc, flagCol, flagStyle, phStyle) + "\n")
		}
		b.WriteString("\n")
	}
	// primary stands out; nerds/devs render muted so the eye lands on primary.
	appendSection("Args", primary, sflOkStyle, sflWarnStyle)
	appendSection("Args (for nerds)", nerds, sflMutedStyle, sflMutedStyle)
	appendSection("Args (for devs)", devs, sflMutedStyle, sflMutedStyle)
	return b.String()
}

// "    -flag PH    desc". Padding is computed off the unstyled length so SGR
// escapes don't skew the flag column.
func renderArgLine(flagName, ph, desc string, flagCol int, flagStyle, phStyle lipgloss.Style) string {
	flagText := flagName
	styled := flagStyle.Render(flagName)
	if ph != "" {
		flagText += " " + ph
		styled += " " + phStyle.Render(ph)
	}
	line := "    " + styled
	if pad := flagCol - len(flagText); pad > 0 {
		line += strings.Repeat(" ", pad)
	}
	return line + desc
}
