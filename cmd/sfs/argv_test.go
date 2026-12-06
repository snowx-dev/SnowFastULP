package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/cliargs"
)

// FlagSet sfs would register, passed explicit to SplitPositional to
// avoid the -count>1 panic from swapping flag.CommandLine
func newSFSTestFS() *flag.FlagSet {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.String("o", "", "output file")
	fs.Bool("s", false, "stream")
	fs.Bool("txt", false, "txt mode")
	fs.Bool("silent", false, "silent")
	fs.Bool("clean", false, "clean")
	fs.Bool("debug", false, "debug")
	fs.Int("j", 0, "workers")
	return fs
}

func TestSplitPositional(t *testing.T) {
	fs := newSFSTestFS()
	flags, pos := cliargs.SplitPositional([]string{"needle", "-o", "out.txt", "-silent"}, fs)
	if len(pos) != 1 || pos[0] != "needle" {
		t.Fatalf("pos = %v", pos)
	}
	foundO := false
	for _, f := range flags {
		if f == "-o" || f == "out.txt" || f == "-silent" {
			foundO = true
		}
	}
	if !foundO {
		t.Fatalf("flags = %v", flags)
	}
}

func TestSplitPositionalTxtFlag(t *testing.T) {
	fs := newSFSTestFS()
	flags, pos := cliargs.SplitPositional([]string{"-txt", "-s", "pat"}, fs)
	if len(pos) != 1 || pos[0] != "pat" {
		t.Fatalf("pos = %v", pos)
	}
	hasTxt := false
	for _, f := range flags {
		if f == "-txt" || f == "-s" {
			hasTxt = true
		}
	}
	if !hasTxt {
		t.Fatalf("flags = %v", flags)
	}
}

func TestSplitPositionalPatternAfterFlags(t *testing.T) {
	fs := newSFSTestFS()
	flags, pos := cliargs.SplitPositional([]string{"-o", "hits.txt", "pattern"}, fs)
	if len(pos) != 1 || pos[0] != "pattern" {
		t.Fatalf("pos = %v", pos)
	}
	if len(flags) < 2 {
		t.Fatalf("flags = %v", flags)
	}
}

func TestSplitPositionalDirAndPattern(t *testing.T) {
	fs := newSFSTestFS()
	_, pos := cliargs.SplitPositional([]string{"./library", "needle", "-o", "out.txt"}, fs)
	if len(pos) != 2 || pos[0] != "./library" || pos[1] != "needle" {
		t.Fatalf("pos = %v", pos)
	}
}

