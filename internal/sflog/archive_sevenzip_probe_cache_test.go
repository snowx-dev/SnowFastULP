package sflog

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/bodgit/sevenzip"
)

// TestSevenZipStructuralProbeDigestCached pins that the structural-CRC probe
// decodes each member once per archive open across the password sweep (wrong
// candidates share the probe password's digest).
func TestSevenZipStructuralProbeDigestCached(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	// Copy-mode AES, first member under the validation cap so validation +
	// sweep both hit sevenZipCRCIsStructural on a CRC mismatch.
	mustWrite(t, dir, "Passwords.txt",
		"URL: https://probe-cache.example/login\nUSER: a\nPASS: b\n")
	cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-pWrongPW", "-mhe=off", "-bd", "enc.7z", "Passwords.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z create: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "enc.7z")

	var calls atomic.Int64
	sevenZipDigestHook = func(int) { calls.Add(1) }
	defer func() { sevenZipDigestHook = nil }()

	ec := extractCtx{
		passwords: []string{"nope1", "nope2"},
		display:   path,
		tempDir:   t.TempDir(),
		emit:      func(Credential) {},
		onIssue:   func(string, IssueKind, error) {},
	}
	_, _ = readSevenZipCredentials(context.Background(), path, ec, 1<<20)

	if got := calls.Load(); got != 1 {
		t.Fatalf("sevenZipMemberDigest calls = %d across 2 wrong candidates; want 1 (cached probe digest)", got)
	}
}

// TestSevenZipProbeCacheFailureNotCached pins that a failing probe decode is
// never memoized: the next candidate must be allowed to re-enter
// sevenZipMemberDigest, or a transient failure would be treated as
// password-bound forever.
func TestSevenZipProbeCacheFailureNotCached(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	mustWrite(t, dir, "Passwords.txt",
		"URL: https://probe-fail.example/login\nUSER: a\nPASS: b\n")
	cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-bd", "plain.7z", "Passwords.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z create: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "plain.7z")
	realOpen := func(pw string) (*sevenzip.Reader, func() error, error) {
		rc, err := sevenzip.OpenReaderWithPassword(path, pw)
		if err != nil {
			return nil, nil, err
		}
		return &rc.Reader, rc.Close, nil
	}
	ctx := context.Background()
	d0, err := sevenZipMemberDigest(ctx, realOpen, sevenZipCRCProbePassword, 0)
	if err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int64
	sevenZipDigestHook = func(int) { calls.Add(1) }
	defer func() { sevenZipDigestHook = nil }()

	var attempts atomic.Int64
	open := func(pw string) (*sevenzip.Reader, func() error, error) {
		if attempts.Add(1) == 1 {
			return nil, nil, errors.New("probe open: transient failure")
		}
		return realOpen(pw)
	}
	cache := newProbeDigestCache()
	if sevenZipCRCIsStructural(ctx, open, 0, 0xdeadbeef, cache) {
		t.Fatal("failing probe reported structural")
	}
	if _, ok := cache.get(0); ok {
		t.Fatal("failed probe digest was cached; later candidates could never re-probe")
	}
	if !sevenZipCRCIsStructural(ctx, open, 0, d0, cache) {
		t.Fatal("second probe must re-run after the failed one and succeed")
	}
	if got, _ := cache.get(0); got != d0 {
		t.Fatalf("cache[0] = %#x, want %#x", got, d0)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("digest calls = %d, want 2 (failure retry + success)", got)
	}
}

// TestSevenZipProbeCacheDistinctMembers pins that digests are keyed by member
// index — different members must not share a cached value.
func TestSevenZipProbeCacheDistinctMembers(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	mustWrite(t, dir, "a.txt", "member-a-payload-aaaaaaaa")
	mustWrite(t, dir, "b.txt", "member-b-payload-bbbbbbbb")
	cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-bd", "plain.7z", "a.txt", "b.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z create: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "plain.7z")

	open := func(pw string) (*sevenzip.Reader, func() error, error) {
		rc, err := sevenzip.OpenReaderWithPassword(path, pw)
		if err != nil {
			return nil, nil, err
		}
		return &rc.Reader, rc.Close, nil
	}
	ctx := context.Background()
	d0, err := sevenZipMemberDigest(ctx, open, sevenZipCRCProbePassword, 0)
	if err != nil {
		t.Fatal(err)
	}
	d1, err := sevenZipMemberDigest(ctx, open, sevenZipCRCProbePassword, 1)
	if err != nil {
		t.Fatal(err)
	}
	if d0 == d1 {
		t.Fatalf("members 0 and 1 produced identical digests %#x; fixture collision", d0)
	}

	cache := newProbeDigestCache()
	var calls atomic.Int64
	sevenZipDigestHook = func(int) { calls.Add(1) }
	defer func() { sevenZipDigestHook = nil }()

	if !sevenZipCRCIsStructural(ctx, open, 0, d0, cache) {
		t.Fatal("member 0 digest should match itself")
	}
	if !sevenZipCRCIsStructural(ctx, open, 1, d1, cache) {
		t.Fatal("member 1 digest should match itself")
	}
	if g0, _ := cache.get(0); g0 != d0 {
		t.Fatalf("cache[0] = %#x, want %#x", g0, d0)
	}
	if g1, _ := cache.get(1); g1 != d1 {
		t.Fatalf("cache[1] = %#x, want %#x", g1, d1)
	}
	if sevenZipCRCIsStructural(ctx, open, 0, d1, cache) {
		t.Fatal("member 0 cache must not false-hit as member 1's digest")
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("digest calls = %d, want 2 (one miss per member; third compare was a hit)", got)
	}
}
