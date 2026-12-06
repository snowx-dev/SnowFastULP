package sflog

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func touch(t *testing.T, path string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSplitPartRole(t *testing.T) {
	cases := []struct {
		path    string
		isPart  bool
		isFirst bool
		key     string // base name of the logical archive when isPart
	}{
		{"/d/big.zip.001", true, true, "big.zip"},
		{"/d/big.zip.002", true, false, "big.zip"},
		{"/d/data.7z.010", true, false, "data.7z"},
		{"/d/data.7z.001", true, true, "data.7z"},
		{"/d/SET.ZIP.001", true, true, "SET.ZIP"}, // case-insensitive ext
		{"/d/plain.zip", false, false, ""},
		{"/d/movie.mp4.001", false, false, ""},      // not a zip/7z logical name
		{"/d/foo.rar.001", false, false, ""},        // rar split not in scope
		{"/d/foo.zip.1", true, true, "foo.zip"},     // single-digit part admitted (row-4 widen)
		{"/d/big.zip.00001", true, true, "big.zip"}, // 5-digit part admitted
		{"/d/x.7z.000001", true, true, "x.7z"},      // 6-digit part admitted (index 1 = first)
		{"/d/big.zip.0000001", false, false, ""},    // 7-digit index: documented ceiling
		{"/d/23-24 OCTOBER - 17900PCS.zip.part.00", true, true, "23-24 OCTOBER - 17900PCS.zip.part"},
		{"/d/x.7z.part.07", true, false, "x.7z.part"},
		{"/d/x.part.00", false, false, ""},                   // no .zip/.7z logical name
		{"/d/backup.zip.part", false, false, ""},             // infix without index
		{"/d/foo.zip.part.0000", true, true, "foo.zip.part"}, // 4-digit .part index admitted (index 0 = first)
	}
	for _, tc := range cases {
		isPart, isFirst, key := splitPartRole(tc.path)
		if isPart != tc.isPart || isFirst != tc.isFirst {
			t.Errorf("splitPartRole(%q) = (part=%v,first=%v), want (%v,%v)",
				tc.path, isPart, isFirst, tc.isPart, tc.isFirst)
		}
		if tc.isPart && filepath.Base(key) != tc.key {
			t.Errorf("splitPartRole(%q) key base = %q, want %q", tc.path, filepath.Base(key), tc.key)
		}
	}
}

// Mixed-width split sets (row 4): the widened regex admits 1-6 digit part
// indexes across spellings, and grouping stays numeric — lexicographic
// assembly would order .0004 before .1 and corrupt the concatenation.
func TestGroupArchiveVolumesMixedWidthOrdering(t *testing.T) {
	dir := t.TempDir()
	// One contiguous 1..4 set written at four different widths: numeric
	// order must be .1 .2 .03 .0004 (lexicographic would interleave).
	p1 := touch(t, filepath.Join(dir, "m.zip.1"))
	p2 := touch(t, filepath.Join(dir, "m.zip.2"))
	p3 := touch(t, filepath.Join(dir, "m.zip.03"))
	p4 := touch(t, filepath.Join(dir, "m.zip.0004"))
	items := groupArchiveVolumes(sortPaths([]string{p1, p2, p3, p4}), fixedWeight, idKey)
	if len(items) != 1 || items[0].assembly != assemblySplitParts || items[0].missingFirstVolume {
		t.Fatalf("items=%+v, want one complete mixed-width split item", items)
	}
	for i, want := range []string{p1, p2, p3, p4} {
		if items[0].volumes[i] != want {
			t.Fatalf("volumes[%d] = %q, want numeric order %q", i, items[0].volumes[i], want)
		}
	}
	if items[0].weight != 400 {
		t.Fatalf("weight = %d, want 400", items[0].weight)
	}
}

// Collision variant: .1 and .001 are two spellings of index 1 of the same
// logical set. Grouping must refuse the set once with the explicit
// duplicate-index reason naming both spellings (never a phantom hole, never
// an assembled set), while .10 sorts numerically after both.
func TestGroupArchiveVolumesMixedWidthDuplicateIndexSkips(t *testing.T) {
	dir := t.TempDir()
	p1 := touch(t, filepath.Join(dir, "big.zip.1"))
	p001 := touch(t, filepath.Join(dir, "big.zip.001"))
	p10 := touch(t, filepath.Join(dir, "big.zip.10"))
	items := groupArchiveVolumes(sortPaths([]string{p1, p001, p10}), fixedWeight, idKey)
	if len(items) != 1 {
		t.Fatalf("items=%+v, want exactly one duplicate-index skip", items)
	}
	it := items[0]
	if !it.missingFirstVolume || it.assembly != assemblySplitParts {
		t.Fatalf("item = %+v, want a missing-first split skip", it)
	}
	if got := it.duplicateParts; len(got) != 2 ||
		!((got[0] == p001 && got[1] == p1) || (got[0] == p1 && got[1] == p001)) {
		t.Fatalf("duplicateParts = %v, want both index-1 spellings %q %q", got, p001, p1)
	}
	if got := it.volumes; len(got) != 3 || got[0] == p10 || got[1] == p10 || got[2] != p10 {
		t.Fatalf("volumes = %v, want all three parts with .10 numerically last", got)
	}
	if it.weight != 300 {
		t.Fatalf("weight = %d, want 300", it.weight)
	}
}

func TestSplitPartSetContiguity(t *testing.T) {
	// Complete 1..3 set.
	dir := t.TempDir()
	for _, n := range []string{"big.zip.001", "big.zip.002", "big.zip.003"} {
		touch(t, filepath.Join(dir, n))
	}
	parts, complete := splitPartSet(filepath.Join(dir, "big.zip.001"))
	if !complete || len(parts) != 3 {
		t.Fatalf("complete set: parts=%v complete=%v", parts, complete)
	}
	// Ordered ascending.
	want := []string{
		filepath.Join(dir, "big.zip.001"),
		filepath.Join(dir, "big.zip.002"),
		filepath.Join(dir, "big.zip.003"),
	}
	for i := range want {
		if parts[i] != want[i] {
			t.Fatalf("part[%d] = %q, want %q", i, parts[i], want[i])
		}
	}

	// Gap (missing .002) => incomplete.
	gapDir := t.TempDir()
	touch(t, filepath.Join(gapDir, "g.zip.001"))
	touch(t, filepath.Join(gapDir, "g.zip.003"))
	if parts, complete := splitPartSet(filepath.Join(gapDir, "g.zip.001")); complete {
		t.Fatalf("gap set should be incomplete: parts=%v", parts)
	}

	// A continuation part (not first) is never treated as a set head.
	if _, complete := splitPartSet(filepath.Join(dir, "big.zip.002")); complete {
		t.Fatal("non-first part should not report complete")
	}

	// 0-based ".part.NN" set: complete 00..02.
	partDir := t.TempDir()
	for _, n := range []string{"big.zip.part.00", "big.zip.part.01", "big.zip.part.02"} {
		touch(t, filepath.Join(partDir, n))
	}
	parts, complete = splitPartSet(filepath.Join(partDir, "big.zip.part.00"))
	if !complete || len(parts) != 3 {
		t.Fatalf("complete .part. set: parts=%v complete=%v", parts, complete)
	}
	for i, want := range []string{"big.zip.part.00", "big.zip.part.01", "big.zip.part.02"} {
		if parts[i] != filepath.Join(partDir, want) {
			t.Fatalf(".part. part[%d] = %q, want %q", i, parts[i], filepath.Join(partDir, want))
		}
	}

	// Gap in a .part. set (missing .part.01) => incomplete.
	partGap := t.TempDir()
	touch(t, filepath.Join(partGap, "y.zip.part.00"))
	touch(t, filepath.Join(partGap, "y.zip.part.02"))
	if parts, complete := splitPartSet(filepath.Join(partGap, "y.zip.part.00")); complete {
		t.Fatalf(".part. gap set should be incomplete: parts=%v", parts)
	}

	// A .part. continuation (not the .part.00 head) is never a set head.
	if _, complete := splitPartSet(filepath.Join(partDir, "big.zip.part.02")); complete {
		t.Fatal(".part. non-first part should not report complete")
	}
}

// fixedWeight/idKey are stub injections so groupArchiveVolumes can be exercised
// without fileWeight/logGroupKey.
func fixedWeight(string) int64      { return 100 }
func idKey(p string) string         { return p }
func sortPaths(s []string) []string { sort.Strings(s); return s }

func TestGroupArchiveVolumesSplit(t *testing.T) {
	dir := t.TempDir()
	// One complete split set + a plain zip alongside.
	for _, n := range []string{"big.zip.001", "big.zip.002", "big.zip.003"} {
		touch(t, filepath.Join(dir, n))
	}
	plain := touch(t, filepath.Join(dir, "loose.zip"))
	archives := sortPaths([]string{
		filepath.Join(dir, "big.zip.001"),
		filepath.Join(dir, "big.zip.002"),
		filepath.Join(dir, "big.zip.003"),
		plain,
	})

	items := groupArchiveVolumes(archives, fixedWeight, idKey)
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2 (one split set + one plain): %+v", len(items), items)
	}
	var split, single *workItem
	for i := range items {
		switch items[i].assembly {
		case assemblySplitParts:
			split = &items[i]
		case assemblySingle:
			single = &items[i]
		}
	}
	if split == nil || single == nil {
		t.Fatalf("missing split/single item: %+v", items)
	}
	if split.path != filepath.Join(dir, "big.zip.001") || len(split.volumes) != 3 {
		t.Fatalf("split item = %+v, want first=.001 with 3 volumes", *split)
	}
	if split.weight != 300 {
		t.Fatalf("split weight = %d, want 300 (sum of 3 parts)", split.weight)
	}
	if single.path != plain {
		t.Fatalf("single item path = %q, want %q", single.path, plain)
	}
}

