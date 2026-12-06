package aes7z

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"

	lru "github.com/hashicorp/golang-lru/v2"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

// SnowFastMerge vendored fork of github.com/bodgit/sevenzip v1.6.4
// (internal/aes7z), wired in through the root module's replace directive. The
// diff stays confined to this file so upstream releases rebase cleanly:
//
//   - calculateKey clones the salt instead of building the KDF input in a
//     bytes.Buffer that aliases the parsed AES coder properties (upstream
//     #489): appending the UTF-16 password overwrote the IV bytes following
//     the salt in the same backing array, so every folder reader created
//     after the first in-process derivation decrypted its first block with a
//     corrupted IV on archives whose AES properties carry one (7-Zip 23+
//     writes a random IV; p7zip-16.02-era archives carry none and were
//     immune — which is why local testing missed it);
//   - the shared per-process KDF LRU is raised from 10 to 256 entries
//     (<20KiB): a multi-candidate password sweep over several archives in
//     one run derives far more (password, cycles, salt) keys than 10 slots
//     hold, and an eviction forced a full re-derivation mid-sweep;
//   - the KDF hot loop is allocation-free: a fixed 8-byte little-endian
//     counter written with binary.LittleEndian.PutUint64 instead of
//     binary.Write, over a prebuilt salt||password buffer (the 7-Zip C
//     shape). Key output is byte-identical (pinned by key_fork_test.go).
type cacheKey struct {
	password string
	cycles   int
	salt     string // []byte isn't comparable
}

const (
	cacheSize = 256

	// maxCyclesPower caps the KDF iteration exponent to prevent CPU exhaustion
	// from malicious archives. Standard 7-zip always uses 19 (≈500K rounds,
	// ~10ms). A cap of 24 (≈16M rounds, ~250ms) provides 32× headroom above
	// the standard while keeping the worst-case derivation time bounded.
	// The special value 0x3f bypasses hashing entirely and is not affected.
	maxCyclesPower = 24
)

var errCyclesPowerTooLarge = errors.New("aes7z: cycles power exceeds maximum")

//nolint:gochecknoglobals
var once = sync.OnceValues(func() (*lru.Cache[cacheKey, []byte], error) {
	return lru.New[cacheKey, []byte](cacheSize)
})

func calculateKey(password string, cycles int, salt []byte) ([]byte, error) {
	cache, err := once()
	if err != nil {
		return nil, fmt.Errorf("aes7z: error creating cache: %w", err)
	}

	ck := cacheKey{
		password: password,
		cycles:   cycles,
		salt:     hex.EncodeToString(salt),
	}

	if key, ok := cache.Get(ck); ok {
		return key, nil
	}

	// The clone is the #489 fix at the source: the KDF input must own its
	// backing array, never alias the parsed AES properties the salt came
	// from.
	b := bytes.NewBuffer(slices.Clone(salt))

	// Convert password to UTF-16LE
	utf16le := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)
	t := transform.NewWriter(b, utf16le.NewEncoder())
	_, _ = t.Write([]byte(password))

	key := make([]byte, sha256.Size)
	if cycles == 0x3f {
		// Raw mode: key is derived directly from salt+password, no hashing.
		copy(key, b.Bytes())
	} else {
		if cycles > maxCyclesPower {
			return nil, fmt.Errorf("%w: %d > %d", errCyclesPowerTooLarge, cycles, maxCyclesPower)
		}

		h := sha256.New()
		data := b.Bytes()
		var counter [8]byte
		for i := range uint64(1 << cycles) {
			// These will never error
			_, _ = h.Write(data)
			binary.LittleEndian.PutUint64(counter[:], i)
			_, _ = h.Write(counter[:])
		}

		copy(key, h.Sum(nil))
	}

	_ = cache.Add(ck, key)

	return key, nil
}
