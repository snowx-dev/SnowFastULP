package tuiframe

import "testing"

// BenchmarkPadOrTrimCellFixtures (item 90, A11 perf gate): the engine cut
// seam over the fixture classes x contended budgets. The exact-budget fix
// adds one VisibleWidth re-measure on cut rows only — this benchmark is the
// base-vs-tip comparator (gate: within 25%).
func BenchmarkPadOrTrimCellFixtures(b *testing.B) {
	fixtures := []string{
		"TELEGRAM- @DEMO_TEST_LINES_652_8000000.txt a very long ascii name over budget",
		"Obsidian Ulps Free Bonus🪻.txt plus filler text so this name overruns the cell budget",
		"fam 👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦👨‍👩‍👧‍👦.txt",
		"café-décor-notes-extremely-long-combining-marks-fixture-file-name-overruns.txt",
		"cjk 漢字テスト名前テスト名前テスト名前テスト名前.txt",
		"\x1b[38;2;255;100;100m" + "cjk 漢字テスト名前テスト名前テスト名前テスト名前.txt" + "\x1b[0m",
		"pw.txt",
		"",
	}
	budgets := []int{13, 17, 18, 26, 46}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, in := range fixtures {
			for _, budget := range budgets {
				PadOrTrimCell(in, budget)
			}
		}
	}
}