func TestGroupArchiveVolumesSplitOrphanAndGap(t *testing.T) {
	// Orphan continuation: only .002 present, no .001.
	orphanDir := t.TempDir()
	o2 := touch(t, filepath.Join(orphanDir, "x.zip.002"))
	items := groupArchiveVolumes([]string{o2}, fixedWeight, idKey)
	if len(items) != 1 || !items[0].missingFirstVolume || items[0].assembly != assemblySplitParts {
		t.Fatalf("orphan: items=%+v, want 1 missing-first skip", items)
	}
	// The orphan names NO specific part (the head is what's gone, generic
	// wording applies).
	if got := items[0].missingParts; len(got) != 0 {
		t.Fatalf("orphan missingParts = %v, want none", got)
	}
	// The skip carries the exact present parts so the history fingerprint
	// covers the whole on-disk membership.
	if got := items[0].volumes; len(got) != 1 || got[0] != o2 {
		t.Fatalf("orphan volumes = %v, want exactly [%s]", got, o2)
	}
	if items[0].weight != 100 {
		t.Fatalf("orphan weight = %d, want 100 (the present part's weight)", items[0].weight)
	}

	// Incomplete set: .001 + .003, missing .002.
	gapDir := t.TempDir()
	g1 := touch(t, filepath.Join(gapDir, "y.zip.001"))
	g3 := touch(t, filepath.Join(gapDir, "y.zip.003"))
	items = groupArchiveVolumes(sortPaths([]string{g1, g3}), fixedWeight, idKey)
	if len(items) != 1 || !items[0].missingFirstVolume {
		t.Fatalf("gap: items=%+v, want exactly 1 missing-first skip", items)
	}
	// The gap skip must carry the present parts part-number-ordered (for the
	// parts-aware history fingerprint), never open them (missingFirstVolume
	// keeps it out of extraction).
	if items[0].assembly != assemblySplitParts {
		t.Fatalf("gap assembly = %v, want assemblySplitParts", items[0].assembly)
	}
	want := []string{g1, g3}
	if got := items[0].volumes; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("gap volumes = %v, want %v", got, want)
	}
	if items[0].weight != 200 {
		t.Fatalf("gap weight = %d, want 200 (sum of the 2 present parts)", items[0].weight)
	}
	// The gap names the exact missing file with the set's own suffix format,
	// so the issue can say which part to restore.
	if got := items[0].missingParts; len(got) != 1 || got[0] != filepath.Join(gapDir, "y.zip.002") {
		t.Fatalf("gap missingParts = %v, want [%s]", got, filepath.Join(gapDir, "y.zip.002"))
	}

	// Telegram-style 0-based .part.0NN sets: same gap naming with the
	// ".part" infix and the 2-digit width of the present parts.
	partDir := t.TempDir()
	p0 := touch(t, filepath.Join(partDir, "z.zip.part.00"))
	p2 := touch(t, filepath.Join(partDir, "z.zip.part.02"))
	items = groupArchiveVolumes(sortPaths([]string{p0, p2}), fixedWeight, idKey)
	if len(items) != 1 || !items[0].missingFirstVolume || items[0].assembly != assemblySplitParts {
		t.Fatalf("part-gap: items=%+v, want 1 missing-first skip", items)
	}
	if got := items[0].missingParts; len(got) != 1 || got[0] != filepath.Join(partDir, "z.zip.part.01") {
		t.Fatalf("part-gap missingParts = %v, want [%s]", got, filepath.Join(partDir, "z.zip.part.01"))
	}
}

