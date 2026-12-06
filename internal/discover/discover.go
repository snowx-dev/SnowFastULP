package discover

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ListTxt walks root recursively, returns sorted *.txt paths. no symlinks. .txt.zst excluded.
//
// Symlink policy exception: the ROOT the user names is followed as given —
// os.Stat resolves an explicit symlink file root onto its referent (and a
// dir-symlink root descends into its referent the same way), consistent with
// "the root is stated, not walked". The no-symlinks policy governs only the
// entries found during the walk, which are lstat-checked and skipped.
func ListTxt(root string) ([]string, error) {
	return listFiles(root, ".txt", time.Time{})
}

// ListZst walks root recursively, returns sorted *.zst paths. no symlinks.
func ListZst(root string) ([]string, error) {
	return listFiles(root, ".zst", time.Time{})
}

// ListTxtSince is ListTxt limited to files whose mtime is on/after modifiedAfter.
func ListTxtSince(root string, modifiedAfter time.Time) ([]string, error) {
	return listFiles(root, ".txt", modifiedAfter)
}

// ListZstSince is ListZst limited to files whose mtime is on/after modifiedAfter.
func ListZstSince(root string, modifiedAfter time.Time) ([]string, error) {
	return listFiles(root, ".zst", modifiedAfter)
}

// WalkRoot returns the spelling filepath.WalkDir must descend. WalkDir does
// not descend into a symlinked root (its root DirEntry is the link itself),
// so a directory root that IS a symlink resolves to its referent once.
// Entries found during the walk are untouched: a child symlink is still
// never followed, and a real or file-symlink root returns unchanged.
func WalkRoot(root string, info fs.FileInfo) string {
	if !info.IsDir() {
		return root
	}
	fi, err := os.Lstat(root)
	if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		return root
	}
	if real, rerr := filepath.EvalSymlinks(root); rerr == nil {
		return real
	}
	return root
}

// listFiles walks root for files with ext. A non-zero modifiedAfter keeps only
// files whose mtime is on/after it (used by the -since age filter).
func listFiles(root, ext string, modifiedAfter time.Time) ([]string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	root = WalkRoot(root, info)
	if !info.IsDir() {
		if info.Mode().IsRegular() {
			if strings.EqualFold(filepath.Ext(root), ext) {
				if !modifiedAfter.IsZero() && info.ModTime().Before(modifiedAfter) {
					// Shared empty-window wording (matches IsEmptyResult).
					return nil, fmt.Errorf("no %s files under %s modified on/after %s — everything there is older than the window",
						ext, root, modifiedAfter.Format(time.RFC3339))
				}
				return []string{root}, nil
			}
			return nil, fmt.Errorf("%q is not a %s file", root, ext)
		}
		return nil, fmt.Errorf("%q is not a directory", root)
	}

	var paths []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Symlinks are never followed: a symlink is reported by its link
		// type (never IsDir — that is the referent's), and WalkDir does not
		// descend into it either way.
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if path != root && shouldSkipDir(d) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(filepath.Ext(d.Name()), ext) {
			if !modifiedAfter.IsZero() {
				info, ierr := d.Info()
				if ierr != nil {
					return ierr
				}
				if info.ModTime().Before(modifiedAfter) {
					return nil
				}
			}
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		if !modifiedAfter.IsZero() {
			// An empty -since window is a normal filter outcome, not a
			// failure: the caller treats this sentinel as an empty result
			// (exit 0 with a stderr note), not a hard error.
			return nil, fmt.Errorf("no %s files under %s modified on/after %s — everything there is older than the window",
				ext, root, modifiedAfter.Format(time.RFC3339))
		}
		// Empty root: nothing was discovered. The caller maps this to the
		// shared nothing-usable exit code (internal/exitcode: 4, matching
		// sfu/sfl); the hint makes the likely fix obvious.
		if ext == ".zst" {
			return nil, fmt.Errorf("no .zst files under %s — the path may be wrong or the library is empty (has sfl -od ingested anything there yet?)", root)
		}
		return nil, fmt.Errorf("no %s files under %s — the path may be wrong or contain no matching files", ext, root)
	}
	return paths, nil
}

// IsEmptyResult reports whether err is a discovery "matched nothing" outcome
// (empty root or an empty -since window) rather than a hard failure. The
// caller decides the exit code: an empty root is nothing-usable, an empty
// window is a clean empty result.
func IsEmptyResult(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.HasPrefix(msg, "no .") && strings.Contains(msg, " files under ")
}
