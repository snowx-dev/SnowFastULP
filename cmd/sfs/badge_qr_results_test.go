package main

// Round 10 (2026-11-26) pins: the sfs badge QR payload is the run's RESULT
// LINES as written this run (supersedes basenames-only for sfs; sfu/sfl keep
// basenames) — verified end to end through the real binary in stream mode,
// -stats mode (ordered, file-only output), and the >8-line cap case.

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/index"
)

// resultRingCap pins the capture ring: the first badgeQRLineCap lines in
// write order plus the total written count (the "+N more" source).
func TestResultRingCap(t *testing.T) {
	r := &resultRing{}
	for i := 0; i < 12; i++ {
		r.add(fmt.Sprintf("l%02d", i))
	}
	if r.total != 12 || len(r.lines) != badgeQRLineCap {
		t.Fatalf("ring = %d lines / total %d, want %d/%d", len(r.lines), r.total, badgeQRLineCap, 12)
	}
	if r.lines[0] != "l00" || r.lines[7] != "l07" {
		t.Errorf("ring must keep the FIRST lines, got %q", r.lines)
	}
}

// decodeBadgeQR decodes the QR payload from a written badge PNG natively
// (cv2 on the full card, no crop/invert/upscale). The legacy
// cv2.QRCodeDetector runs first; when its 1x full-card detection comes back
// empty, the modern cv2.QRCodeDetectorAruco retries the SAME image (still 1x
// native, no preprocessing). Round-14 evidence at the doubled qrEdgeMargin
// (26): the legacy detector's corner refinement skews the bottom-right quad
// point on the sfs results-cap badge (342.4 vs the true 335) and decodes
// empty, while Aruco decodes the same image — the same knife-edge detector
// class round 13 handled on the JPEG arm with a q±1 retry. Skips without a
// rasterizer or a python3 with cv2.
func decodeBadgeQR(t *testing.T, pngPath string) string {
	t.Helper()
	haveRasterizer(t)
	py := "/usr/bin/python3"
	if _, err := os.Stat(py); err != nil {
		if py, err = exec.LookPath("python3"); err != nil {
			t.Skip("no python3 on PATH")
		}
	}
	if err := exec.Command(py, "-c", "import cv2").Run(); err != nil {
		t.Skip("no python3 with cv2 on this machine")
	}
	script := "import cv2,sys,base64\n" +
		"img = cv2.imread(sys.argv[1], cv2.IMREAD_GRAYSCALE)\n" +
		"native = cv2.QRCodeDetector().detectAndDecode(img)[0]\n" +
		"if not native.strip():\n" +
		"    native = cv2.QRCodeDetectorAruco().detectAndDecode(img)[0]\n" +
		"print(base64.b64encode(native.encode()).decode())\n"
	out, err := exec.Command(py, "-c", script, pngPath).Output()
	if err != nil {
		t.Fatalf("decode probe failed: %v", err)
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("probe output not base64: %v", err)
	}
	return string(b)
}

// sfsBadgeFixture builds a one-archive scan dir with hits + filler lines and
// returns the archive path.
func sfsBadgeFixture(t *testing.T, dir string, hits, filler []string) string {
	t.Helper()
	scan := filepath.Join(dir, "scan")
	if err := os.MkdirAll(scan, 0o755); err != nil {
		t.Fatal(err)
	}
	var lines []string
	lines = append(lines, hits...)
	lines = append(lines, filler...)
	arch := filepath.Join(scan, "sample.zst")
	writeZST(t, arch, []byte(strings.Join(lines, "\n")+"\n"))
	if _, err := index.Build(t.Context(), arch, nil, nil); err != nil {
		t.Fatal(err)
	}
	return scan
}

// TestBadgeQRCarriesResultsStream: a stream-mode run's badge QR decodes to
// the run's result lines EXACTLY (the matched lines as written), not the
// archive names.
func TestBadgeQRCarriesResultsStream(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("decoder probe is linux-only")
	}
	dir := t.TempDir()
	scan := sfsBadgeFixture(t, dir,
		[]string{"user1:pass@example.com", "user2:pass@example.com", "user3:pass@example.com"},
		[]string{"nothing:here:1", "nothing:here:2"})
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	png := filepath.Join(dir, "badge.png")
	_, stderr, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", png, scan, "pass@example.com")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	got := decodeBadgeQR(t, png)
	want := "user1:pass@example.com\nuser2:pass@example.com\nuser3:pass@example.com"
	if strings.TrimRight(got, "\n") != want {
		t.Errorf("QR payload:\ngot  %q\nwant %q", got, want)
	}
}

// TestBadgeQRCarriesResultsStats: -stats mode (ordered, file-only output —
// the OrderedPrinter path) captures the same result lines.
func TestBadgeQRCarriesResultsStats(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("decoder probe is linux-only")
	}
	dir := t.TempDir()
	scan := sfsBadgeFixture(t, dir,
		[]string{"user1:pass@example.com", "user2:pass@example.com"},
		[]string{"nothing:here:1"})
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	png := filepath.Join(dir, "badge.png")
	_, stderr, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-stats", "-badge", png, scan, "pass@example.com")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	got := decodeBadgeQR(t, png)
	want := "user1:pass@example.com\nuser2:pass@example.com"
	if strings.TrimRight(got, "\n") != want {
		t.Errorf("QR payload:\ngot  %q\nwant %q", got, want)
	}
}

// TestBadgeQRCarriesResultsCap: 12 hits over the ring cap — the ring holds
// the FIRST badgeQRLineCap (8) lines, so the payload is those 8 + "+4 more"
// (the marker counts every line the run wrote).
func TestBadgeQRCarriesResultsCap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("decoder probe is linux-only")
	}
	dir := t.TempDir()
	hits := make([]string, 12)
	for i := range hits {
		hits[i] = "user01:pass@example.com"
	}
	scan := sfsBadgeFixture(t, dir, hits, nil)
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	png := filepath.Join(dir, "badge.png")
	_, stderr, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", png, scan, "pass@example.com")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	got := decodeBadgeQR(t, png)
	want := strings.Repeat("user01:pass@example.com\n", 8) + "+4 more"
	if strings.TrimRight(got, "\n") != want {
		t.Errorf("QR payload:\ngot  %q\nwant %q", got, want)
	}
}

// TestBadgeQRNoHitsNoBlock: a zero-hit run writes NO QR block (no result
// lines to carry; the old archive-names payload is gone).
func TestBadgeQRNoHitsNoBlock(t *testing.T) {
	dir := t.TempDir()
	scan := sfsBadgeFixture(t, dir, nil, []string{"nothing:here:1"})
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "badge.svg")
	_, stderr, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-badge", p, scan, "pass@example.com")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	svg := string(mustReadSFS(t, p))
	if strings.Contains(svg, `fill="#f3f5f2"`) {
		t.Errorf("zero-hit badge must render no QR block:\n%s", svg)
	}
}
