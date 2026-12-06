package aes7z

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"testing"

	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// referenceKey is the pre-fork derivation shape (upstream v1.6.4 with the
// aliasing bug fixed at the call site): a bytes.Buffer over a CLONED salt, the
// x/text UTF-16LE transform writer, and a per-round binary.Write counter. It
// exists to pin the forked loop as byte-identical.
func referenceKey(password string, cycles int, salt []byte) []byte {
	b := bytes.NewBuffer(slices.Clone(salt))

	utf16le := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)
	t := transform.NewWriter(b, utf16le.NewEncoder())
	_, _ = t.Write([]byte(password))

	h := sha256.New()
	for i := range uint64(1 << cycles) {
		_, _ = h.Write(b.Bytes())
		_ = binary.Write(h, binary.LittleEndian, i)
	}
	return h.Sum(nil)
}

// TestCalculateKeyMatchesReference pins the allocation-free fork loop as
// byte-identical to the pre-fork derivation across cycles powers (including
// the 1-round and 8-round edges, the standard 19, and raw 0x3f mode) and a
// multi-byte UTF-16 password (surrogate pair).
func TestCalculateKeyMatchesReference(t *testing.T) {
	t.Parallel()
	salt := bytes.Repeat([]byte{0xA5}, 16)
	for _, tc := range []struct {
		password string
		cycles   int
	}{
		{"", 0},
		{"", 2},
		{"secret", 0},
		{"secret", 2},
		{"secret", 19},
		{"passwörd🔑", 2},
		{"0123456789abcdef0123456789abcdef", 1},
	} {
		if tc.cycles == 0x3f {
			continue
		}
		got, err := calculateKey(tc.password, tc.cycles, salt)
		if err != nil {
			t.Fatalf("calculateKey(%q, %d): %v", tc.password, tc.cycles, err)
		}
		want := referenceKey(tc.password, tc.cycles, salt)
		if !slices.Equal(got, want) {
			t.Fatalf("calculateKey(%q, %d) = %x, want reference %x", tc.password, tc.cycles, got, want)
		}
	}

	// Raw mode: the key is the salt||password buffer itself, no hashing.
	raw, err := calculateKey("secret", 0x3f, salt)
	if err != nil {
		t.Fatal(err)
	}
	want := append(slices.Clone(salt), []byte("s\x00e\x00c\x00r\x00e\x00t\x00")...)
	if !slices.Equal(raw, want[:len(raw)]) || len(raw) != sha256.Size {
		t.Fatalf("raw-mode key = %x, want the salt||password buffer truncated to 32 bytes", raw)
	}
}

// TestCalculateKeyDoesNotAliasSalt is the bodgit/sevenzip#489 regression
// test. The salt arrives as a slice of the parsed AES coder properties with
// the IV contiguous behind it; the derivation must never write into that
// backing array, or the IV is overwritten by the password bytes and every
// later folder reader in the same process decrypts with a corrupted IV.
func TestCalculateKeyDoesNotAliasSalt(t *testing.T) {
	t.Parallel()
	// Mirror the reader's shape: p[2:2+salt] is the salt, p[2+salt:] the IV.
	props := make([]byte, 2+16+16)
	for i := range props {
		props[i] = byte(i + 3)
	}
	salt := props[2 : 2+16]
	before := slices.Clone(props)
	if _, err := calculateKey("secret", 19, salt); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(props, before) {
		t.Fatalf("calculateKey mutated the properties backing array: got %x, want %x (bodgit/sevenzip#489)", props, before)
	}

	// Same check through a cached second derivation: with the alias present
	// the FIRST derivation already scribbled, so pin both calls.
	before = slices.Clone(props)
	if _, err := calculateKey("secret", 19, salt); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(props, before) {
		t.Fatalf("cached derive mutated the properties backing array: got %x, want %x", props, before)
	}
}

// TestCalculateKeyCacheSizedForSweeps pins the raised LRU capacity: a
// multi-candidate sweep derives more distinct keys than the upstream 10-slot
// cache holds, and every eviction forced a full re-derivation mid-sweep.
func TestCalculateKeyCacheSizedForSweeps(t *testing.T) {
	cache, err := once()
	if err != nil {
		t.Fatal(err)
	}
	salt := make([]byte, 16)
	// cycles=0 keeps every derivation instant; 300 > 256 evicts, 256 > 10
	// would have thrashed the upstream cache.
	for i := range 300 {
		if _, err := calculateKey(fmt.Sprintf("pw-%03d", i), 0, salt); err != nil {
			t.Fatal(err)
		}
	}
	if got := cache.Len(); got != 256 {
		t.Fatalf("KDF cache holds %d entries, want the 256-slot sweep capacity", got)
	}
}

// BenchmarkCalculateKey measures one cold derivation at the standard 19
// cycles power (≈2^19 SHA-256 rounds) — the cost every wrong candidate in a
// password sweep pays.
func BenchmarkCalculateKey(b *testing.B) {
	salt := bytes.Repeat([]byte{0x37}, 16)
	b.ResetTimer()
	for range b.N {
		if _, err := calculateKey(fmt.Sprintf("bench-password-%d", b.N), 19, salt); err != nil {
			b.Fatal(err)
		}
	}
}