func TestGroupArchiveVolumesUserStyleSplitParts(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for _, n := range []string{"a.zip.part.00", "a.zip.part.01", "a.zip.part.02"} {
		paths = append(paths, touch(t, filepath.Join(dir, n)))
	}
	items := groupArchiveVolumes(sortPaths(paths), fixedWeight, idKey)
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1: %+v", len(items), items)
	}
	it := items[0]
	if it.path != filepath.Join(dir, "a.zip.part.00") || it.assembly != assemblySplitParts {
		t.Fatalf("item = %+v, want .part.00 head split item", it)
	}
	want := []string{
		filepath.Join(dir, "a.zip.part.00"),
		filepath.Join(dir, "a.zip.part.01"),
		filepath.Join(dir, "a.zip.part.02"),
	}
	if len(it.volumes) != 3 {
		t.Fatalf("volumes = %v, want 3 in order", it.volumes)
	}
	for i := range want {
		if it.volumes[i] != want[i] {
			t.Fatalf("volumes[%d] = %q, want %q", i, it.volumes[i], want[i])
		}
	}
	if it.weight != 300 || it.missingFirstVolume {
		t.Fatalf("weight=%d missingFirst=%v, want 300 / false", it.weight, it.missingFirstVolume)
	}

	// Orphan infix continuation: only b.zip.part.01 → one missing-first skip
	// carrying that exact part (for the history fingerprint).
	orphan := touch(t, filepath.Join(t.TempDir(), "b.zip.part.01"))
	items = groupArchiveVolumes([]string{orphan}, fixedWeight, idKey)
	if len(items) != 1 || !items[0].missingFirstVolume || items[0].assembly != assemblySplitParts {
		t.Fatalf("orphan: items=%+v, want 1 missing-first skip", items)
	}
	if got := items[0].volumes; len(got) != 1 || got[0] != orphan {
		t.Fatalf("orphan volumes = %v, want exactly [%s]", got, orphan)
	}
}

