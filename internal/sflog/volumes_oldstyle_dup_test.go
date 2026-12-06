package sflog

// Verdict follow-up item 5 (2026-11-30 owner): old-style RAR continuation
// names can carry two distinct spellings of ONE volume index (.r01 and
// .r001; .R01 and .r01 on a case-sensitive FS). The set's membership is then
// ambiguous — the multi-volume reader would read the same volume twice — so
// the set must skip ONCE with the explicit duplicate-index reason, the same
// guard the split sets got (01.4).

import (
	"testing"
)

func TestGroupArchiveVolumesOldStyleRarDuplicateIndex(t *testing.T) {
	dir := t.TempDir()
	rar := touch(t, dir+"/set.rar")
	r01 := touch(t, dir+"/set.r01")
	r001 := touch(t, dir+"/set.r001") // second spelling of volume index 1
	archives := sortPaths([]string{rar, r01, r001})
	items := groupArchiveVolumes(archives, fixedWeight, idKey)
	if len(items) != 1 {
		t.Fatalf("duplicate-index old-style set produced %d items, want exactly one skip: %+v", len(items), items)
	}
	if len(items[0].duplicateParts) == 0 {
		t.Fatalf("old-style set missing the duplicate-index guard: %+v", items[0])
	}
}
