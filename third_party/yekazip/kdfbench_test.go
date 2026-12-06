package zip

import (
	"crypto/sha1"
	"testing"

	"golang.org/x/crypto/pbkdf2"
)

// BenchmarkGenerateKeys measures one WinZip AES-256 PBKDF2 derivation
// (1000 iterations, 66-byte output) — the per-call cost the per-File memo
// saves wherever the same entry is re-opened.
func BenchmarkGenerateKeys(b *testing.B) {
	password := []byte("correct horse battery staple")
	salt := make([]byte, 16)
	keySize := 32
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pbkdf2.Key(password, salt, 1000, keySize*2+2, sha1.New)
	}
}
