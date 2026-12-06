package sflog

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	zipenc "github.com/yeka/zip"
)

// A wrong-password ZipCrypto member that sits outside the credential-name
// buckets (so the password probe never runs) decrypts to silent garbage and
// must classify as a password miss — retryable via the pw-file hash — never
// no-ulp.
func TestEngineZipCryptoWrongPasswordIsPasswordMiss(t *testing.T) {
	root := t.TempDir()
	archivePath := filepath.Join(root, "locked.zip")
	writeEncryptedTestZipMethod(t, archivePath, "fixture-password", "dump.dat",
		"URL: https://x.com\nUSER: u\nPASS: p\n", zipenc.StandardEncryption)

	var out bytes.Buffer
	eng := &Engine{Workers: 1, Passwords: []string{"wrong"}}
	stats, _, err := eng.Run(context.Background(), archivePath, &out)
	if err != nil {
		t.Fatal(err)
	}
	if stats.PasswordNotFound != 1 || stats.Emitted != 0 || stats.NoULP != 0 {
		t.Fatalf("stats = %+v, want exactly one password miss, zero no-ulp", stats)
	}
	if len(stats.Issues) != 1 || stats.Issues[0].Kind != IssuePasswordNotFound {
		t.Fatalf("issues = %+v, want one password-not-found issue", stats.Issues)
	}
}

// The AES twin hits the same probe bypass when no member joins a bucket:
// the wrong password never gets rejected outright, so it too must classify
// as a password miss, never no-ulp.
func TestEngineAESWrongPasswordStaysPasswordNotFound(t *testing.T) {
	root := t.TempDir()
	archivePath := filepath.Join(root, "locked.zip")
	writeEncryptedTestZipMethod(t, archivePath, "fixture-password", "dump.dat",
		"URL: https://x.com\nUSER: u\nPASS: p\n", zipenc.AES256Encryption)

	var out bytes.Buffer
	eng := &Engine{Workers: 1, Passwords: []string{"wrong"}}
	stats, results, err := eng.Run(context.Background(), archivePath, &out)
	if err != nil {
		t.Fatal(err)
	}
	if stats.PasswordNotFound != 1 || stats.Emitted != 0 || stats.NoULP != 0 {
		t.Fatalf("stats = %+v, want exactly one password miss, zero no-ulp", stats)
	}
	if len(stats.Issues) != 1 || stats.Issues[0].Kind != IssuePasswordNotFound {
		t.Fatalf("issues = %+v, want one password-not-found issue", stats.Issues)
	}
	// The zero-yield result must carry OK=false (2026-12-01 Scrutizer
	// audit fix 2): a wrong password that slipped past the probe is a
	// FAILED unit — processed-OK=0 keeps it seen-only, never -del-eligible.
	if len(results) != 1 || results[0].OK {
		t.Fatalf("results = %+v, want one zero-yield source with OK=false", results)
	}
}

// Honest no-ulp is untouched: an UNENCRYPTED archive whose members parse zero
// credentials still classifies no-ulp with no password miss.
func TestEngineUnencryptedNoULPStaysNoULP(t *testing.T) {
	root := t.TempDir()
	zipPath := filepath.Join(root, "plain.zip")
	writeTestZip(t, zipPath, map[string]string{"dump.dat": "Browser: Chrome\nProfile: Default\n"})

	var out bytes.Buffer
	eng := &Engine{Workers: 1, Passwords: []string{""}}
	stats, _, err := eng.Run(context.Background(), zipPath, &out)
	if err != nil {
		t.Fatal(err)
	}
	if stats.NoULP != 1 || stats.PasswordNotFound != 0 || stats.Emitted != 0 {
		t.Fatalf("stats = %+v, want exactly one no-ulp, zero password misses", stats)
	}
	for _, is := range stats.Issues {
		if is.Kind != IssueNoULP {
			t.Fatalf("issues = %+v, want only no-ulp issues", stats.Issues)
		}
	}
}
