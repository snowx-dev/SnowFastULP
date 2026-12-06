package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// shared .zst ingest live e2e gates (G1–G5), all one-shot -no-tui runs
// through the real binary with full XDG isolation. The custom-config arms
// exec the binary DIRECTLY with exactly ONE -config (the sfuE2ECommand
// helper always injects an empty config; a stacked one silently loses).

// writeZstStoredE2E writes a shared .zst of newline-terminated stored lines
// (the FormatRecord layout a real library archive carries).
func writeZstStoredE2E(t *testing.T, path string, lines []string) {
	t.Helper()
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range lines {
		if _, err := w.Write([]byte(ln + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runSFUConfigE2E execs the binary with a custom config body (exactly one
// -config). Returns combined output + the process exit code.
func runSFUConfigE2E(t *testing.T, bin, workdir, configBody, input string, args ...string) (string, int) {
	t.Helper()
	configPath := filepath.Join(workdir, "config.toml")
	if err := os.WriteFile(configPath, []byte(configBody), 0o600); err != nil {
		t.Fatal(err)
	}
	argv := []string{"-config", configPath, "-no-tui", "-no-update-check"}
	argv = append(argv, args...)
	argv = append(argv, input)
	cmd := exec.Command(bin, argv...)
	cmd.Dir = workdir
	dataHome := filepath.Join(workdir, "data-home")
	configHome := filepath.Join(workdir, "config-home")
	cmd.Env = append(os.Environ(), "XDG_DATA_HOME="+dataHome, "XDG_CONFIG_HOME="+configHome)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("sfu exec: %v\n%s", err, out)
	}
	return string(out), code
}

// snapshotLibrary captures rel path → (size, sha256[:16], mtime-nano) for
// every file under dir: the refusal contract pins BYTE-identical library
// state, so size alone would pass a same-size mutation.
func snapshotLibrary(t *testing.T, dir string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if d.IsDir() {
			return nil
		}
		info, serr := d.Info()
		if serr != nil {
			return serr
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return rerr
		}
		h := sha256.Sum256(readFileBytes(t, p))
		snap[rel] = fmt.Sprintf("%d|%x|%d", info.Size(), h[:8], info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func readFileBytes(t *testing.T, p string) []byte {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func snapshotEqual(t *testing.T, before, after map[string]string) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("library file set changed: %d → %d entries\nbefore %v\nafter %v", len(before), len(after), before, after)
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("library file changed: %s %q → %q", k, v, after[k])
		}
	}
}

// a local library built through the real pipeline: 3 records
func buildLocalLibrary(t *testing.T, bin, workdir string) string {
	t.Helper()
	in := filepath.Join(workdir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "Passwords.txt"),
		[]byte("https://site-a.example/l:u1:p1\nhttps://site-b.example/l:u2:p2\nhttps://site-c.example/l:u3:p3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runSFUE2E(t, bin, workdir, in, "-od", "lib")
	return in
}

// G2: pro param ON — a shared .zst ingests through the real pipeline with
// dedup against the local library; a rerun dedups to a no-op publish.
func TestSharedZstE2EIngestAndDedup(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	buildLocalLibrary(t, bin, workdir)

	shared := filepath.Join(workdir, "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	// L2/L3 already in the library, L4 is new
	writeZstStoredE2E(t, filepath.Join(shared, "friend_library.zst"),
		[]string{"https://site-b.example/l:u2:p2", "https://site-c.example/l:u3:p3", "https://site-d.example/l:u4:p4"})

	out, code := runSFUConfigE2E(t, bin, workdir, "", shared, "-shared-zst", "-od", "lib")
	if code != 0 {
		t.Fatalf("shared ingest run failed (exit %d):\n%s", code, out)
	}
	// the library gained exactly one new archive (the run's own output for
	// the one new record) beside the producer's: two .txt.zst archives, and
	// the shared .zst itself never moves into the library
	libEntries := regularFiles(t, filepath.Join(workdir, "lib"))
	archives := 0
	for _, f := range libEntries {
		name := filepath.Base(f)
		if name == "friend_library.zst" {
			t.Fatal("the shared .zst itself must never be moved into the library")
		}
		if strings.HasSuffix(name, ".txt.zst") {
			archives++
		}
	}
	if archives != 2 {
		t.Fatalf("library shape after shared ingest: want 2 archives, got %d (%v)", archives, libEntries)
	}
	// record-level dedup pin: the shared run's published archive carries
	// ONLY the missing record (u4) — dedup dropped u2/u3 at record level,
	// not just at archive level
	published := newestZstArchive(t, filepath.Join(workdir, "lib"))
	recs := readZstStoredE2E(t, published)
	if len(recs) != 1 || !strings.Contains(recs[0], "u4") {
		t.Fatalf("published archive must hold exactly the missing record, got %v", recs)
	}

	// rerun of the SAME shared dir: every line is now a library hit →
	// zero unique → nothing published, archive count unchanged
	out, code = runSFUConfigE2E(t, bin, workdir, "", shared, "-shared-zst", "-od", "lib")
	if code != 0 {
		t.Fatalf("shared rerun failed (exit %d):\n%s", code, out)
	}
	if got := zstArchiveCount(t, filepath.Join(workdir, "lib")); got != 2 {
		t.Fatalf("fully-deduped rerun must publish nothing: 2 → %d archives", got)
	}

	// library health: the -no-fast-path arm (bucketed shard path) ingests a
	// fresh shared archive too, exercising scanChunk's zstd wrap
	shared2 := filepath.Join(workdir, "shared2")
	if err := os.MkdirAll(shared2, 0o755); err != nil {
		t.Fatal(err)
	}
	writeZstStoredE2E(t, filepath.Join(shared2, "other_library.zst"),
		[]string{"https://site-e.example/l:u5:p5"})
	out, code = runSFUConfigE2E(t, bin, workdir, "", shared2, "-shared-zst", "-no-fast-path", "-od", "lib")
	if code != 0 {
		t.Fatalf("bucketed-path shared ingest failed (exit %d):\n%s", code, out)
	}
	if got := zstArchiveCount(t, filepath.Join(workdir, "lib")); got != 3 {
		t.Fatalf("bucketed-path ingest must publish one more archive: 3 → %d", got)
	}
}

// newestZstArchive returns the sfu_*.txt.zst archive with the newest mtime.
func newestZstArchive(t *testing.T, dir string) string {
	t.Helper()
	var best string
	var bestTime int64
	for _, f := range regularFiles(t, dir) {
		if !strings.HasSuffix(filepath.Base(f), ".txt.zst") {
			continue
		}
		info, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		if info.ModTime().UnixNano() > bestTime {
			bestTime = info.ModTime().UnixNano()
			best = f
		}
	}
	if best == "" {
		t.Fatal("no archive found")
	}
	return best
}

// readZstStoredE2E decodes a .zst of stored lines back to its records.
func readZstStoredE2E(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dec, err := zstd.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	out, err := io.ReadAll(dec)
	if err != nil {
		t.Fatal(err)
	}
	var recs []string
	for _, ln := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if strings.TrimSpace(ln) != "" {
			recs = append(recs, ln)
		}
	}
	return recs
}

// zstArchiveCount counts the sfu_*.txt.zst archives directly in dir.
func zstArchiveCount(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	for _, f := range regularFiles(t, dir) {
		if strings.HasSuffix(filepath.Base(f), ".txt.zst") {
			n++
		}
	}
	return n
}

// G1 (regression, must pass at base AND tip): feature OFF — .zst is not a
// candidate; the run proceeds .txt-only and the file is untouched.
func TestSharedZstE2EOffInvisible(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	in := filepath.Join(workdir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "Passwords.txt"), []byte("https://site-a.example/l:u1:p1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	junk := filepath.Join(in, "junk.zst")
	writeZstStoredE2E(t, junk, []string{"https://site-a.example/l:u1:p1"})
	junkBefore, err := os.ReadFile(junk)
	if err != nil {
		t.Fatal(err)
	}

	out, code := runSFUConfigE2E(t, bin, workdir, "", in, "-o", "out/")
	if code != 0 {
		t.Fatalf("OFF run failed (exit %d):\n%s", code, out)
	}
	junkAfter, err := os.ReadFile(junk)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(junkBefore, junkAfter) {
		t.Fatal("OFF run must leave the .zst byte-identical")
	}
	// a direct .zst file arg keeps the exact .txt-only refusal
	_, code = runSFUConfigE2E(t, bin, workdir, "", junk)
	if code == 0 {
		t.Fatal("direct .zst file arg must be refused while OFF")
	}
}

// G3: the config kill switch beats the pro param — one-line notice, .zst
// invisible, run proceeds; config true alone enables persistently.
func TestSharedZstE2EConfigKillSwitchAndTrue(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	buildLocalLibrary(t, bin, workdir)
	shared := filepath.Join(workdir, "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	writeZstStoredE2E(t, filepath.Join(shared, "friend_library.zst"),
		[]string{"https://site-d.example/l:u4:p4"})
	zstPath := filepath.Join(shared, "friend_library.zst")
	before, err := os.ReadFile(zstPath)
	if err != nil {
		t.Fatal(err)
	}

	// config false + pro param: disabled — the zst-only dir becomes exactly
	// what it is while OFF (nothing discovered, exit 4), with the notice
	out, code := runSFUConfigE2E(t, bin, workdir, "[sfu]\nshared_zst_ingest = false\n", shared, "-shared-zst", "-od", "lib")
	if code != 4 {
		t.Fatalf("kill-switch run must behave exactly like OFF (exit 4), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "-shared-zst ignored") || !strings.Contains(out, "shared_zst_ingest") {
		t.Fatalf("kill-switch must emit the one-line notice:\n%s", out)
	}
	after, err := os.ReadFile(zstPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("kill switch must leave the .zst byte-identical")
	}
	// the library gained nothing from the .zst (one producer archive only)
	if got := zstArchiveCount(t, filepath.Join(workdir, "lib")); got != 1 {
		t.Fatalf("kill-switch library must hold only the producer archive, got %d", got)
	}

	// config true with NO pro param: persistently enabled
	out, code = runSFUConfigE2E(t, bin, workdir, "[sfu]\nshared_zst_ingest = true\n", shared, "-od", "lib")
	if code != 0 {
		t.Fatalf("config-true run failed (exit %d):\n%s", code, out)
	}
	if strings.Contains(out, "-shared-zst ignored") {
		t.Fatalf("config true must not emit the kill-switch notice:\n%s", out)
	}
	if got := zstArchiveCount(t, filepath.Join(workdir, "lib")); got != 2 {
		t.Fatalf("config true must ingest the shared .zst, library has %d archives", got)
	}
}

// the kill-switch notice survives -silent (it is usage-error-adjacent, the
// class -silent's contract keeps alive), and the disabled run still exits 4.
func TestSharedZstE2EKillSwitchNoticeUnderSilent(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	shared := filepath.Join(workdir, "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	writeZstStoredE2E(t, filepath.Join(shared, "friend_library.zst"),
		[]string{"https://site-d.example/l:u4:p4"})

	out, code := runSFUConfigE2E(t, bin, workdir, "[sfu]\nshared_zst_ingest = false\n",
		shared, "-shared-zst", "-silent", "-od", "lib")
	if code != 4 {
		t.Fatalf("kill-switch -silent run must behave like OFF (exit 4), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "-shared-zst ignored") {
		t.Fatalf("kill-switch notice must survive -silent:\n%s", out)
	}
}

// G4: malformed / truncated .zst → one-line refusal, exit 1, byte-identical
// library (no partial state); a mixed batch refuses the whole run.
func TestSharedZstE2EMalformedRefusal(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	buildLocalLibrary(t, bin, workdir)
	libSnap := snapshotLibrary(t, filepath.Join(workdir, "lib"))

	shared := filepath.Join(workdir, "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "garbage.zst"), bytes.Repeat([]byte{0x42}, 64), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := runSFUConfigE2E(t, bin, workdir, "", shared, "-shared-zst", "-od", "lib")
	if code != 4 {
		t.Fatalf("malformed .zst must refuse as nothing-usable (exit 4), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "garbage.zst") || !strings.Contains(out, "corrupt archive") {
		t.Fatalf("refusal must name the file and the corrupt-archive class:\n%s", out)
	}
	snapshotEqual(t, libSnap, snapshotLibrary(t, filepath.Join(workdir, "lib")))

	// same malformed arm through the BUCKETED shard path (-no-fast-path):
	// the scanChunk decode wrap and its zstReadError/gate arms are only
	// exercised there
	out, code = runSFUConfigE2E(t, bin, workdir, "", shared, "-shared-zst", "-no-fast-path", "-od", "lib")
	if code != 4 || !strings.Contains(out, "corrupt archive") {
		t.Fatalf("bucketed-path malformed refusal must hold (exit %d):\n%s", code, out)
	}
	snapshotEqual(t, libSnap, snapshotLibrary(t, filepath.Join(workdir, "lib")))

	// mixed batch: the good .txt's work is discarded transactionally
	mix := filepath.Join(workdir, "mix")
	if err := os.MkdirAll(mix, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mix, "Passwords.txt"), []byte("https://site-z.example/l:u9:p9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mix, "broken.zst"), bytes.Repeat([]byte{0x11}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code = runSFUConfigE2E(t, bin, workdir, "", mix, "-shared-zst", "-od", "lib")
	if code != 4 {
		t.Fatalf("mixed malformed batch must refuse as nothing-usable (exit 4), got %d:\n%s", code, out)
	}
	snapshotEqual(t, libSnap, snapshotLibrary(t, filepath.Join(workdir, "lib")))

	// truncated valid stream: mid-stream read failure, same class
	trunc := filepath.Join(workdir, "trunc")
	if err := os.MkdirAll(trunc, 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		fmt.Fprintf(w, "https://site-%d.example/l:u%d:p%d\n", i, i, i)
	}
	w.Close()
	full := buf.Bytes()
	if err := os.WriteFile(filepath.Join(trunc, "cut.zst"), full[:len(full)/3], 0o600); err != nil {
		t.Fatal(err)
	}
	out, code = runSFUConfigE2E(t, bin, workdir, "", trunc, "-shared-zst", "-od", "lib")
	if code != 4 {
		t.Fatalf("truncated .zst must refuse as nothing-usable (exit 4), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "corrupt archive") {
		t.Fatalf("truncated refusal must carry the corrupt-archive class:\n%s", out)
	}
	snapshotEqual(t, libSnap, snapshotLibrary(t, filepath.Join(workdir, "lib")))

	// zero-byte candidate: refused, never silently skipped (the .txt
	// size<=0 convenience must not leak into the .zst candidate class)
	empty := filepath.Join(workdir, "emptydir")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(empty, "blank.zst"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, code = runSFUConfigE2E(t, bin, workdir, "", empty, "-shared-zst", "-od", "lib")
	if code != 4 || !strings.Contains(out, "blank.zst") {
		t.Fatalf("zero-byte .zst must refuse naming the file (exit %d):\n%s", code, out)
	}
	snapshotEqual(t, libSnap, snapshotLibrary(t, filepath.Join(workdir, "lib")))
}

// the foreign-archive gate: a VALID zstd stream whose lines parse to
// nothing is not a SnowFast ingest archive — refused with a one-liner
// (exit 4), never silently ignored (this is the README's headline promise).
func TestSharedZstE2EForeignArchiveRefused(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	buildLocalLibrary(t, bin, workdir)
	libSnap := snapshotLibrary(t, filepath.Join(workdir, "lib"))

	shared := filepath.Join(workdir, "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	writeZstStoredE2E(t, filepath.Join(shared, "foreign.zst"),
		[]string{"gibberish line one", "totally not credentials ::", "no structure here"})
	out, code := runSFUConfigE2E(t, bin, workdir, "", shared, "-shared-zst", "-od", "lib")
	if code != 4 {
		t.Fatalf("foreign .zst must refuse as nothing-usable (exit 4), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "foreign.zst") || !strings.Contains(out, "not a SnowFast ingest archive") {
		t.Fatalf("refusal must name the file and the foreign-archive class:\n%s", out)
	}
	snapshotEqual(t, libSnap, snapshotLibrary(t, filepath.Join(workdir, "lib")))
	// the same gate through the bucketed shard path
	out, code = runSFUConfigE2E(t, bin, workdir, "", shared, "-shared-zst", "-no-fast-path", "-od", "lib")
	if code != 4 || !strings.Contains(out, "not a SnowFast ingest archive") {
		t.Fatalf("bucketed-path foreign refusal must hold (exit %d):\n%s", code, out)
	}
	snapshotEqual(t, libSnap, snapshotLibrary(t, filepath.Join(workdir, "lib")))
}

// G5: a ride-along sidecar that disagrees with the archive bytes refuses,
// naming the sidecar and the mismatched field, before anything opens.
func TestSharedZstE2ESidecarMismatch(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	buildLocalLibrary(t, bin, workdir)
	libSnap := snapshotLibrary(t, filepath.Join(workdir, "lib"))

	// find the producer archive's sidecars inside the real library
	libDir := filepath.Join(workdir, "lib")
	var archName string
	entries, err := os.ReadDir(libDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".txt.zst") {
			archName = e.Name()
		}
	}
	if archName == "" {
		t.Fatal("no producer archive in the built library")
	}

	shared := filepath.Join(workdir, "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	// the same archive content, copied under a DIFFERENT name, with the
	// producer's .idx sidecar renamed to ride along
	if err := copyFile(t, filepath.Join(libDir, archName), filepath.Join(shared, "friend_library.zst")); err != nil {
		t.Fatal(err)
	}
	idxDir := filepath.Join(shared, "sfu_dedup_idx")
	if err := os.MkdirAll(idxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(t, filepath.Join(libDir, "sfu_dedup_idx", archName+".idx"),
		filepath.Join(idxDir, "friend_library.zst.idx")); err != nil {
		t.Fatal(err)
	}
	// the sidecar now describes the LIBRARY archive (its name/size match but
	// the recorded identity was built for the original — same size, same
	// bytes here, so this arm must PASS: identity is content-bound, not
	// name-bound). Force a real size mismatch by truncating the shared copy.
	if err := os.Truncate(filepath.Join(shared, "friend_library.zst"), 8); err != nil {
		t.Fatal(err)
	}
	out, code := runSFUConfigE2E(t, bin, workdir, "", shared, "-shared-zst", "-od", "lib")
	if code != 4 {
		t.Fatalf("size-mismatched .idx must refuse as nothing-usable (exit 4), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "sidecar mismatch") || !strings.Contains(out, ".idx") {
		t.Fatalf("refusal must name the sidecar:\n%s", out)
	}
	snapshotEqual(t, libSnap, snapshotLibrary(t, libDir))

	// sha-mismatch arm via the search sidecar: same size, doctored sha256
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("https://site-d.example/l:u4:p4\n"))
	w.Close()
	if err := os.WriteFile(filepath.Join(shared, "friend_library.zst"), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(idxDir, "friend_library.zst.idx")); err != nil {
		t.Fatal(err)
	}
	sfsDir := filepath.Join(shared, "sfu_search_idx")
	if err := os.MkdirAll(sfsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scPath := filepath.Join(sfsDir, "friend_library.zst.sfsidx.json")
	// the doctored sidecar must be STRUCTURALLY VALID (index.Load passes) so
	// the arm exercises the identity comparison it claims to: a real single
	// frame chunk covering the whole archive, with a wrong recorded sha256
	dummy := map[string]any{
		"version": 2,
		"format":  "snowfastsearch.idx.v2",
		"source":  "friend_library.zst",
		"source_identity": map[string]any{
			"size":               buf.Len(),
			"mod_time_unix_nano": 0,
			"sha256":             strings.Repeat("a", 64),
		},
		"chunks": []map[string]any{{
			"chunk_id":           0,
			"compressed_offset":  0,
			"compressed_size":    buf.Len(),
			"uncompressed_start": 0,
			"uncompressed_end":   len("https://site-d.example/l:u4:p4\n"),
		}},
	}
	scRaw, err := json.Marshal(dummy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scPath, scRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, code = runSFUConfigE2E(t, bin, workdir, "", shared, "-shared-zst", "-od", "lib")
	if code != 4 {
		t.Fatalf("sha-mismatched .sfsidx.json must refuse as nothing-usable (exit 4), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "sidecar mismatch") || !strings.Contains(out, "sfsidx.json") {
		t.Fatalf("refusal must name the search sidecar:\n%s", out)
	}
	if !strings.Contains(out, "sha256") {
		t.Fatalf("refusal must name the mismatched field:\n%s", out)
	}
	snapshotEqual(t, libSnap, snapshotLibrary(t, libDir))
}

// the nesting guard: with the feature on, a .zst-output directory inside the
// scanned input tree is a usage refusal (RR-6.6 class resurrected).
func TestSharedZstE2ENestingGuard(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	buildLocalLibrary(t, bin, workdir)

	out, code := runSFUConfigE2E(t, bin, workdir, "", "in", "-shared-zst", "-od", "lib")
	// lib sits OUTSIDE the input dir → must ingest normally
	if code != 0 {
		t.Fatalf("disjoint input/library must run clean (exit %d):\n%s", code, out)
	}
	// library INSIDE the scanned input tree → refusal (the library's own
	// archives would be rediscovered as candidates every run)
	out, code = runSFUConfigE2E(t, bin, workdir, "", ".", "-shared-zst", "-od", "lib")
	if code != 2 {
		t.Fatalf("library nested inside the input tree must be refused as usage (exit 2), got %d:\n%s", code, out)
	}
	if !strings.Contains(out, "-shared-zst cannot nest") {
		t.Fatalf("refusal must name the nesting guard:\n%s", out)
	}
}

// -del stays .txt-scoped: an ingested shared .zst survives a successful
// -del run.
func TestSharedZstE2EDelNeverDeletesZst(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	in := filepath.Join(workdir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "Passwords.txt"), []byte("https://site-a.example/l:u1:p1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	zstPath := filepath.Join(in, "friend_library.zst")
	writeZstStoredE2E(t, zstPath, []string{"https://site-b.example/l:u2:p2"})

	out, code := runSFUConfigE2E(t, bin, workdir, "", in, "-shared-zst", "-del", "-od", "lib")
	if code != 0 {
		t.Fatalf("-del shared run failed (exit %d):\n%s", code, out)
	}
	if _, err := os.Stat(zstPath); err != nil {
		t.Fatal("the shared .zst must survive a successful -del run")
	}
	if _, err := os.Stat(filepath.Join(in, "Passwords.txt")); !os.IsNotExist(err) {
		t.Fatal("the .txt input must still be deleted by -del")
	}
}

// -del under history ON: the candidate set excludes the shared .zst too
// (the eligibleDeleteCandidates wrap), and the .txt member still deletes.
func TestSharedZstE2EDelHistoryOnKeepsZst(t *testing.T) {
	bin := buildSFUE2E(t)
	workdir := t.TempDir()
	in := filepath.Join(workdir, "in")
	if err := os.MkdirAll(in, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in, "Passwords.txt"), []byte("https://site-a.example/l:u1:p1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	zstPath := filepath.Join(in, "friend_library.zst")
	writeZstStoredE2E(t, zstPath, []string{"https://site-b.example/l:u2:p2"})

	cfg := "[history]\nenabled = true\n"
	out, code := runSFUConfigE2E(t, bin, workdir, cfg, in, "-shared-zst", "-del", "-history-path", "hist/", "-od", "lib")
	if code != 0 {
		t.Fatalf("-del history-on shared run failed (exit %d):\n%s", code, out)
	}
	if _, err := os.Stat(zstPath); err != nil {
		t.Fatal("the shared .zst must survive a successful -del run with history on")
	}
	if _, err := os.Stat(filepath.Join(in, "Passwords.txt")); !os.IsNotExist(err) {
		t.Fatal("the .txt input must still be deleted by -del (history-on arm)")
	}
}

// the one-shot truncated refusal's MONITOR arm (the G4 gate only pinned the
// exit; final-reviewer truncation finding). Two torn shapes:
//   - a torn VALID archive decodes K complete stored lines before dying —
//     read ticks AND accepted ticks (K/K), so the park predicate
//     (read>0, accepted==0) never fires and the batch retried even at base;
//   - a torn archive whose decoded prefix is all-rejected (a mixed share,
//     or junk-prefix foreign data) ticks K/0 — at base the fold carried
//     those counters and the batch PARKED with the misleading
//     "not ULP format (0/K lines parsed)" row, recording rejected-seen so
//     the completed re-download never ran again. The fold zeroes the
//     never-fully-read classes' counters, so the torn share keeps the
//     legacy retry (FAILED "no lines" rows repeat every poll), and the
//     completed re-download — a new identity (size+sha) at the same path —
//     ingests on a later poll.
func TestSharedZstE2ETruncatedMonitorRetries(t *testing.T) {
	dir := t.TempDir()
	watch := filepath.Join(dir, "watch")
	if err := os.MkdirAll(watch, 0o755); err != nil {
		t.Fatal(err)
	}
	// shared-mixed archive: 300 junk combolist lines (the strict grammar
	// rejects every one), then 50 valid stored records. Per-line flush =
	// per-line blocks, so a 1/3 cut yields ~120 complete junk lines
	// (K>0, accepted==0) before the torn read. The completed re-download
	// is the full archive: the foreign gate passes (50 parseable
	// records) and it ingests.
	var buf bytes.Buffer
	w, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		fmt.Fprintf(w, "user%d@example.com:pw%d\n", i, i)
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 50; i++ {
		fmt.Fprintf(w, "https://site-%d.example/l:u%d:p%d\n", i, i, i)
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	full := buf.Bytes()
	torn := filepath.Join(watch, "torn.zst")
	if err := os.WriteFile(torn, full[:len(full)/3], 0o600); err != nil {
		t.Fatal(err)
	}

	p := startMonitorSession(t, dir, watch, "-monitor", "1s", "-shared-zst", "-od", "lib")
	p.waitStderr(t, "FAILED", 20*time.Second)
	// hold past a second poll: the retry class re-runs the torn share
	// (FAILED rows repeat per poll); the park class renders exactly one row
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(p.stderr.String(), "FAILED") >= 2 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	out := p.stderr.String()
	if strings.Contains(out, "not ULP format") {
		t.Fatalf("torn share must NOT park (phantom counters fold to 0/K):\n%s", out)
	}
	if got := strings.Count(out, "FAILED"); got < 2 {
		t.Fatalf("torn share must keep the retry class (>=2 FAILED rows), got %d:\n%s", got, out)
	}
	if _, err := os.Stat(torn); err != nil {
		t.Fatalf("the torn share must be kept across retries: %v", err)
	}

	// the completed re-download at the same path: new identity, ingests
	if err := os.WriteFile(torn, full, 0o600); err != nil {
		t.Fatal(err)
	}
	libArchives := 0
	deadline = time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if n := zstArchiveCount(t, filepath.Join(dir, "lib")); n > 0 {
			libArchives = n
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if libArchives != 1 {
		t.Fatalf("completed re-download must ingest (1 published archive), got %d:\n%s", libArchives, p.stderr.String())
	}
	if got := strings.Count(p.stderr.String(), "not ULP format"); got != 0 {
		t.Fatalf("the ingest must render no park-class row, got %d:\n%s", got, p.stderr.String())
	}
	recs := readZstStoredE2E(t, newestZstArchive(t, filepath.Join(dir, "lib")))
	if len(recs) != 50 {
		t.Fatalf("the re-download's 50 records must all ingest, got %d", len(recs))
	}
	if code := p.interrupt(t); code != 130 {
		t.Fatalf("exit = %d, want 130\nstderr:\n%s", code, p.stderr.String())
	}
}

func copyFile(t *testing.T, src, dst string) error {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, raw, 0o600)
}
