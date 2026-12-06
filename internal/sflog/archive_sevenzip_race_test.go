package sflog

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bodgit/sevenzip"
)

// sevenZipTestOpen is the path-based open the sweep callers wrap.
func sevenZipTestOpen(path string) func(string) (*sevenzip.Reader, func() error, error) {
	return func(pw string) (*sevenzip.Reader, func() error, error) {
		rc, err := sevenzip.OpenReaderWithPassword(path, pw)
		if err != nil {
			return nil, nil, err
		}
		return &rc.Reader, rc.Close, nil
	}
}

// sevenZipSweepDebugCtx builds an extractCtx with a captured debug sink.
func sevenZipSweepDebugCtx(path string, passwords []string, winner *runWinner, emit func(Credential), sem chan struct{}, p *Progress) (extractCtx, *[]string) {
	lines := &[]string{}
	ec := extractCtx{
		passwords: passwords,
		winner:    winner,
		display:   path,
		tempDir:   os.TempDir(),
		emit:      emit,
		onIssue:   func(string, IssueKind, error) {},
		debug:     func(f string, a ...any) { *lines = append(*lines, fmt.Sprintf(f, a...)) },
		sem:       sem,
		p:         p,
	}
	return ec, lines
}

// Wrong-key copy-mode member: the probe must reject the candidate (true, nil),
// and the correct password must be accepted.
func TestSevenZipFirstMemberProbeRejectsWrongKeyCopyMode(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	mustWrite(t, dir, "Passwords.txt",
		"URL: https://probe-class.example/login\nUSER: a\nPASS: b\n")
	cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-psecret", "-mhe=off", "-bd", "enc.7z", "Passwords.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z create: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "enc.7z")
	ec := extractCtx{display: path, debug: func(string, ...any) {}}
	probe := sevenZipFirstMemberProbe(ec, sevenZipTestOpen(path), newProbeDigestCache())
	ctx := context.Background()
	if wrong, err := probe(ctx, "not-the-password"); err != nil || !wrong {
		t.Fatalf("probe(wrong key) = (%v, %v), want (true, nil)", wrong, err)
	}
	if wrong, err := probe(ctx, "secret"); err != nil || wrong {
		t.Fatalf("probe(correct) = (%v, %v), want (false, nil)", wrong, err)
	}
}

// Corrupted PLAIN archive: the probe's CRC mismatch must recheck as structural
// and abort the race with the CRC error, not classify as a wrong key.
func TestSevenZipFirstMemberProbeAbortsOnStructuralCRC(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	mustWrite(t, dir, "Passwords.txt",
		"URL: https://probe-structural.example/login\nUSER: a\nPASS: b\n")
	cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-bd", "plain.7z", "Passwords.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z create: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "plain.7z")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Flip the first packed byte (same shape as the corrupt-sweep fixture):
	// copy-mode members decode whatever bytes they hold, so only our own
	// member-CRC verifier catches the corruption.
	packedBase := 24 + int(binary.LittleEndian.Uint32(data[12:16]))
	if packedBase >= len(data) {
		t.Fatalf("packed data offset %d beyond %d-byte archive", packedBase, len(data))
	}
	data[packedBase] ^= 0xFF
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	ec := extractCtx{display: path, debug: func(string, ...any) {}}
	probe := sevenZipFirstMemberProbe(ec, sevenZipTestOpen(path), newProbeDigestCache())
	wrong, err := probe(context.Background(), "")
	if !errors.Is(err, errSevenZipMemberCRC) {
		t.Fatalf("probe(structural CRC) = (%v, %v), want (false, member-CRC error)", wrong, err)
	}
}

// The race resolves the winner through the pool (concurrent probes sharing
// one probeDigestCache) and falls back to inline sequential probing when the
// budget is saturated.
func TestSevenZipProbeRaceResolvesUnderPool(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	mustWrite(t, dir, "Passwords.txt",
		"URL: https://probe-race.example/login\nUSER: analyst\nPASS: secret\n")
	cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-psecret", "-mhe=off", "-bd", "enc.7z", "Passwords.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z create: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "enc.7z")
	for _, tc := range []struct {
		name     string
		saturate bool
	}{
		{name: "pool"},
		{name: "saturated-inline", saturate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			emit, creds := credentialSink()
			sem := make(chan struct{}, 2)
			if tc.saturate {
				sem <- struct{}{}
				sem <- struct{}{}
				defer func() { <-sem; <-sem }()
			}
			ec := extractCtx{
				passwords: []string{"", "nope1", "nope2", "nope3", "secret"},
				display:   path,
				tempDir:   t.TempDir(),
				emit:      emit,
				onIssue:   func(string, IssueKind, error) {},
				debug:     func(string, ...any) {},
				sem:       sem,
				p:         NewProgress(),
			}
			scan, err := readArchiveCredentials(context.Background(), path, ec, 1<<20)
			if err != nil {
				t.Fatalf("readArchiveCredentials: %v", err)
			}
			if scan.files != 1 || len(*creds) != 1 || (*creds)[0].Password != "secret" {
				t.Fatalf("scan=%+v creds=%+v, want the one secret credential", scan, *creds)
			}
		})
	}
}

