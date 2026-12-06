package badge

import (
	"fmt"
	"os"
	"strings"

	"github.com/snowx-dev/SnowFastULP/internal/outdir"
	"github.com/snowx-dev/SnowFastULP/internal/pathident"
)

// ResolveWriteTarget applies the dir-hint rule to a -badge target and returns
// the file the badge will be written to. Exported so the cmd binaries can
// validate the RESOLVED path (collision guard) before the run, and Write
// uses the same rule. A non-empty stamp names the file
// badge-<tool>-<stamp>.png so consecutive runs into the same directory do
// not overwrite each other (stamp = the run's one shared ulpengine.RunStamp);
// an empty stamp keeps the legacy badge-<tool>.png name — used by pre-stamp
// guard calls and tests, never by a real run's write.
func ResolveWriteTarget(path, tool, stamp string) string {
	return resolveWritePath(path, tool, stamp)
}

// CheckNoCollision refuses a resolved badge path that is, or lives inside,
// any of the run's protected paths — inputs, outputs, the -json target,
// history databases. The same class of guard rejectJSONOutInputCollision
// gives -json: writing the badge over a protected path would destroy data.
// A dangling final-component symlink at the badge target is covered too: its
// referent is checked with the Link* helpers, since os.Stat on a dangling
// link fails and the plain SameFile/WithinDir arms never see the referent.
func CheckNoCollision(resolved string, protected []string) error {
	tgt, err := pathident.CanonicalProspective(resolved)
	if err != nil {
		return fmt.Errorf("invalid -badge target %q: %w", resolved, err)
	}
	for _, p := range protected {
		if inC, cerr := pathident.CanonicalProspective(p); cerr == nil && pathident.Equal(inC, tgt) {
			return fmt.Errorf("invalid -badge target %q: overlaps protected path %q", resolved, p)
		}
		if same, serr := pathident.SameFile(tgt, p); serr == nil && same {
			return fmt.Errorf("invalid -badge target %q: overlaps protected path %q", resolved, p)
		}
		if pathident.LinkRefersTo(resolved, p) {
			return fmt.Errorf("invalid -badge target %q: overlaps protected path %q", resolved, p)
		}
		// A protected path counts as a directory when it exists as one OR
		// carries dir intent: several durable artifacts are validated
		// BEFORE they exist (the -env secrets dir, the -od library, an
		// `-o DIR/` with a trailing separator), and an existing-dir-only
		// Stat gate silently misses all of them. The trailing separator is
		// dir-intent spelling, not display: trim it from the message.
		if outdir.IsDirHint(p) {
			if dir, derr := pathident.CanonicalProspective(p); derr == nil {
				if pathident.WithinDir(tgt, dir) || pathident.LinkRefersWithinDir(resolved, dir) {
					return fmt.Errorf("invalid -badge target %q: overlaps protected directory %q", resolved,
						strings.TrimSuffix(p, string(os.PathSeparator)))
				}
			}
		}
	}
	return nil
}