// Regression guard: rar volume grouping must still work through the renamed
// generalized function.
func TestGroupArchiveVolumesRarStillGroups(t *testing.T) {
	dir := t.TempDir()
	p1 := touch(t, filepath.Join(dir, "set.part1.rar"))
	p2 := touch(t, filepath.Join(dir, "set.part2.rar"))
	items := groupArchiveVolumes(sortPaths([]string{p1, p2}), fixedWeight, idKey)
	if len(items) != 1 {
		t.Fatalf("rar volumes: got %d items, want 1: %+v", len(items), items)
	}
	if items[0].assembly != assemblyRarVolumes || len(items[0].volumes) != 2 {
		t.Fatalf("rar item = %+v, want assemblyRarVolumes with 2 volumes", items[0])
	}
}

// TestGroupArchiveVolumesNeedsNoDirectoryRead proves perf #3: grouping builds
// every multi-part set from the in-memory archives list, never re-listing the
// directory. The part paths point at a directory that does NOT exist, so any
// os.ReadDir would fail and collapse the set to a single item; full grouping
// here means the listing was avoided entirely.
func TestGroupArchiveVolumesNeedsNoDirectoryRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "does-not-exist")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("precondition: dir must not exist, stat err=%v", err)
	}
	archives := sortPaths([]string{
		filepath.Join(dir, "big.zip.001"),
		filepath.Join(dir, "big.zip.002"),
		filepath.Join(dir, "big.zip.003"),
		filepath.Join(dir, "set.part1.rar"),
		filepath.Join(dir, "set.part2.rar"),
	})

	items := groupArchiveVolumes(archives, fixedWeight, idKey)

	var split, rar *workItem
	for i := range items {
		switch items[i].assembly {
		case assemblySplitParts:
			split = &items[i]
		case assemblyRarVolumes:
			rar = &items[i]
		}
	}
	if split == nil || len(split.volumes) != 3 {
		t.Fatalf("split set not fully grouped without a directory read: %+v", items)
	}
	if rar == nil || len(rar.volumes) != 2 {
		t.Fatalf("rar set not fully grouped without a directory read: %+v", items)
	}
	if split.weight != 300 || rar.weight != 200 {
		t.Fatalf("weights = split %d / rar %d, want 300 / 200", split.weight, rar.weight)
	}
}

