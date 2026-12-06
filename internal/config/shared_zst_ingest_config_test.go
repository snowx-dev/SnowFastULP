package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/config"
)

// shared_zst_ingest is the shared .zst ingest kill switch, a TRI-STATE key:
// absent (nil) = default off with the -shared-zst pro param enabling per
// run; false = hard kill switch that beats the pro param; true =
// persistently enabled. The cmd/sfu resolution reads f.SFU.SharedZstIngest
// directly (tri-state), so these pins cover the load surface: the key
// parses, is sfu-only, and carries the exact value.

func TestSharedZstIngestAbsent(t *testing.T) {
	// empty [sfu]: ApplySFU dereferences only keys the body sets
	f := writeConfig(t, "[sfu]\n")
	if err := f.ApplySFU(config.Visited{}, config.SFUFlags{}); err != nil {
		t.Fatal(err)
	}
	if f.SFU.SharedZstIngest != nil {
		t.Fatal("absent shared_zst_ingest must be nil")
	}
}

func TestSharedZstIngestFalse(t *testing.T) {
	f := writeConfig(t, "[sfu]\nshared_zst_ingest = false\n")
	if err := f.ApplySFU(config.Visited{}, config.SFUFlags{}); err != nil {
		t.Fatal(err)
	}
	if f.SFU.SharedZstIngest == nil || *f.SFU.SharedZstIngest {
		t.Fatal("[sfu] shared_zst_ingest = false must load explicit false")
	}
}

func TestSharedZstIngestTrue(t *testing.T) {
	f := writeConfig(t, "[sfu]\nshared_zst_ingest = true\n")
	if err := f.ApplySFU(config.Visited{}, config.SFUFlags{}); err != nil {
		t.Fatal(err)
	}
	if f.SFU.SharedZstIngest == nil || !*f.SFU.SharedZstIngest {
		t.Fatal("[sfu] shared_zst_ingest = true must load explicit true")
	}
}

// the key is sfu-only: the same key inside [sfl] is an unknown-key load
// error (the loader hard-errors undecoded keys), so a pasted-in
// shared_zst_ingest cannot silently no-op on another tool.
func TestSharedZstIngestSflSectionUnknown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[sfl]\nshared_zst_ingest = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(path, true); err == nil {
		t.Fatal("shared_zst_ingest inside [sfl] must be an unknown-key load error")
	}
}
