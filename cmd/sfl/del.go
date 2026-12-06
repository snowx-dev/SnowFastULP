package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/pathident"
	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// deleteParsedSources removes inputs after a run, mirroring sfu's post-run
// deletion. Scope (locked one-shot policy, 2026-09-30):
//   - file input: delete the file itself (archive or loose log).
//   - dir input: delete each top-level child under the input root as a unit —
//     failed sources too; only protected paths (and groups covering them)
//     are kept. The input root the user passed is never deleted. Directory
//     children are removed recursively; regular file children are removed
//     individually along with their multi-part volume siblings.
//
// Anything matching a protected path (output file/dir, library, temp) or any
// path containing a protected path is skipped.
var afterHistoryDeleteStage func([]history.StagedPath) error

func deleteParsedSources(inputRoot string, results []sflog.SourceResult, protected []string) ([]string, error) {
	info, err := os.Stat(inputRoot)
	if err != nil {
		return nil, err
	}
	absRoot, err := absClean(inputRoot)
	if err != nil {
		return nil, err
	}
	prot, err := cleanAll(protected)
	if err != nil {
		return nil, err
	}

	if !info.IsDir() {
		if len(results) == 1 && !isProtected(absRoot, prot) {
			candidate := results[0].HistoryCandidate
			if len(candidate.Paths) > 0 {
				for _, path := range candidate.Paths {
					if isProtected(path, prot) {
						return nil, nil
					}
				}
				return history.DeleteStaged(context.Background(), candidate.Paths, []history.Candidate{candidate}, afterHistoryDeleteStage)
			}
			// 07.6/R2a: a single-file input removed by path must still be the
			// scanned file — without a candidate there is no content anchor,
			// so the scan-time identity is the only one.
			if id := results[0].ScanID; id.Valid() {
				if cur := sflog.NewSourceID(absRoot); cur.Valid() && cur != id {
					return nil, nil
				}
			}
			// Capture any multi-part siblings (rar volumes or split .NNN parts)
			// before removing the first part, then remove the rest of the set
			// too (best-effort).
			vols := sflog.VolumeSet(absRoot)
			if err := os.Remove(absRoot); err != nil {
				return nil, err
			}
			removed := []string{absRoot}
			removed = append(removed, removeVolumeSiblings(vols, absRoot, prot)...)
			return removed, nil
		}
		return nil, nil
	}

	type group struct {
		child      string
		candidates []history.Candidate
		// scanIDs is the scan-time identity per result path (07.6): the group
		// is refused when any identified source no longer matches its path.
		scanIDs map[string]sflog.SourceID
	}
	groups := map[string]*group{}
	for _, r := range results {
		abs, err := absClean(r.Path)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(absRoot, abs)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue // outside the input root; never touch
		}
		first := rel
		if i := strings.IndexRune(rel, filepath.Separator); i >= 0 {
			first = rel[:i]
		}
		childAbs := filepath.Join(absRoot, first)
		g := groups[childAbs]
		if g == nil {
			g = &group{child: childAbs}
			groups[childAbs] = g
		}
		if len(r.HistoryCandidate.Paths) > 0 {
			g.candidates = append(g.candidates, r.HistoryCandidate)
		}
		if r.ScanID.Valid() {
			if g.scanIDs == nil {
				g.scanIDs = map[string]sflog.SourceID{}
			}
			g.scanIDs[abs] = r.ScanID
		}
		// preservation disabled 2026-09-30 (user): -del deletes every discovered
		// source, so every group is deletion-eligible (protection aside).
	}

	var removed []string
	for _, g := range groups {
		if isProtected(g.child, prot) || coversProtected(g.child, prot) {
			continue
		}
		fi, err := os.Stat(g.child)
		if err != nil {
			continue // already gone
		}
		// 07.6/R2a+R3: identity anchor for groups without a stronger content
		// anchor — a source (or, under a swapped root, its same-named
		// impostor) whose bytes differ from what the run parsed is never
		// deleted. Candidate-backed groups keep their content anchor below.
		if len(g.candidates) == 0 && scanIdentityChanged(g.scanIDs) {
			continue
		}
		if len(g.candidates) > 0 {
			roots := []string{g.child}
			if !fi.IsDir() {
				roots = nil
				protectedCandidate := false
				for _, candidate := range g.candidates {
					for _, path := range candidate.Paths {
						if isProtected(path, prot) {
							protectedCandidate = true
							break
						}
						roots = append(roots, path)
					}
					if protectedCandidate {
						break
					}
				}
				if protectedCandidate || len(roots) == 0 {
					continue
				}
			}
			stagedRemoved, err := history.DeleteStaged(context.Background(), roots, g.candidates, afterHistoryDeleteStage)
			removed = append(removed, stagedRemoved...)
			if err != nil {
				return removed, err
			}
			continue
		}
		if fi.IsDir() {
			// Any directory group — including a direct tdata-style child — is
			// removed as a unit; only regular files take the volume-sibling path.
			if err := os.RemoveAll(g.child); err != nil {
				return removed, err
			}
			removed = append(removed, g.child)
		} else {
			vols := sflog.VolumeSet(g.child)
			if err := os.Remove(g.child); err != nil {
				return removed, err
			}
			removed = append(removed, g.child)
			removed = append(removed, removeVolumeSiblings(vols, g.child, prot)...)
		}
	}
	return removed, nil
}

// scanIdentityChanged reports whether any scan-time-identified source no
// longer matches the file now at its path (07.6): the run parsed different
// bytes than whatever occupies the tree, so deletion must refuse.
func scanIdentityChanged(ids map[string]sflog.SourceID) bool {
	for p, id := range ids {
		if !id.Valid() {
			continue
		}
		cur := sflog.NewSourceID(p)
		if !cur.Valid() {
			continue // vanished: the per-group re-Stat / Remove path already skips
		}
		if cur != id {
			return true
		}
	}
	return false
}

// removeVolumeSiblings removes every multi-part sibling in `vols` (rar volumes
// or split .NNN parts) other than `keep` (which the caller has already deleted).
// Missing parts are ignored so a partially extracted set still cleans up what
// remains. A protected path is never removed: an inferred sibling name is not
// deletion authorization (07.6/R4).
func removeVolumeSiblings(vols []string, keep string, protected []string) []string {
	var removed []string
	for _, v := range vols {
		if v == keep {
			continue
		}
		if isProtected(v, protected) {
			continue
		}
		if err := os.Remove(v); err == nil {
			removed = append(removed, v)
		}
	}
	return removed
}

func absClean(p string) (string, error) {
	a, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(a), nil
}

func cleanAll(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		a, err := absClean(p)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

func isProtected(path string, protected []string) bool {
	for _, p := range protected {
		if p == path {
			return true
		}
		if same, err := pathident.SameFile(path, p); err == nil && same {
			return true
		}
	}
	return false
}

// coversProtected reports whether deleting dir `path` would also remove a
// protected path nested beneath it. Containment is decided by a clean
// relative walk (no ".." components), not a raw string prefix: a sibling
// named like an extension of path (victim2 under victim) must not match.
func coversProtected(path string, protected []string) bool {
	for _, p := range protected {
		rel, err := filepath.Rel(path, p)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if rel == "." {
			// p == path: equality is isProtected's job.
			continue
		}
		return true
	}
	return false
}
