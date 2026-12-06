package sflog

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// Live-cookie-counter parity: the Progress atomics must mirror the sink's
// snapshot counts exactly (files pre-dedup, entries kept rows, victims
// distinct matched), under concurrent members.
func TestCookieProgressParityConcurrent(t *testing.T) {
	prog := NewProgress()
	prog.EnableCookies()
	sink := newCookieSink(testFilter(), prog)
	const workers = 8
	const perWorker = 25
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				name := fmt.Sprintf("v%d/Cookies/Chrome_Default.txt", w*perWorker+i)
				sink.addCookieFile(name, "pack.zip", 0, []byte(cookieTSV), 0, "", "")
				sink.addSysinfo(fmt.Sprintf("v%d/information.txt", w*perWorker+i), "pack.zip", 0, []byte(sysinfoA))
			}
		}(w)
	}
	wg.Wait()
	rows, _, files, matched := sink.snapshot()
	if prog.CookieFiles() != int64(files) {
		t.Fatalf("prog files %d != sink %d", prog.CookieFiles(), files)
	}
	if prog.CookieEntries() != int64(len(rows)) {
		t.Fatalf("prog entries %d != sink rows %d", prog.CookieEntries(), len(rows))
	}
	if prog.CookieVictims() != int64(matched) {
		t.Fatalf("prog victims %d != sink matched %d", prog.CookieVictims(), matched)
	}
	// Each fixture member carries 3 filter-matched rows.
	if want := int64(workers * perWorker * 3); prog.CookieEntries() != want {
		t.Fatalf("entries = %d, want %d", prog.CookieEntries(), want)
	}
	if want := int64(workers * perWorker); prog.CookieVictims() != want {
		t.Fatalf("victims = %d, want %d", prog.CookieVictims(), want)
	}
}

// End-of-run parity: after Run, the Progress accessors equal the ExtractStats
// cookie counters (both read the same sink).
func TestEngineCookieProgressParityEndOfRun(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Google Chrome_Default.txt": []byte(cookieTSV),
		"v1/Cookies/opera_default.txt":         []byte(memoryTSV),
		"v1/information.txt":                   []byte(sysinfoA),
	})
	prog := NewProgress()
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter(), Progress: prog}
	stats, _ := runCookieEngine(t, eng, path)
	if stats.CookieFiles != 2 {
		t.Fatalf("CookieFiles = %d, want 2 (memory dump still counts as a read member)", stats.CookieFiles)
	}
	if prog.CookieFiles() != int64(stats.CookieFiles) ||
		prog.CookieEntries() != int64(stats.CookieEntries) ||
		prog.CookieVictims() != int64(stats.CookieVictims) {
		t.Fatalf("prog (files=%d entries=%d victims=%d) != stats (files=%d entries=%d victims=%d)",
			prog.CookieFiles(), prog.CookieEntries(), prog.CookieVictims(),
			stats.CookieFiles, stats.CookieEntries, stats.CookieVictims)
	}
	if !prog.CookieEnabled() {
		t.Fatal("CookieEnabled must be true after a -cookies run")
	}
}

// Gating: with CookieFilter nil the accessors read 0 and the snapshot omits
// the cookies block entirely (json-parsed, not substring).
func TestEngineCookieProgressGatedWithoutFilter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{"v1/Cookies/Google Chrome_Default.txt": []byte(cookieTSV)})
	prog := NewProgress()
	eng := &Engine{Workers: 2, Passwords: []string{""}, Progress: prog}
	stats, _ := runCookieEngine(t, eng, path)
	if prog.CookieEnabled() || prog.CookieFiles() != 0 || prog.CookieEntries() != 0 || prog.CookieVictims() != 0 {
		t.Fatalf("gated counters must be zero: enabled=%v files=%d entries=%d victims=%d",
			prog.CookieEnabled(), prog.CookieFiles(), prog.CookieEntries(), prog.CookieVictims())
	}
	if stats.CookieFiles != 0 || stats.CookieEntries != 0 || stats.CookieVictims != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	// The snapshot's own gate: even with counters set, cookieOn off → omitted.
	prog.addCookieFiles(1)
	prog.setPhase(phaseExtract)
	snap := prog.TUIStatSnapshot(0, time.Now())
	if snap.Cookies != nil {
		t.Fatalf("gated snapshot must omit cookies, got %+v", snap.Cookies)
	}
	// And a cookies-on snapshot must carry the block with wire keys.
	prog2 := NewProgress()
	prog2.EnableCookies()
	prog2.setPhase(phaseExtract)
	prog2.addCookieFiles(3)
	prog2.addCookieEntries(7)
	prog2.addCookieVictims(2)
	snap2 := prog2.TUIStatSnapshot(0, time.Now())
	if snap2.Cookies == nil || !snap2.Cookies.Enabled ||
		snap2.Cookies.Files != 3 || snap2.Cookies.Entries != 7 || snap2.Cookies.Victims != 2 {
		t.Fatalf("cookies block = %+v, want enabled files=3 entries=7 victims=2", snap2.Cookies)
	}
	b, err := json.Marshal(snap2)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	ck, ok := wire["cookies"].(map[string]any)
	if !ok {
		t.Fatalf("cookies block missing on the wire: %s", b)
	}
	for _, k := range []string{"enabled", "files", "entries", "victims"} {
		if _, ok := ck[k]; !ok {
			t.Fatalf("cookies lost %q: %v", k, ck)
		}
	}
}

