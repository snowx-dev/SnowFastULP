package sflog

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"archive/zip"

	zipenc "github.com/yeka/zip"
)

func collectCredLines(t *testing.T, path string, passwords []string) []string {
	t.Helper()
	var got []string
	ec := extractCtx{
		passwords: passwords,
		display:   path,
		tempDir:   t.TempDir(),
		emit: func(c Credential) {
			got = append(got, fmt.Sprintf("%s\t%s\t%s", c.URL, c.Username, c.Password))
		},
		onIssue: func(string, IssueKind, error) {},
	}
	if _, err := readArchiveCredentials(context.Background(), path, ec, 1<<20); err != nil {
		t.Fatalf("readArchiveCredentials(%s): %v", path, err)
	}
	sort.Strings(got)
	return got
}

func TestCredLines_ByteIdentical_WithReadAhead(t *testing.T) {
	body := "URL: https://ahead.example.com/login\nUSER: alice\nPASS: s3cret\n"
	dir := t.TempDir()

	zipPath := filepath.Join(dir, "plain.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("Passwords.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zf.Close(); err != nil {
		t.Fatal(err)
	}

	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	mustWrite(t, dir, "Passwords.txt", body)
	plain7z := filepath.Join(dir, "plain.7z")
	cmd := exec.Command(bin, "a", "-t7z", "-mx=9", "-bd", plain7z, "Passwords.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z plain: %v\n%s", err, out)
	}
	enc7z := filepath.Join(dir, "enc.7z")
	cmd = exec.Command(bin, "a", "-t7z", "-mx=9", "-pPW", "-mhe=off", "-bd", enc7z, "Passwords.txt")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("7z enc: %v\n%s", err, out)
	}

	aesZip := filepath.Join(dir, "aes.zip")
	writeEncryptedTestZipMethod(t, aesZip, "PW", "Passwords.txt", body, zipenc.AES256Encryption)

	cases := []struct {
		path string
		pws  []string
	}{
		{zipPath, []string{""}},
		{aesZip, []string{"PW"}},
		{plain7z, []string{""}},
		{enc7z, []string{"PW"}},
	}
	defer func() { readAheadDisabledForTest = false }()
	for _, c := range cases {
		readAheadDisabledForTest = true
		off := collectCredLines(t, c.path, c.pws)
		readAheadDisabledForTest = false
		on := collectCredLines(t, c.path, c.pws)
		if strings.Join(off, "\n") != strings.Join(on, "\n") {
			t.Fatalf("%s: ahead on/off mismatch\noff=%q\non=%q", c.path, off, on)
		}
		if len(on) != 1 {
			t.Fatalf("%s: got %d creds, want 1", c.path, len(on))
		}
	}
}

