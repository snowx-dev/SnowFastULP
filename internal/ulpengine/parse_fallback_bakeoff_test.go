package ulpengine

import (
	"bufio"
	"os"
	"strings"
	"testing"
)

// Real-corpus bake-off gate (plan §5 step 4, reviewer-1 gate): re-run the
// coordinator's zz_final_test.go counts against the PRODUCTION
// parseBestEffort (fallback behind the byte-0 chain) over the owner-approved
// READ-ONLY corpus files. Targets (zz_final_test.go / zz_diff_test.go):
//
//	mix 23.11 #1374.txt            → recovered ≥ 1.44M lines, 0 mangled
//	@DemoVault1 - Free ULP (35).txt → +1,141 recovered, 0 new mangled,
//	                                  12,408 pre-existing byte-0 mangled UNCHANGED
//
// Env-guarded: runs only when SFU_BESTEFFORT_BAKEOFF names the directory
// holding the two corpus files, so CI and `go test ./...` skip it.
func TestBestEffortRealCorpusBakeoff(t *testing.T) {
	dir := os.Getenv("SFU_BESTEFFORT_BAKEOFF")
	if dir == "" {
		t.Skip("set SFU_BESTEFFORT_BAKEOFF=<corpus dir> to run the real-corpus gate")
	}
	files := []string{
		"mix 23.11 #1374.txt",
		"@DemoVault1 - Free ULP (35).txt",
	}
	for _, name := range files {
		t.Run(name, func(t *testing.T) {
			f, err := os.Open(dir + string(os.PathSeparator) + name)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			defer f.Close()
			var lines, cur, fin, curMangled, finMangled, newAdmits, newMangled int64
			sc := bufio.NewScanner(f)
			sc.Buffer(make([]byte, 1024*1024), 1024*1024)
			for sc.Scan() {
				line := strings.TrimRight(sc.Text(), "\r")
				lines++
				_, cu, _, cp, cok := parse(line)
				if cok {
					cur++
					if mangledHeur(cu, cp) {
						curMangled++
					}
				}
				// production pipeline: byte-0 chain first, fallback lanes only
				// on its rejects
				fok := cok
				var fu, fp string
				if cok {
					fu, fp = cu, cp
				} else {
					_, fu, _, fp, _, fok = parseBestEffort(line)
				}
				if fok {
					fin++
					if mangledHeur(fu, fp) {
						finMangled++
					}
				}
				if fok && !cok {
					newAdmits++
					if mangledHeur(fu, fp) {
						newMangled++
					}
				}
			}
			delta := fin - cur
			t.Logf("lines=%d current=%d final=%d (+%d) | mangled current=%d final=%d newAdmits=%d newMangled=%d",
				lines, cur, fin, delta, curMangled, finMangled, newAdmits, newMangled)
			if curMangled != finMangled || newMangled != 0 {
				t.Errorf("mangled drift: current=%d final=%d new=%d (want unchanged/0)",
					curMangled, finMangled, newMangled)
			}
			bakeoffCheckDelta(t, name, delta)
		})
	}
}

// mangledHeur is zz_diff_test.go's admission-quality heuristic: a record
// whose url or password carries the ad tail (t.me, emoji, whitespace) is a
// MANGLED credential, not a new one (parser-bakeoff lock).
func mangledHeur(u, p string) bool {
	return strings.Contains(p, "t.me/") || strings.Contains(u, "t.me/") ||
		strings.ContainsAny(u, " \t") || strings.ContainsAny(p, " \t") ||
		strings.Contains(p, "🎯")
}

// bakeoffCheckDelta pins the coordinator's verified targets.
func bakeoffCheckDelta(t *testing.T, name string, delta int64) {
	t.Helper()
	switch {
	case strings.HasPrefix(name, "mix"):
		if delta < 1_440_000 {
			t.Errorf("mix delta = %d, want ≥ 1,440,000 (coordinator: 1,448,141)", delta)
		}
	case strings.Contains(name, "DemoVault1"):
		if delta < 1_100 || delta > 1_200 {
			t.Errorf("DemoVault1 delta = %d, want 1,141 ± small", delta)
		}
	}
}