func TestParseSearchArgsPatternOnly(t *testing.T) {
	args, err := parseSearchArgsMode([]string{"needle"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if args.Root != "." || args.Pattern != "needle" {
		t.Fatalf("args = %+v", args)
	}
}

func TestParseSearchArgsDirAndPattern(t *testing.T) {
	dir := t.TempDir()
	args, err := parseSearchArgsMode([]string{dir, "needle"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if args.Root != dir || args.Pattern != "needle" {
		t.Fatalf("args = %+v", args)
	}
}

func TestParseSearchArgsRejectsFileAsDir(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "logins.zst")
	if err := os.WriteFile(file, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := parseSearchArgsMode([]string{file, "pattern"}, false, false)
	if err == nil {
		t.Fatal("expected error when first arg is a regular file")
	}
	if !strings.Contains(err.Error(), "must be a directory") {
		t.Fatalf("error = %v; want substring 'must be a directory'", err)
	}
}

func TestParseSearchArgsDirWithoutPattern(t *testing.T) {
	dir := t.TempDir()
	_, err := parseSearchArgsMode([]string{dir}, false, false)
	if err == nil {
		t.Fatal("expected error for directory without pattern")
	}
}

func TestParseSearchArgsStarPattern(t *testing.T) {
	args, err := parseSearchArgsMode([]string{"*"}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if args.Pattern != "*" {
		t.Fatalf("pattern = %q, want *", args.Pattern)
	}
}

func TestParseSearchArgsMissing(t *testing.T) {
	_, err := parseSearchArgsMode(nil, false, false)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestParseSearchArgsTooMany(t *testing.T) {
	_, err := parseSearchArgsMode([]string{"a", "b", "c"}, false, false)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestParseSearchArgsFMode(t *testing.T) {
	dir := t.TempDir()
	args, err := parseSearchArgsMode(nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if args.Root != "" || args.Pattern != "" {
		t.Fatalf("args = %+v, want empty root", args)
	}

	args, err = parseSearchArgsMode([]string{dir}, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if args.Root != dir || args.Pattern != "" {
		t.Fatalf("args = %+v", args)
	}

	_, err = parseSearchArgsMode([]string{"needle"}, true, false)
	if err == nil || !strings.Contains(err.Error(), "must be a directory") {
		t.Fatalf("err = %v, want directory rejection", err)
	}

	_, err = parseSearchArgsMode([]string{dir, "needle"}, true, false)
	if err == nil || !strings.Contains(err.Error(), "cannot pass a PATTERN") {
		t.Fatalf("err = %v, want PATTERN rejection", err)
	}

	_, err = parseSearchArgsMode([]string{dir, "a", "b"}, true, false)
	if err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("err = %v, want too many", err)
	}
}

// txtMode accepts a file root interchangeably with a dir. A lone positional
// is ALWAYS the PATTERN — even one naming an existing CWD file (the corpus
// comes from [sfs].dir or CWD) — and a missing path names the path itself
// (a trailing slash on an existing file stats as missing too).
func TestParseSearchArgsTxtMode(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "logins.txt")
	if err := os.WriteFile(file, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "nope.txt")

	t.Run("file+pattern accepted", func(t *testing.T) {
		args, err := parseSearchArgsMode([]string{file, "needle"}, false, true)
		if err != nil {
			t.Fatal(err)
		}
		if args.Root != file || args.Pattern != "needle" {
			t.Fatalf("args = %+v", args)
		}
	})
	t.Run("file alone is a usage error", func(t *testing.T) {
		// A lone positional naming an EXISTING file under -txt was meant as
		// the root; falling through would discard it and pattern-search
		// [sfs].dir/CWD with the file's PATH as the pattern (silent 0-hit
		// exit 0 — the argv-modes reference's known defect, now gated).
		_, err := parseSearchArgsMode([]string{file}, false, true)
		if err == nil {
			t.Fatal("expected error for a lone existing file under -txt")
		}
		for _, want := range []string{`file "` + file + `" given but no pattern`, "usage: sfs -txt [DIR] PATTERN"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v; want substring %q", err, want)
			}
		}
	})
	t.Run("missing path", func(t *testing.T) {
		_, err := parseSearchArgsMode([]string{missing, "p"}, false, true)
		if err == nil || !strings.Contains(err.Error(), "no such path:") {
			t.Fatalf("err = %v, want no such path", err)
		}
	})
	t.Run("trailing slash on existing file", func(t *testing.T) {
		_, err := parseSearchArgsMode([]string{file + "/", "p"}, false, true)
		if err == nil || !strings.Contains(err.Error(), "no such path:") {
			t.Fatalf("err = %v, want no such path", err)
		}
	})
	t.Run("dir+pattern unchanged", func(t *testing.T) {
		args, err := parseSearchArgsMode([]string{dir, "needle"}, false, true)
		if err != nil {
			t.Fatal(err)
		}
		if args.Root != dir || args.Pattern != "needle" {
			t.Fatalf("args = %+v", args)
		}
	})
	t.Run("dir alone unchanged", func(t *testing.T) {
		_, err := parseSearchArgsMode([]string{dir}, false, true)
		if err == nil || !strings.Contains(err.Error(), "directory") {
			t.Fatalf("err = %v, want directory-no-pattern", err)
		}
	})
	t.Run("bare pattern unchanged", func(t *testing.T) {
		args, err := parseSearchArgsMode([]string{"needle"}, false, true)
		if err != nil {
			t.Fatal(err)
		}
		if args.Root != "." || args.Pattern != "needle" {
			t.Fatalf("args = %+v", args)
		}
	})
	t.Run("non-txt file+pattern still rejected", func(t *testing.T) {
		_, err := parseSearchArgsMode([]string{file, "p"}, false, false)
		if err == nil || !strings.Contains(err.Error(), "must be a directory") {
			t.Fatalf("err = %v, want must be a directory", err)
		}
	})
	t.Run("non-txt missing still no such directory", func(t *testing.T) {
		_, err := parseSearchArgsMode([]string{missing, "p"}, false, false)
		if err == nil || !strings.Contains(err.Error(), "no such directory:") {
			t.Fatalf("err = %v, want no such directory", err)
		}
	})
}

// F3: -f accepts a positional single-file root in txt mode only — a file
// root without -txt, and any missing path, keep the usage refusal.
func TestParseSearchArgsFModeTxtFileRoot(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "source.txt")
	if err := os.WriteFile(file, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "nope.txt")

	args, err := parseSearchArgsMode([]string{file}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if args.Root != file || args.Pattern != "" {
		t.Fatalf("args = %+v, want file root", args)
	}

	_, err = parseSearchArgsMode([]string{file}, true, false)
	if err == nil || !strings.Contains(err.Error(), "must be a directory or, with -txt, a file") {
		t.Fatalf("err = %v, want dir-or-txt-file rejection", err)
	}

	_, err = parseSearchArgsMode([]string{missing}, true, true)
	if err == nil || !strings.Contains(err.Error(), "must be a directory or, with -txt, a file") {
		t.Fatalf("err = %v, want rejection for missing path", err)
	}
}

func TestApplyFModeRoot(t *testing.T) {
	if got := applyFModeRoot("/given", "/cfg"); got != "/given" {
		t.Fatalf("positional should win: %q", got)
	}
	if got := applyFModeRoot("", "/cfg"); got != "/cfg" {
		t.Fatalf("[sfs].dir fallback: %q", got)
	}
	if got := applyFModeRoot("", ""); got != "." {
		t.Fatalf("cwd fallback: %q", got)
	}
}

func TestResolveFModeStats(t *testing.T) {
	tests := []struct {
		name         string
		stats        bool
		statsVisited bool
		wantStats    bool
		wantErr      bool
	}{
		{name: "unset", wantStats: false},
		{name: "config stats is disabled for f mode", stats: true, wantStats: false},
		{name: "explicit stats is rejected", stats: true, statsVisited: true, wantErr: true},
		{name: "explicit false overrides config", stats: false, statsVisited: true, wantStats: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveFModeStats(tt.stats, tt.statsVisited)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want error=%v", err, tt.wantErr)
			}
			if got != tt.wantStats {
				t.Fatalf("stats = %v, want %v", got, tt.wantStats)
			}
		})
	}
}