func TestEarlyParseExit_JoinsProducer(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), aheadChunkSize*8)
	base := runtime.NumGoroutine()
	ar, stop := readAhead(bytes.NewReader(payload))
	buf := make([]byte, 64)
	if _, err := ar.Read(buf); err != nil {
		t.Fatal(err)
	}
	// Early consumer exit: join before the underlying reader is touched again.
	done := make(chan struct{})
	go func() {
		stop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stop() hung joining the producer")
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > base+2 && time.Now().Before(deadline) {
		runtime.Gosched()
		time.Sleep(10 * time.Millisecond)
	}
	if g := runtime.NumGoroutine(); g > base+5 {
		t.Fatalf("goroutines leaked: now=%d base=%d", g, base)
	}

	// Subsequent member Open succeeds after an early stop on a prior stream.
	dir := t.TempDir()
	path := filepath.Join(dir, "two.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for i, body := range []string{
		"URL: https://a.example/\nUSER: a\nPASS: 1\n",
		"URL: https://b.example/\nUSER: b\nPASS: 2\n",
	} {
		w, err := zw.Create(fmt.Sprintf("m%d/Passwords.txt", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	lines := collectCredLines(t, path, []string{""})
	if len(lines) != 2 {
		t.Fatalf("two-member zip got %d creds: %q", len(lines), lines)
	}
}

// errAfterN returns good bytes then a sticky decode error (A1 final-Read shape).
type errAfterN struct {
	n   int
	err error
}

func (e *errAfterN) Read(p []byte) (int, error) {
	if e.n <= 0 {
		return 0, e.err
	}
	n := e.n
	if n > len(p) {
		n = len(p)
	}
	for i := 0; i < n; i++ {
		p[i] = 'A'
	}
	e.n -= n
	if e.n == 0 {
		return n, e.err
	}
	return n, nil
}

func TestTrailingDecodeError_NoSilentPartial(t *testing.T) {
	t.Run("ahead_reader", func(t *testing.T) {
		decErr := errors.New("hmac: authentication failed")
		ar, stop := readAhead(&errAfterN{n: 100, err: decErr})
		defer stop()
		var got int
		var gotErr error
		var firstErrN = -1
		buf := make([]byte, 32)
		for {
			n, err := ar.Read(buf)
			got += n
			if err != nil {
				gotErr = err
				firstErrN = n
				break
			}
		}
		if !errors.Is(gotErr, decErr) {
			t.Fatalf("err = %v, want %v", gotErr, decErr)
		}
		// Design contract #4: the terminal chunk must return (n>0, err) on the
		// SAME Read, so a stream parser cannot treat a clean Read as success
		// while a queued HMAC/decode error is still pending.
		if firstErrN == 0 {
			t.Fatal("terminal error arrived on a later (0, err) Read; want (n>0, err) on the same Read")
		}
		if got == 0 {
			t.Fatal("expected some good prefix bytes before trailing error")
		}
	})

	t.Run("tampered_aes_zip", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "tamper.zip")
		writeEncryptedTestZipMethod(t, path, "PW", "Passwords.txt",
			"URL: https://tamper.example/\nUSER: u\nPASS: p\n"+strings.Repeat("URL: https://x/\nUSER: u\nPASS: p\n", 200),
			zipenc.AES256Encryption)
		corruptAESMemberBodyAfterPVV(t, path, "Passwords.txt")

		var got []Credential
		var issues []pendingIssue
		ec := extractCtx{
			passwords: []string{"PW"},
			display:   path,
			tempDir:   t.TempDir(),
			emit:      func(c Credential) { got = append(got, c) },
			onIssue:   func(p string, k IssueKind, e error) { issues = append(issues, pendingIssue{p, k, e}) },
		}
		_, err := readArchiveCredentials(context.Background(), path, ec, 1<<20)
		if err == nil && len(issues) == 0 {
			t.Fatal("tampered AES zip succeeded with no issues")
		}
		if len(got) != 0 {
			t.Fatalf("emitted %d creds on tampered AES; want 0 (no silent partial)", len(got))
		}
	})
}

func TestEmptyMember_Completes(t *testing.T) {
	ar, stop := readAhead(bytes.NewReader(nil))
	defer stop()
	n, err := ar.Read(make([]byte, 8))
	if n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("Read = (%d, %v), want (0, EOF)", n, err)
	}
	stop() // idempotent join

	dir := t.TempDir()
	path := filepath.Join(dir, "empty.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("Passwords.txt")
	if err != nil {
		t.Fatal(err)
	}
	_ = w
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var got []Credential
	ec := extractCtx{
		display: path,
		tempDir: t.TempDir(),
		emit:    func(c Credential) { got = append(got, c) },
		onIssue: func(string, IssueKind, error) {},
	}
	if _, err := readArchiveCredentials(context.Background(), path, ec, 1<<20); err != nil {
		t.Fatalf("empty member archive: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("got %d creds from empty member", len(got))
	}
}

func TestCRCStillChecked_WithAhead(t *testing.T) {
	bin := first7z()
	if bin == "" {
		t.Skip("no 7z packer found")
	}
	dir := t.TempDir()
	mustWrite(t, dir, "Passwords.txt",
		"URL: https://crc.example.com/login\nUSER: analyst\nPASS: secret\n")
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
	packedBase := 24 + int(binary.LittleEndian.Uint32(data[12:16]))
	if packedBase >= len(data) {
		t.Fatalf("packed offset %d beyond %d", packedBase, len(data))
	}
	data[packedBase] ^= 0xFF
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	var emitted int
	ec := extractCtx{
		passwords: []string{""},
		display:   path,
		tempDir:   t.TempDir(),
		emit:      func(Credential) { emitted++ },
		onIssue:   func(string, IssueKind, error) {},
	}
	_, err = readArchiveCredentials(context.Background(), path, ec, 1<<20)
	if !errors.Is(err, errSevenZipMemberCRC) {
		t.Fatalf("err = %v, want errSevenZipMemberCRC", err)
	}
	if emitted != 0 {
		t.Fatalf("emitted %d on CRC mismatch", emitted)
	}
}
