package sflog

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	zipenc "github.com/yeka/zip"
)

// writeStoredAESZip writes a Store-method AES-256 zip so the ciphertext size
// tracks the plaintext (~memberSize). Deflate would shrink the buffer and
// weaken the alloc pin.
func writeStoredAESZip(t *testing.T, path, password, name string, body []byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zipenc.NewWriter(f)
	fh := &zipenc.FileHeader{Name: name, Method: zipenc.Store}
	fh.SetPassword(password)
	fh.SetEncryptionMethod(zipenc.AES256Encryption)
	w, err := zw.CreateHeader(fh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestZipAESDeferAuthStreamingAllocs pins that readZipFiles puts AES members on
// the streaming HMAC path (DeferAuth) so a full member read does not buffer the
// whole ciphertext. Buffered auth allocates ~member-size; streaming stays near
// the copy buffer.
func TestZipAESDeferAuthStreamingAllocs(t *testing.T) {
	const memberSize = 1 << 20
	body := bytes.Repeat([]byte("URL: https://alloc.example/login\nUSER: u\nPASS: p\n"), memberSize/48)
	for len(body) < memberSize {
		body = append(body, 'x')
	}
	path := filepath.Join(t.TempDir(), "aes-store.zip")
	writeStoredAESZip(t, path, "PW", "Passwords.txt", body)

	zr, err := zipenc.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()

	ec := extractCtx{
		passwords: []string{"PW"},
		tempDir:   t.TempDir(),
		display:   path,
		emit:      func(Credential) {},
		onIssue:   func(string, IssueKind, error) {},
	}
	if _, err := readZipFiles(context.Background(), zr.File, ec, int64(memberSize)); err != nil {
		t.Fatalf("readZipFiles: %v", err)
	}

	var encrypted *zipenc.File
	for _, f := range zr.File {
		if f.IsEncrypted() {
			encrypted = f
			break
		}
	}
	if encrypted == nil {
		t.Fatal("no encrypted member")
	}
	if !encrypted.DeferAuth {
		t.Fatal("readZipFiles classification must set DeferAuth on encrypted AES members")
	}

	encrypted.SetPassword("PW")
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	rc, err := encrypted.Open()
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, rc)
	rc.Close()
	if err != nil {
		t.Fatalf("member read: %v", err)
	}
	if n != int64(len(body)) {
		t.Fatalf("read %d bytes, want %d", n, len(body))
	}
	runtime.ReadMemStats(&after)
	delta := after.TotalAlloc - before.TotalAlloc
	// Buffered auth copies the whole compressed member (~1 MiB) into a
	// bytes.Buffer before the first Read returns; streaming stays near the
	// 32 KiB copy buffer. 256 KiB is a loose ceiling that still fails red.
	if delta > 256<<10 {
		t.Fatalf("member read TotalAlloc delta = %d (member %d); want ≤ 256 KiB (streaming HMAC)", delta, len(body))
	}
}

// TestZipAESTamperedCiphertextStillErrors pins that DeferAuth still surfaces
// HMAC failure (never silent garbage). Correct password + tampered ciphertext
// must yield password-not-found / zero emits — same contract as the buffered path.
func TestZipAESTamperedCiphertextStillErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aes-tamper.zip")
	body := strings.Repeat("URL: https://tamper.example/login\nUSER: u\nPASS: p\n", 200)
	writeEncryptedTestZipMethod(t, path, "PW", "Passwords.txt", body, zipenc.AES256Encryption)
	corruptAESMemberBodyAfterPVV(t, path, "Passwords.txt")

	var out bytes.Buffer
	stats, _, err := (&Engine{Workers: 1, Passwords: []string{"PW"}}).Run(context.Background(), path, &out)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Emitted != 0 || stats.PasswordNotFound != 1 {
		t.Fatalf("tampered AES: stats=%+v out=%q; want emitted=0 passwordNotFound=1", stats, out.String())
	}
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("tampered AES emitted lines: %q", out.String())
	}
}
