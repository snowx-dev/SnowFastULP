package ulpengine

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/snowx-dev/SnowFastULP/internal/index"
	"github.com/snowx-dev/SnowFastULP/internal/searchidx"
)

// shared .zst ingest unit pins: candidate collector arms, the trusted
// stored-line parser choice, and the ride-along sidecar verification.

// writes a shared .zst: zstd of newline-terminated stored lines
func writeZstStored(t *testing.T, path string, lines []string) {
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

// U1 (regression, must pass at base AND tip): the plain collector stays
// .txt-only beside a .zst — .zst is invisible while the feature is off.
func TestCollectInputsOffIgnoresZst(t *testing.T) {
	dir := t.TempDir()
	txt := filepath.Join(dir, "Passwords.txt")
	if err := os.WriteFile(txt, []byte("https://site-a.example/l:u:p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeZstStored(t, filepath.Join(dir, "shared.zst"), []string{"https://site-a.example/l:u:p"})
	files, err := CollectInputs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0] != txt {
		t.Fatalf("OFF walk must return only the .txt, got %v", files)
	}
	// U1b: a .zst file arg is still rejected with the exact string
	_, err = CollectInputs(filepath.Join(dir, "shared.zst"))
	if err == nil || !strings.Contains(err.Error(), "input file must end in .txt") {
		t.Fatalf("OFF file arg must keep the .txt-only error, got %v", err)
	}
}

// U2: the enabled collector admits .zst entries beside .txt, keeps the sort
// order, and accepts a .zst file arg directly.
func TestCollectInputsExAdmitsZst(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Passwords.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeZstStored(t, filepath.Join(dir, "a.zst"), []string{"x"})
	writeZstStored(t, filepath.Join(dir, "b.zst"), []string{"x"})
	files, err := CollectInputsEx(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 {
		t.Fatalf("ON walk must return txt + both zst, got %v", files)
	}
	if !strings.HasSuffix(files[0], "Passwords.txt") || !strings.HasSuffix(files[1], "a.zst") || !strings.HasSuffix(files[2], "b.zst") {
		t.Fatalf("ON walk sort order drifted: %v", files)
	}
	one, err := CollectInputsEx(filepath.Join(dir, "a.zst"), true)
	if err != nil || len(one) != 1 {
		t.Fatalf("ON file arg must accept the .zst, got %v err %v", one, err)
	}
	// empty tree keeps the exact nothing-discovered string (string-matched
	// by cmd/sfu at both call sites)
	empty := t.TempDir()
	_, err = CollectInputsEx(empty, true)
	if err == nil || !strings.Contains(err.Error(), "no .txt files found under: ") {
		t.Fatalf("ON empty tree must keep the nothing-discovered string, got %v", err)
	}
}

// U5: quarantine containers stay invisible even with the feature enabled.
func TestCollectInputsExSkipsQuarantine(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Passwords.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	qdir := filepath.Join(dir, ".snowfast-quarantine-0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(qdir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeZstStored(t, filepath.Join(qdir, "trapped.zst"), []string{"x"})
	files, err := CollectInputsEx(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.Contains(f, "quarantine") {
			t.Fatalf("quarantined .zst must stay invisible, got %v", files)
		}
	}
}

// U4: VerifySharedSidecars — absence is normal, real sidecars built from the
// archive pass, and a cross-paired or unreadable sidecar refuses naming it.
func TestVerifySharedSidecars(t *testing.T) {
	dir := t.TempDir()
	archA := filepath.Join(dir, "sfu_20260101_aaaa.txt.zst")
	writeZstStored(t, archA, []string{"https://site-a.example/l:u:p"})
	archB := filepath.Join(dir, "sfu_20260101_bbbb.txt.zst")
	// same size, different bytes → sha mismatch arm without a size signal
	writeZstStored(t, archB, []string{"https://site-a.example/l:u:q"})

	// absent sidecars: normal
	if err := VerifySharedSidecars(archA); err != nil {
		t.Fatalf("absent sidecars must pass: %v", err)
	}

	// real .idx built from A verifies; renamed onto B's name (cross-paired
	// share) it refuses naming the sidecar
	w, err := newSidecarWriter(archA)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteHash(42); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := VerifySharedSidecars(archA); err != nil {
		t.Fatalf("matching .idx must pass: %v", err)
	}
	idxA := filepath.Join(dir, idxSubdirName, "sfu_20260101_aaaa.txt.zst.idx")
	idxB := filepath.Join(dir, idxSubdirName, "sfu_20260101_bbbb.txt.zst.idx")
	if err := os.Rename(idxA, idxB); err != nil {
		t.Fatal(err)
	}
	err = VerifySharedSidecars(archB)
	if err == nil || !strings.Contains(err.Error(), "sidecar mismatch") || !strings.Contains(err.Error(), "sfu_20260101_bbbb.txt.zst.idx") {
		t.Fatalf("cross-paired .idx must refuse naming the sidecar, got %v", err)
	}
	if err := os.Rename(idxB, idxA); err != nil {
		t.Fatal(err)
	}

	// truncated .idx: unreadable → refusal
	idxPath := filepath.Join(dir, idxSubdirName, "sfu_20260101_aaaa.txt.zst.idx")
	raw, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(idxPath, raw[:10], 0o600); err != nil {
		t.Fatal(err)
	}
	err = VerifySharedSidecars(archA)
	if err == nil || !strings.Contains(err.Error(), "sidecar mismatch") {
		t.Fatalf("truncated .idx must refuse, got %v", err)
	}
	// restore the valid .idx for the search-sidecar arm
	if err := os.WriteFile(idxPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	// real .sfsidx.json built from B, renamed onto A's name → sha refusal
	if _, err := index.Build(context.Background(), archB, nil, nil); err != nil {
		t.Fatal(err)
	}
	scB := filepath.Join(dir, searchidx.SubdirName, "sfu_20260101_bbbb.txt.zst.sfsidx.json")
	scA := filepath.Join(dir, searchidx.SubdirName, "sfu_20260101_aaaa.txt.zst.sfsidx.json")
	bRaw, err := os.ReadFile(scB)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scA, bRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	err = VerifySharedSidecars(archA)
	if err == nil || !strings.Contains(err.Error(), "sidecar mismatch") || !strings.Contains(err.Error(), "sfsidx.json") {
		t.Fatalf("cross-paired .sfsidx.json must refuse naming the sidecar, got %v", err)
	}
	// its own sidecar passes
	if err := os.Remove(scA); err != nil {
		t.Fatal(err)
	}
	if err := VerifySharedSidecars(archB); err != nil {
		t.Fatalf("B with its own sidecars must pass: %v", err)
	}
}

// a legacy v2/v3-style .idx (wrong format version, no archive binding) is
// skipped as unverifiable derived data, never a mismatch.
func TestVerifySharedSidecarsLegacyIdxSkipped(t *testing.T) {
	dir := t.TempDir()
	arch := filepath.Join(dir, "sfu_20260101_cccc.txt.zst")
	writeZstStored(t, arch, []string{"https://site-a.example/l:u:p"})
	if err := ensureIdxSubdir(dir); err != nil {
		t.Fatal(err)
	}
	legacy := make([]byte, sidecarHeaderBytes)
	copy(legacy[0:4], sidecarMagic)
	// formatVersion 2 in the u16 at [4:6] → errSidecarStale class
	legacy[4] = 2
	sc := filepath.Join(dir, idxSubdirName, "sfu_20260101_cccc.txt.zst.idx")
	if err := os.WriteFile(sc, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifySharedSidecars(arch); err != nil {
		t.Fatalf("legacy .idx must be skipped, not refused: %v", err)
	}
}

// the trusted stored parser round-trips what FormatRecord writes (scheme
// stripped), including the shapes the strict scanner would drop (spaces, $,
// unicode in logins).
func TestStoredLineParserRoundTrip(t *testing.T) {
	p := storedLineParser{}
	line := "site-a.example/l:sp ace$:p@ss w:rd"
	host, _, login, password, ok := p.Parse(line)
	if !ok {
		t.Fatalf("stored parser must accept a FormatRecord line: %q", line)
	}
	t.Logf("probe: host=%q login=%q password=%q", host, login, password)
	if login == "" || password == "" || login == password {
		t.Fatalf("round-trip lost the record fields: host=%q login=%q pw=%q", host, login, password)
	}
	// a foreign junk line stays rejected
	if _, _, _, _, ok := p.Parse("gibberish with no structure"); ok {
		t.Fatal("stored parser must reject non-record lines")
	}
}

// the refusal-class split the monitor park fold relies on (the final
// reviewer's truncation finding): ONLY the foreign zero-parse gate decides
// after a completed decode — its counters are deterministic and the park is
// correct. The corrupt-reader and mid-stream truncated-read classes left
// the archive unread-in-full: ZstRefusalDecoded is false, so cmd/sfu zeroes
// the folded counters and a torn share stays in the monitor retry class.
func TestZstRefusalDecodedClass(t *testing.T) {
	torn := zstReadError("torn.zst", io.ErrUnexpectedEOF)
	if ZstRefusalDecoded(torn) {
		t.Fatalf("truncated-read refusal must NOT classify as decoded: %v", torn)
	}
	if !IsZstRefusal(torn) || !strings.Contains(torn.Error(), "corrupt archive: read:") {
		t.Fatalf("truncated-read refusal must keep its class and message, got %v", torn)
	}
	reader := &zstRefusal{msg: "x.zst: corrupt archive: zstd reader: boom"}
	if ZstRefusalDecoded(reader) {
		t.Fatal("corrupt-reader refusal must NOT classify as decoded")
	}
	// foreign zero-parse gate: the decode COMPLETED
	if !ZstRefusalDecoded(&zstRefusal{msg: "foreign.zst: not a SnowFast ingest archive", decoded: true}) {
		t.Fatal("foreign-gate refusal must classify as decoded (counters kept, park correct)")
	}
	// non-refusal errors are neither
	if ZstRefusalDecoded(io.EOF) || IsZstRefusal(io.EOF) {
		t.Fatal("plain errors must not classify as zst refusals")
	}
}
