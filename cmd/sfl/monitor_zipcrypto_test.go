package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	zipenc "github.com/yeka/zip"
)

// writeZipCryptoRunZip builds a ZipCrypto (legacy standard encryption) zip
// with an arbitrary member name. A member outside the credential-name buckets
// never joins the password probe set, so a wrong password decodes it to
// silent garbage — the misclassification shape this lane fixes.
func writeZipCryptoRunZip(t *testing.T, path, password, name, body string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zipenc.NewWriter(f)
	w, err := zw.Encrypt(name, password, zipenc.StandardEncryption)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// A wrong-password ZipCrypto unit must classify `password?` and record the
// password-file hash so a rewritten password file re-runs it on the next
// poll. Pre-fix it classified `no ULP`, recorded a NULL hash, and skipped
// forever.
func TestMonitorZipCryptoWrongPasswordRetriesOnPasswordFileChange(t *testing.T) {
	watched := t.TempDir()
	cfg := monitorTestConfig(t, watched)
	cfg.Password = filepath.Join(t.TempDir(), "candidates.txt")
	first, second := []byte("wrong\n"), []byte("fixture-password\n")
	if err := os.WriteFile(cfg.Password, first, 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(watched, "zclocked.zip")
	writeZipCryptoRunZip(t, source, "fixture-password", "dump.dat",
		"URL: zc.example\nUSER: u\nPASS: p\n")
	id := monitorHistoryCandidate(t, source)
	var step int
	var stepErr error
	stderr, log := monitorHistorySession(t, cfg, func(log string) bool {
		skips := strings.Count(log, "skip: "+source+" (history hit)")
		if skips == step && strings.Count(log, "run: end ") <= step+1 {
			return false // allow the next poll to skip before changing the file
		}
		if skips != step+1 {
			stepErr = fmt.Errorf("zipcrypto poll %d: a password miss reran without a history skip", step+1)
			return true
		}
		want := sha256.Sum256(first)
		if step == 1 {
			want = sha256.Sum256(second)
		}
		got, err := monitorTestPasswordHash(cfg.HistoryPath, id)
		if err != nil || !bytes.Equal(got, want[:]) {
			stepErr = fmt.Errorf("zipcrypto poll %d: stored hash=%x want %x, err=%v", step+1, got, want, err)
			return true
		}
		step++
		if step == 2 {
			return true
		}
		stepErr = os.WriteFile(cfg.Password, second, 0o600)
		return stepErr != nil
	})
	if stepErr != nil {
		t.Error(stepErr)
	}
	if step != 2 {
		t.Errorf("want two password polls:\n%s", log)
	}
	if err := checkMonitorPolls(log, source, 2); err != nil {
		t.Error(err)
	}
	if !regexp.MustCompile(`FAILED [0-9:]+ +password\?`).MatchString(stderr) {
		t.Errorf("want typed password-miss reason in table:\n%s", stderr)
	}
	if notice := "recorded " + source + " (retries when the password file changes)"; strings.Count(stderr, notice) != 2 {
		t.Errorf("want two password record notices %q:\n%s", notice, stderr)
	}
	if _, err := os.Stat(source); err != nil {
		t.Errorf("recorded-but-failed source did not survive: %v", err)
	}
}
