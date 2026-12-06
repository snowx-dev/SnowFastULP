package outdir

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/snowx-dev/SnowFastULP/internal/pathident"
)

// UnderInputTree reports whether outDir is the same as or nested inside
// the input tree, judged by filesystem identity rather than lexical path
// shape: both paths are canonicalized through their deepest existing ancestor
// (so symlinked parents resolve), the two directories are compared with
// os.SameFile for equality, and only then is filepath.Rel applied to the
// canonical paths. A path that cannot be statted or resolved (a symlink loop,
// an unreadable ancestor) fails closed with an error instead of being treated
// as outside.
func UnderInputTree(outDir, inputDir string) (bool, error) {
	if outDir == "" || inputDir == "" {
		return false, nil
	}
	// Identity check first: the same directory reached by two different paths
	// (alias, mount) is inside the tree regardless of spelling.
	if outInfo, err := os.Stat(outDir); err == nil {
		if inInfo, rerr := os.Stat(inputDir); rerr == nil && os.SameFile(outInfo, inInfo) {
			return true, nil
		}
	}
	canonicalOut, err := pathident.CanonicalProspective(outDir)
	if err != nil {
		return false, fmt.Errorf("resolve output directory %s: %w", outDir, err)
	}
	canonicalInput, err := pathident.CanonicalProspective(inputDir)
	if err != nil {
		return false, fmt.Errorf("resolve input directory %s: %w", inputDir, err)
	}
	if pathident.Equal(canonicalOut, canonicalInput) {
		return true, nil
	}
	rel, err := filepath.Rel(canonicalInput, canonicalOut)
	if err != nil {
		return false, fmt.Errorf("relate output %s to input tree %s: %w", outDir, inputDir, err)
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
}