// TestBuildWorklistDiscoversSplitParts proves the discover.go change: a split
// set under the input root is enqueued as one assemblySplitParts item rather
// than dropped (its .NNN extension is not a recognised archive ext).
func TestBuildWorklistDiscoversSplitParts(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"bundle.zip.001", "bundle.zip.002"} {
		touch(t, filepath.Join(root, n))
	}
	touch(t, filepath.Join(root, "other.zip")) // plain archive still discovered
	if err := os.WriteFile(filepath.Join(root, "Passwords.txt"),
		[]byte("URL: https://e.com\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	items, err := buildWorklist(root, false, 0, NewProgress())
	if err != nil {
		t.Fatal(err)
	}
	var splitItems, splitParts int
	for _, it := range items {
		if it.assembly == assemblySplitParts {
			splitItems++
		}
		// No raw .NNN part should appear as its own item.
		if isSplitArchivePart(it.path) && it.assembly != assemblySplitParts {
			splitParts++
		}
	}
	if splitItems != 1 {
		t.Fatalf("got %d split items, want exactly 1 (the bundle set): %+v", splitItems, items)
	}
	if splitParts != 0 {
		t.Fatalf("a split part leaked as its own non-split item: %+v", items)
	}
}

// TestBuildWorklistExpandsSingleFileRarVolumeSet covers single-file input naming
// the first part of a multi-volume RAR set: the walk sees only that part, so
// without expansion weight (bar pacing) and the volume count ("part N/M" label)
// would reflect one part while rardecode reads the whole chain. Discovery must
// expand to the full on-disk set.
func TestBuildWorklistExpandsSingleFileRarVolumeSet(t *testing.T) {
	dir := t.TempDir()
	sizes := map[string]int{"set.part1.rar": 100, "set.part2.rar": 200, "set.part3.rar": 300}
	for name, n := range sizes {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	items, err := buildWorklist(filepath.Join(dir, "set.part1.rar"), false, 0, NewProgress())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1 (collapsed set): %+v", len(items), items)
	}
	it := items[0]
	if it.assembly != assemblyRarVolumes {
		t.Fatalf("assembly = %v, want assemblyRarVolumes", it.assembly)
	}
	if len(it.volumes) != 3 {
		t.Fatalf("volumes = %v, want all 3 parts", it.volumes)
	}
	if it.weight != 600 {
		t.Fatalf("weight = %d, want 600 (sum of all parts, not just part1)", it.weight)
	}
}

// TestRealSplitWorklist is a fast, extraction-free check on real public data:
// point SFL_REAL_SPLIT at a dir holding multi-part archives (e.g. fullz/test4
// with .zip.NNN sets and .partN.rar sets) and confirm discovery+grouping turn
// each split set into one assemblySplitParts item (never dropped, never a stray
// .NNN single item) and the rar sets into assemblyRarVolumes items.
func TestRealSplitWorklist(t *testing.T) {
	dir := os.Getenv("SFL_REAL_SPLIT")
	if dir == "" {
		t.Skip("set SFL_REAL_SPLIT to a dir with .zip.NNN / .partN.rar sets")
	}
	if testing.Short() {
		t.Skip("skipping real-data worklist under -short")
	}
	items, err := buildWorklist(dir, false, 0, NewProgress())
	if err != nil {
		t.Fatal(err)
	}
	var split, rar, leaked int
	for _, it := range items {
		switch it.assembly {
		case assemblySplitParts:
			split++
		case assemblyRarVolumes:
			rar++
		}
		if isSplitArchivePart(it.path) && it.assembly != assemblySplitParts {
			leaked++
		}
	}
	t.Logf("worklist: %d items, split-sets=%d rar-volume-sets=%d", len(items), split, rar)
	if split == 0 {
		t.Fatalf("expected at least one .zip.NNN/.7z.NNN split set in %s", dir)
	}
	if leaked != 0 {
		t.Fatalf("%d split part(s) leaked as non-split items (silent data loss)", leaked)
	}
}

// TestGroupArchiveVolumesOldStyleRarSet proves old-style multi-volume RAR sets
// ("<name>.rar" + "<name>.rNN" continuations) group into ONE assemblyRarVolumes
// item carrying the ordered set, with the full-set weight; plain rars stay
// single items and orphaned continuations become one missing-first skip.
func TestGroupArchiveVolumesOldStyleRarSet(t *testing.T) {
	dir := t.TempDir()
	rar := touch(t, filepath.Join(dir, "set.rar"))
	r00 := touch(t, filepath.Join(dir, "set.r00"))
	r01 := touch(t, filepath.Join(dir, "set.r01"))
	plain := touch(t, filepath.Join(dir, "loose.rar"))
	archives := sortPaths([]string{rar, r00, r01, plain})

	items := groupArchiveVolumes(archives, fixedWeight, idKey)
	var set, single *workItem
	stray := 0
	for i := range items {
		switch {
		case items[i].assembly == assemblyRarVolumes && len(items[i].volumes) > 1:
			set = &items[i]
		case items[i].assembly == assemblySingle && items[i].path == plain:
			single = &items[i]
		default:
			stray++
		}
	}
	if set == nil || single == nil || stray != 0 {
		t.Fatalf("items = %+v, want one old-style set item + one plain, no strays", items)
	}
	if set.path != rar {
		t.Fatalf("set item path = %q, want the leading .rar %q", set.path, rar)
	}
	want := []string{rar, r00, r01}
	if len(set.volumes) != 3 {
		t.Fatalf("volumes = %v, want the .rar first then .rNN continuations", set.volumes)
	}
	for i := range want {
		if set.volumes[i] != want[i] {
			t.Fatalf("volumes[%d] = %q, want %q", i, set.volumes[i], want[i])
		}
	}
	if set.weight != 300 {
		t.Fatalf("weight = %d, want 300 (sum of the full set)", set.weight)
	}
	if single.path != plain {
		t.Fatalf("plain rar item path = %q, want %q", single.path, plain)
	}

	// Orphaned continuations without their .rar: one missing-first skip carrying
	// the exact .rNN parts present (for the history fingerprint), never
	// independently processed.
	orphanDir := t.TempDir()
	o0 := touch(t, filepath.Join(orphanDir, "x.r00"))
	o1 := touch(t, filepath.Join(orphanDir, "x.r01"))
	items = groupArchiveVolumes(sortPaths([]string{o0, o1}), fixedWeight, idKey)
	if len(items) != 1 || !items[0].missingFirstVolume || items[0].assembly != assemblyRarVolumes {
		t.Fatalf("orphan: items=%+v, want exactly 1 missing-first skip", items)
	}
	if got := items[0].volumes; len(got) != 2 || got[0] != o0 || got[1] != o1 {
		t.Fatalf("orphan volumes = %v, want both present continuations [%s %s]", got, o0, o1)
	}
}

// TestVolumeSetExpandsOldStyleRarSet proves -del and single-file discovery see
// the full on-disk old-style set (deletion accounting must include .rNN parts).
func TestVolumeSetExpandsOldStyleRarSet(t *testing.T) {
	dir := t.TempDir()
	first := touch(t, filepath.Join(dir, "set.rar"))
	r00 := touch(t, filepath.Join(dir, "set.r00"))
	r01 := touch(t, filepath.Join(dir, "set.r01"))
	touch(t, filepath.Join(dir, "unrelated.rar"))

	want := []string{first, r00, r01}
	if got := VolumeSet(first); len(got) != len(want) {
		t.Fatalf("VolumeSet(first) = %v, want %v", got, want)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("VolumeSet(first)[%d] = %q, want %q", i, got[i], want[i])
			}
		}
	}
	// Naming a continuation directly still expands to the whole set.
	if got := VolumeSet(r01); len(got) != 3 || got[0] != first {
		t.Fatalf("VolumeSet(continuation) = %v, want the full set led by %q", got, first)
	}
	// A plain rar with no .rNN siblings stays on the fast path.
	if got := VolumeSet(filepath.Join(dir, "unrelated.rar")); len(got) != 1 || got[0] != filepath.Join(dir, "unrelated.rar") {
		t.Fatalf("VolumeSet(plain) = %v, want just the path", got)
	}
}