// Dual-era #489 regression: the sweep must resolve identically on p7zip
// 16.02-era archives (AES properties carry NO IV — immune to the old aliasing
// bug, which is why local testing missed it) and 7-Zip 23+ archives (random
// IV — the corruption target). Packs with every available packer binary.
func TestSevenZipSweepResolvesAcrossAESEras(t *testing.T) {
	packers := map[string]bool{}
	for _, name := range []string{"7z", "7za", "7zr", "7zz"} {
		if p, err := exec.LookPath(name); err == nil {
			if p2, err2 := filepath.EvalSymlinks(p); err2 == nil {
				p = p2
			}
			packers[p] = true
		}
	}
	if len(packers) == 0 {
		t.Skip("no 7z packer found")
	}
	for bin := range packers {
		t.Run(filepath.Base(bin), func(t *testing.T) {
			dir := t.TempDir()
			mustWrite(t, dir, "Passwords.txt",
				"URL: https://era.example/login\nUSER: analyst\nPASS: secret\n")
			cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-psecret", "-mhe=off", "-bd", "enc.7z", "Passwords.txt")
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Skipf("%s cannot pack AES 7z: %v\n%s", bin, err, out)
			}
			path := filepath.Join(dir, "enc.7z")
			emit, creds := credentialSink()
			ec := extractCtx{
				passwords: []string{"", "nope1", "nope2", "secret"},
				display:   path,
				tempDir:   t.TempDir(),
				emit:      emit,
				onIssue:   func(string, IssueKind, error) {},
				debug:     func(string, ...any) {},
			}
			if _, err := readArchiveCredentials(context.Background(), path, ec, 1<<20); err != nil {
				t.Fatalf("readArchiveCredentials (%s): %v", bin, err)
			}
			if len(*creds) != 1 || (*creds)[0].Password != "secret" {
				t.Fatalf("creds=%+v (%s), want the one secret credential", *creds, bin)
			}
		})
	}
}

// The sticky-winner log contract also holds under the race: the first archive
// logs the wrong first candidate, and a promoted winner's archive logs no
// rejection at all.
func TestSevenZipRaceStickyWinnerLogParity(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	mustWrite(t, dir, "Passwords.txt",
		"URL: https://sticky-race.example/login\nUSER: analyst\nPASS: secret\n")
	cmd := exec.Command(bin, "a", "-t7z", "-mx=0", "-psecret", "-mhe=off", "-bd", "enc.7z", "Passwords.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z create: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "enc.7z")
	var w runWinner

	var debug1 []string
	emit, creds1 := credentialSink()
	ec1 := extractCtx{
		passwords: []string{"wrong", "secret"},
		winner:    &w,
		display:   path,
		emit:      emit,
		onIssue:   func(string, IssueKind, error) {},
		debug:     func(f string, a ...any) { debug1 = append(debug1, fmt.Sprintf(f, a...)) },
	}
	if _, err := readArchiveCredentials(context.Background(), path, ec1, 1<<20); err != nil {
		t.Fatalf("first read: %v", err)
	}
	if got := w.get(); got != "secret" {
		t.Fatalf("winner = %q, want secret", got)
	}
	if !anyDebugLineContains(debug1, "rejected", "incorrect") {
		t.Fatalf("first archive must log the rejected candidate; debug = %v", debug1)
	}
	if len(*creds1) != 1 {
		t.Fatalf("first archive creds = %d, want 1", len(*creds1))
	}

	var debug2 []string
	emit2, creds2 := credentialSink()
	ec2 := extractCtx{
		passwords: []string{"wrong", "secret"},
		winner:    &w,
		display:   path,
		emit:      emit2,
		onIssue:   func(string, IssueKind, error) {},
		debug:     func(f string, a ...any) { debug2 = append(debug2, fmt.Sprintf(f, a...)) },
	}
	if _, err := readArchiveCredentials(context.Background(), path, ec2, 1<<20); err != nil {
		t.Fatalf("second read: %v", err)
	}
	if anyDebugLineContains(debug2, "rejected", "incorrect") {
		t.Fatalf("second archive must skip every rejected candidate; debug = %v", debug2)
	}
	if len(*creds2) != 1 {
		t.Fatalf("second archive creds = %d, want 1", len(*creds2))
	}
	if strings.Contains(strings.Join(debug2, "\n"), "racing") {
		// The winner-first sweep never reaches the race; the line would mean
		// the sticky ordering regressed.
		t.Fatalf("second archive raced despite the promoted winner; debug = %v", debug2)
	}
}