// Member-bounded debug lines: one line per parsed cookie member, one per
// sysinfo member, one per cookie read failure — never per-row.
func TestCookieMemberDebugLines(t *testing.T) {
	dir := t.TempDir()
	// 33 MiB zero member trips the 32 MiB read cap (deflates tiny).
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Chrome_Default.txt":   []byte(cookieTSV),
		"v1/Cookies/Chrome_Profile 2.txt": []byte(cookieTSV),
		"v1/Cookies/bomb.txt":             make([]byte, maxCookieFileBytes+1),
		"v1/information.txt":              []byte(sysinfoA),
	})
	var mu sync.Mutex
	var lines []string
	prog := NewProgress()
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter(), Progress: prog}
	eng.Debug = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	stats, _ := runCookieEngine(t, eng, path)
	if prog.CookieFiles() != int64(stats.CookieFiles) || prog.CookieEntries() != int64(stats.CookieEntries) {
		t.Fatalf("parity broke on the failure fixture: prog files=%d entries=%d stats files=%d entries=%d",
			prog.CookieFiles(), prog.CookieEntries(), stats.CookieFiles, stats.CookieEntries)
	}

	mu.Lock()
	defer mu.Unlock()
	parsedRe := regexp.MustCompile(`cookie .+: \d+ row\(s\), \d+ matched`)
	failedRe := regexp.MustCompile(`cookie .+: read failed: cookie file exceeds read limit`)
	sysinfoRe := regexp.MustCompile(`sysinfo .+: parsed`)
	var parsed, failed, sysinfo int
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "cookie ") && parsedRe.MatchString(l):
			parsed++
		case strings.HasPrefix(l, "cookie ") && failedRe.MatchString(l):
			failed++
		case strings.HasPrefix(l, "sysinfo "):
			if !sysinfoRe.MatchString(l) {
				t.Errorf("sysinfo line lacks the parsed/unparseable shape: %q", l)
			}
			sysinfo++
		}
	}
	if parsed != 2 || failed != 1 || sysinfo != 1 {
		t.Fatalf("debug lines: parsed=%d failed=%d sysinfo=%d (want 2/1/1); all=%v",
			parsed, failed, sysinfo, lines)
	}
	for _, l := range lines {
		if strings.Contains(l, "sxyz") || strings.Contains(l, "1.2.3.4") {
			t.Errorf("debug line leaks cookie/sysinfo values: %q", l)
		}
	}
}

// A failing SYSINFO member on the zip path must stay silent (locked decision:
// sysinfo failures are never an issue) — no IssueCookieCopy, no HadIssue, no
// cookie read-failed debug line. Mirrors the rar/7z guard.
func TestZipSysinfoFailureStaysSilent(t *testing.T) {
	dir := t.TempDir()
	// 33 MiB zero member trips the 32 MiB read cap (deflates tiny).
	path := filepath.Join(dir, "pack.zip")
	writeZipMembers(t, path, map[string][]byte{
		"v1/Cookies/Chrome_Default.txt": []byte(cookieTSV),
		"v1/information.txt":            make([]byte, maxCookieFileBytes+1),
	})
	var mu sync.Mutex
	var lines []string
	prog := NewProgress()
	eng := &Engine{Workers: 2, Passwords: []string{""}, CookieFilter: testFilter(), Progress: prog}
	eng.Debug = func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, fmt.Sprintf(format, args...))
	}
	stats, _ := runCookieEngine(t, eng, path)
	for _, is := range stats.Issues {
		if is.Kind == IssueCookieCopy {
			t.Fatalf("failing zip sysinfo member emitted %v: %+v", is.Kind, is)
		}
	}
	// Cookie-only fixtures classify no-ULP (locked contract), so HadIssue is
	// legitimately true — the silent rule asserts the ISSUE KIND, not the
	// flag: exactly one noULP issue, no cookie-copy for the failing sysinfo.
	if len(stats.Issues) != 1 || stats.Issues[0].Kind != IssueNoULP {
		t.Fatalf("issues = %+v, want exactly one noULP (no cookie-copy for the failing sysinfo)", stats.Issues)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, l := range lines {
		if strings.HasPrefix(l, "cookie ") && strings.Contains(l, "information.txt") {
			t.Errorf("failing zip sysinfo member logged a cookie failure line: %q", l)
		}
	}
	// The good cookie member still parses and counts.
	if stats.CookieFiles != 1 || stats.CookieEntries != 3 {
		t.Fatalf("CookieFiles=%d CookieEntries=%d, want 1/3", stats.CookieFiles, stats.CookieEntries)
	}
}