// TestBuildWorklistDiscoversOldStyleRarParts proves the discover.go change:
// .rNN continuations under the input root are enqueued (their extension is not
// a recognised archive ext) and grouped with their .rar, so nothing leaks as an
// independent item.
func TestBuildWorklistDiscoversOldStyleRarParts(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"set.rar", "set.r00", "set.r01"} {
		touch(t, filepath.Join(root, n))
	}
	touch(t, filepath.Join(root, "other.zip")) // plain archive still discovered
	if err := os.WriteFile(filepath.Join(root, "Passwords.txt"),
		[]byte("URL: https://e.com\nUSER: u\nPASS: p\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	items, err := buildWorklist(root, true, 0, NewProgress())
	if err != nil {
		t.Fatal(err)
	}
	rarSets, strays := 0, 0
	for _, it := range items {
		if it.assembly == assemblyRarVolumes && len(it.volumes) == 3 {
			rarSets++
		}
		if isOldStyleRarPart(it.path) && !it.missingFirstVolume && it.assembly != assemblyRarVolumes {
			strays++
		}
	}
	if rarSets != 1 {
		t.Fatalf("got %d old-style set items, want exactly 1: %+v", rarSets, items)
	}
	if strays != 0 {
		t.Fatalf("an old-style part leaked as its own item: %+v", items)
	}
}

// Single-file input naming the old-style first volume: discovery must expand to
// the full on-disk set so weight and the volume count reflect every part.
func TestBuildWorklistExpandsSingleFileOldStyleRarSet(t *testing.T) {
	dir := t.TempDir()
	sizes := map[string]int{"set.rar": 100, "set.r00": 200, "set.r01": 300}
	for name, n := range sizes {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	items, err := buildWorklist(filepath.Join(dir, "set.rar"), false, 0, NewProgress())
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1 (collapsed set): %+v", len(items), items)
	}
	it := items[0]
	if it.assembly != assemblyRarVolumes {
		t.Fatalf("assembly = %v, want assemblyRarVolumes", it.assembly)
	}
	if len(it.volumes) != 3 {
		t.Fatalf("volumes = %v, want all 3 volumes", it.volumes)
	}
	if it.weight != 600 {
		t.Fatalf("weight = %d, want 600 (sum of all volumes, not just the .rar)", it.weight)
	}
}
