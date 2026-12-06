package main

import (
	"strings"
	"testing"
)

func TestRenderHelpMatchesSnowFastLayout(t *testing.T) {
	help := renderHelp("sfl")

	want := []string{
		"SnowFastLog",
		"Usage:",
		"Examples:",
		"Args:",
		"Args (for nerds):",
		"Args (for devs):",
		// synopsis convention: CAPS placeholders + [] optionals, 4-space indent
		// (uniform with sfu/sfs)
		"Usage:\n    sfl INPUT_PATH [-o DIR]",
		"    sfl INPUT_PATH [-od DIR] [-p PASSWORD_OR_FILE]",
		"-o DIR",
		"Write extracted ULP lines to this folder. Must be an existing directory or end with `/` to create new dir.",
		"-od DIR",
		"Ingest extracted ULP lines into a new or existing sfu library.",
		"-p PASSWORD_OR_FILE",
		"Archive password or password-list file (one per line).",
		"-no-uri",
		"Save only host:login:password.",
		"-workers N",
		"Set parser/archive worker count.",
		"-debug",
		"Write a debug log for this run.",
		"Optional config:",
		"Capture env files, API key files, and tdata dirs",
		"Full list in docs",
	}
	for _, s := range want {
		if !strings.Contains(help, s) {
			t.Fatalf("help is missing %q\n\n%s", s, help)
		}
	}
	if strings.Contains(help, "Flags:") {
		t.Fatalf("help should not use flag.PrintDefaults layout\n\n%s", help)
	}
}

func TestRenderHelpIncludesHistoryControls(t *testing.T) {
	help := renderHelp("sfl")
	for _, want := range []string{"-history", "-history-path PATH", "Use this history database file (does not enable history)"} {
		if !strings.Contains(help, want) {
			t.Fatalf("help missing %q:\n%s", want, help)
		}
	}
}

func TestRenderHelpIncludesCookiesFlag(t *testing.T) {
	help := renderHelp("sfl")
	for _, want := range []string{"-cookies FILE", "one domain per line"} {
		if !strings.Contains(help, want) {
			t.Fatalf("help missing %q:\n%s", want, help)
		}
	}
}

func TestRenderHelpIncludesBadgeFlag(t *testing.T) {
	help := renderHelp("sfl")
	for _, want := range []string{"-badge [PATH]", "Write a badge of the run results"} {
		if !strings.Contains(help, want) {
			t.Fatalf("help missing %q:\n%s", want, help)
		}
	}
}

func TestRenderHelpIncludesSilentFlag(t *testing.T) {
	help := renderHelp("sfl")
	for _, want := range []string{
		"-silent",
		"Quiet mode: suppress live TUI, recaps, and interrupt prose; usage errors and -json survive",
		"usage errors and -json survive",
	} {
		if !strings.Contains(help, want) {
			t.Fatalf("help missing %q:\n%s", want, help)
		}
	}
}

func TestRenderHelpIncludesMonitorFlag(t *testing.T) {
	help := renderHelp("sfl")
	for _, want := range []string{"-monitor [TIME]",
		"Watch the input directory: poll every TIME (default 30s, bare number = seconds)",
	} {
		if !strings.Contains(help, want) {
			t.Fatalf("help missing %q:\n%s", want, help)
		}
	}
}

// M-4 pin: the tables mirror flag.* in main() by hand — -j and -debug-reject
// both exist and are honored (main.go workersAlias / debugReject), so they
// must be listed.
func TestRenderHelpIncludesWorkerAliasAndDebugReject(t *testing.T) {
	help := renderHelp("sfl")
	for _, want := range []string{
		"-j N",
		"Alias for -workers.",
		"-debug-reject",
		"Append library-ingest rejected lines to a file next to the ingest debug log.",
	} {
		if !strings.Contains(help, want) {
			t.Fatalf("help missing %q:\n%s", want, help)
		}
	}
}
