package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// txtPathLike reports whether a lone positional is spelled as a PATH rather
// than a search pattern: it carries a separator or is absolute. Bare tokens
// stay pattern-shaped (the same-named-CWD-file rule).
func txtPathLike(s string) bool {
	return strings.ContainsRune(s, '/') ||
		strings.ContainsRune(s, filepath.Separator) ||
		filepath.IsAbs(s)
}

// parsed CLI positionals
type searchArgs struct {
	Root    string
	Pattern string
}

// parseSearchArgsMode resolves positionals. In fMode (-f), the PATTERN is supplied
// via the terms file, so only an optional root is accepted: 0 positionals
// (root left empty for applyFModeRoot) or 1 positional that must be an existing
// directory (a single file too, with -txt). A bare PATTERN positional is
// rejected with a clear message. Otherwise a single positional is ALWAYS the
// PATTERN — even when a CWD file shares its name (the corpus comes from
// [sfs].dir or CWD); in txtMode a FILE PATTERN form is accepted alongside
// DIR PATTERN.
func parseSearchArgsMode(positionals []string, fMode bool, txtMode bool) (searchArgs, error) {
	switch len(positionals) {
	case 0:
		if !fMode {
			return searchArgs{}, fmt.Errorf("need PATTERN or DIR PATTERN")
		}
		// Empty root: applyFModeRoot fills [sfs].dir or CWD.
		return searchArgs{Root: "", Pattern: ""}, nil
	case 1:
		if fMode {
			if isExistingDir(positionals[0]) || (txtMode && isExistingRegularFile(positionals[0])) {
				return searchArgs{Root: positionals[0], Pattern: ""}, nil
			}
			return searchArgs{}, fmt.Errorf("with -f, the optional first arg must be a directory or, with -txt, a file; got %q (usage: sfs -f FILE [DIR])", positionals[0])
		}
		if isExistingDir(positionals[0]) {
			return searchArgs{}, fmt.Errorf("directory %q given but no pattern; usage: sfs DIR PATTERN", positionals[0])
		}
		// -txt: a lone positional spelling an existing .txt file (a path
		// with a separator, an absolute path, or a .txt suffix) was meant
		// as the root — falling through would discard it and
		// pattern-search [sfs].dir/CWD with the file's PATH as the pattern
		// (silent 0-hit exit 0). A BARE extensionless token stays the
		// PATTERN even when a CWD file shares its name (the locked
		// same-named-CWD-file rule, F2). Non-txt keeps
		// lone-positional-is-pattern: a zst file input is deliberately not
		// granted, and a pattern that happens to name a file is legitimate
		// there.
		if txtMode && isExistingRegularFile(positionals[0]) &&
			(txtPathLike(positionals[0]) || strings.HasSuffix(strings.ToLower(positionals[0]), ".txt")) {
			return searchArgs{}, fmt.Errorf("file %q given but no pattern; usage: sfs -txt [DIR] PATTERN", positionals[0])
		}
		// A lone positional is ALWAYS the PATTERN, even when it names an
		// existing file: the corpus comes from [sfs].dir (or CWD).
		return searchArgs{Root: ".", Pattern: positionals[0]}, nil
	case 2:
		if fMode {
			return searchArgs{}, fmt.Errorf("cannot pass a PATTERN with -f; the terms come from the -f FILE (usage: sfs -f FILE [DIR])")
		}
		if isExistingDir(positionals[0]) {
			return searchArgs{Root: positionals[0], Pattern: positionals[1]}, nil
		}
		if txtMode {
			if isExistingRegularFile(positionals[0]) {
				return searchArgs{Root: positionals[0], Pattern: positionals[1]}, nil
			}
			// catches `sfs -txt ./logins.txt/ foo` — a trailing slash on an
			// existing file fails Stat (ENOTDIR), so one wording covers both
			// the missing path and the trailing-slash typo.
			if _, err := os.Stat(positionals[0]); err != nil {
				return searchArgs{}, fmt.Errorf("no such path: %s", positionals[0])
			}
		}
		if _, err := os.Stat(positionals[0]); err != nil {
			// The path itself is missing: name that, not the generic
			// dir-shape complaint (a trailing-slash typo reads as dir intent).
			return searchArgs{}, fmt.Errorf("no such directory: %s", positionals[0])
		}
		// catches `sfs ./logins.zst foo` typo, would silently scan parent dir
		return searchArgs{}, fmt.Errorf("first arg must be a directory; got %q (usage: sfs DIR PATTERN)", positionals[0])
	default:
		if fMode {
			return searchArgs{}, fmt.Errorf("too many arguments with -f (usage: sfs -f FILE [DIR])")
		}
		return searchArgs{}, fmt.Errorf("need PATTERN or DIR PATTERN")
	}
}

func isExistingDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func isExistingRegularFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// applyFModeRoot picks the search root when -f is used with no DIR
// positional: the parsed root if set, else [sfs].dir, else CWD.
func applyFModeRoot(parsedRoot, sfsDir string) string {
	if parsedRoot != "" {
		return parsedRoot
	}
	if sfsDir != "" {
		return sfsDir
	}
	return "."
}
