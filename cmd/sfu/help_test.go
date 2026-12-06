package main

import (
	"strings"
	"testing"
)

func TestRenderHelpUsesShortBeginnerFriendlyFlagDescriptions(t *testing.T) {
	help := renderHelp("sfu")

	want := []string{
		// synopsis convention: CAPS placeholders + [] optionals (uniform
		// with sfl/sfs)
		"sfu INPUT_PATH [-o DIR]",
		"-o DIR                  Write output files to this folder. Must be an existing directory or end with `/`.",
		"-od DIR                 Antipublic Library. Write and dedup against previous compressed results in this folder; this also compresses output.",
		"-zst                    One time compress the output with zstd.",
		"-del                    Delete input .txt files after a successful run.",
		"-no-uri                 Save only host:login:password.",
		"-no-tui                 Use plain text output instead of the live screen.",
		"-workers N              Set parser worker count.",
		"-j N                    Alias for -workers.",
		"-dedup N                Set dedup worker count.",
		"-buckets N              Set the number of temp buckets.",
		"-temp-dir PATH          Store temp files in this folder.",
		"-split-zst N            Split compressed output every N unique lines.",
		"-shared-zst             Also ingest shared .zst archives in the input (opt-in; config can disable).",
		"-loose                  Accept more input formats, with less strict parsing.",
		"-no-encoding-sniff      Skip encoding checks and read files as UTF-8.",
		"-debug                  Write a debug log for this run.",
		"-debug-reject           Write rejected input lines to a debug file.",
	}
	for _, s := range want {
		if !strings.Contains(help, s) {
			t.Fatalf("help is missing %q\n\n%s", s, help)
		}
	}

	tooVerbose := []string{
		"timestamped sfu_<ts>",
		".idx sidecars",
		"JSON / form-metadata",
		"A-B benchmark",
		"line-or-byte-offset",
	}
	for _, s := range tooVerbose {
		if strings.Contains(help, s) {
			t.Fatalf("help still contains verbose detail %q\n\n%s", s, help)
		}
	}

	// angle-bracket placeholder was replaced by the CAPS convention
	if strings.Contains(help, "<input-file-or-dir>") {
		t.Fatalf("help still uses the old <input-file-or-dir> synopsis:\n\n%s", help)
	}

	for _, want := range []string{
		"Optional config:",
	} {
		if !strings.Contains(help, want) {
			t.Fatalf("help is missing %q\n\n%s", want, help)
		}
	}
	for _, want := range []string{"-history-path PATH", "Use this history database file (does not enable history)"} {
		if !strings.Contains(help, want) {
			t.Fatalf("help is missing %q\n\n%s", want, help)
		}
	}
	for _, want := range []string{"-badge [PATH]", "Write a badge of the run results to this file or directory; bare -badge uses the CWD."} {
		if !strings.Contains(help, want) {
			t.Fatalf("help is missing %q\n\n%s", want, help)
		}
	}
}

// -odr is documented in the nerdy tier so library-mode users can find the
// dry-run preview without it cluttering the beginner block.
func TestRenderHelpIncludesODRInNerdyTier(t *testing.T) {
	help := renderHelp("sfu")
	for _, want := range []string{"-odr", "preview what a run would add to the library"} {
		if !strings.Contains(help, want) {
			t.Errorf("help missing %q\n\n%s", want, help)
		}
	}
	// it must NOT be in the primary tier (beginner block keeps -o/-od/-zst/...)
	// — the nerdy tier starts at this header, so -odr must appear after it.
	nerdyStart := strings.Index(help, "Args (for nerds):")
	if nerdyStart < 0 {
		t.Fatal("could not locate nerdy tier header in help")
	}
	if idx := strings.Index(help[:nerdyStart], "-odr"); idx >= 0 {
		t.Errorf("-odr should be in the nerdy tier, not the primary block:\n%s", help)
	}
}

// -shared-zst is a pro param documented in the nerdy tier (same pinned
// convention as -odr/-no-fast-path/-monitor above): the opt-in shared
// .zst ingest switch is script territory, not beginner-block material.
func TestRenderHelpIncludesSharedZstInNerdyTier(t *testing.T) {
	help := renderHelp("sfu")
	nerdyStart := strings.Index(help, "Args (for nerds):")
	if nerdyStart < 0 {
		t.Fatal("could not locate nerdy tier header in help")
	}
	if !strings.Contains(help[nerdyStart:], "Also ingest shared .zst archives in the input") {
		t.Fatalf("help missing -shared-zst description in nerdy tier:\n%s", help)
	}
	if strings.Contains(help[:nerdyStart], "-shared-zst") {
		t.Fatalf("-shared-zst should be in the nerdy tier, not primary block:\n%s", help)
	}
}

func TestRenderHelpIncludesNoFastPathInNerdyTier(t *testing.T) {
	help := renderHelp("sfu")
	nerdyStart := strings.Index(help, "Args (for nerds):")
	if nerdyStart < 0 {
		t.Fatal("could not locate nerdy tier header in help")
	}
	if !strings.Contains(help[nerdyStart:], "-no-fast-path") {
		t.Fatalf("help missing -no-fast-path in nerdy tier:\n%s", help)
	}
	if strings.Contains(help[:nerdyStart], "-no-fast-path") {
		t.Fatalf("-no-fast-path should be in nerdy tier, not primary block:\n%s", help)
	}
}

func TestRenderHelpIncludesHistoryControls(t *testing.T) {
	help := renderHelp("sfu")
	for _, want := range []string{"-history", "-history-path PATH"} {
		if !strings.Contains(help, want) {
			t.Fatalf("help missing %q:\n%s", want, help)
		}
	}
}

// -monitor and -silent are documented in the nerdy tier (§II.12): script and
// daemon territory, not beginner-block material — same pinned convention as
// -odr/-no-fast-path above.
func TestRenderHelpIncludesMonitorAndSilentInNerdyTier(t *testing.T) {
	help := renderHelp("sfu")
	nerdyStart := strings.Index(help, "Args (for nerds):")
	if nerdyStart < 0 {
		t.Fatal("could not locate nerdy tier header in help")
	}
	if !strings.Contains(help[nerdyStart:], "Watch the input directory: poll every TIME (default 30s, bare number = seconds)") {
		t.Errorf("help missing monitor interval description:\n%s", help)
	}
	for _, want := range []string{"-monitor [TIME]", "-silent"} {
		if !strings.Contains(help[nerdyStart:], want) {
			t.Errorf("help missing %q in nerdy tier:\n%s", want, help)
		}
		if idx := strings.Index(help[:nerdyStart], strings.Fields(want)[0]); idx >= 0 {
			t.Errorf("%q should be in the nerdy tier, not the primary block:\n%s", want, help)
		}
	}
}
