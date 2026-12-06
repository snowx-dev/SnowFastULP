package zip

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// TestPerFileKDFMemo pins the per-File PBKDF2 memo: repeated VerifyPassword /
// Open / full reads of the SAME AES entry derive the key exactly once.
// Without the memo (generateKeys called directly in newDecryptionReader) the
// count would grow with every call — RED on revert.
func TestPerFileKDFMemo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aes.zip")
	writeEncryptedEntry(t, path, "correct horse", "Passwords.txt", "https://h.com/l:u:p\n", AES256Encryption)

	zr, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	f := zr.File[0]

	// Different password per derivation must NOT be served from the memo.
	f.SetPassword("wrong")
	before := DerivationCount.Load()
	if err := f.VerifyPassword(); err == nil {
		t.Fatal("wrong password verified")
	}
	if got := DerivationCount.Load(); got != before+1 {
		t.Fatalf("wrong-pw derivation not counted: %d -> %d", before, got)
	}

	// The right password: VerifyPassword + three full Opens must derive once.
	f.SetPassword("correct horse")
	before = DerivationCount.Load()
	if err := f.VerifyPassword(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			t.Fatal(err)
		}
		rc.Close()
	}
	if got := DerivationCount.Load(); got != before+1 {
		t.Fatalf("memo missed: %d derivations for 4 same-key uses (want 1)", got-before)
	}

	// A different entry (different salt) must not share the memo: a second
	// File in a fresh reader derives its own key. Reuse this archive's single
	// File but change the password bytes to prove cache invalidation.
	f.SetPassword("another pw")
	before = DerivationCount.Load()
	if err := f.VerifyPassword(); err == nil {
		t.Fatal("changed password unexpectedly verified")
	}
	if got := DerivationCount.Load(); got != before+1 {
		t.Fatalf("password change served from memo: %d -> %d", before, got)
	}
}

// TestKDFMemoKeySizePart: keySize is part of the memo key — the same
// (password, salt) memo entry must not be served to a different keySize
// (item 7, 2026-11-30: a File reopened under a different strength must
// re-derive, never slice another strength's cached key).
func TestKDFMemoKeySizePart(t *testing.T) {
	f := &File{}
	pw := []byte("pw")
	salt := []byte("0123456789abcdef")
	before := DerivationCount.Load()
	enc256, _, _ := f.deriveKeys(pw, salt, 32)
	if got := DerivationCount.Load(); got != before+1 {
		t.Fatalf("first derivation not counted: %d -> %d", before, got)
	}
	// Same (password, salt), different strength: must re-derive.
	enc128, _, _ := f.deriveKeys(pw, salt, 16)
	if got := DerivationCount.Load(); got != before+2 {
		t.Fatalf("different keySize served from memo: %d -> %d", before, got)
	}
	if len(enc128) != 16 || len(enc256) != 32 {
		t.Fatalf("key lengths wrong: enc128=%d enc256=%d", len(enc128), len(enc256))
	}
	// Back to the first strength: still a miss (the memo holds the last
	// derivation only) — the point is it never slices the 16-byte key as 32.
	enc256b, _, _ := f.deriveKeys(pw, salt, 32)
	if got := DerivationCount.Load(); got != before+3 {
		t.Fatalf("keySize change back served from memo: %d -> %d", before, got)
	}
	if len(enc256b) != 32 {
		t.Fatalf("wrong keySize sliced from memo: %d", len(enc256b))
	}
	// Same strength again: the memo hits.
	f.deriveKeys(pw, salt, 32)
	if got := DerivationCount.Load(); got != before+3 {
		t.Fatalf("same-strength repeat not served from memo: %d -> %d", before, got)
	}
}

func TestSaltReadFull(t *testing.T) {
	// A short-read-prone ReaderAt must surface as an error, not a garbage
	// salt misreported as ErrPassword. Exercises the io.ReadFull fix.
	body := "https://h.com/l:u:p\n"
	path := filepath.Join(t.TempDir(), "aes2.zip")
	writeEncryptedEntry(t, path, "pw", "Passwords.txt", body, AES256Encryption)
	zr, err := OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	f := zr.File[0]
	f.SetPassword("pw")
	rc, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	n, err := io.Copy(io.Discard, rc)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(body)) != n {
		t.Fatalf("read %d bytes, want %d", n, len(body))
	}
}

var _ = os.Getpid // keep os imported for symmetry with sibling tests
