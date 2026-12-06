package selfupdate

// Verdict U05 (frontier-five round, 2026-11-30): the manifest was fetched and
// the version gate evaluated BEFORE the lock, so a delayed stale process
// could plan against release/on-disk state a rival updater had already
// superseded. Corrected design: fetch, version gate and planning all happen
// under the lock, and targets that already hold the manifest's exact bytes
// are dropped from the plan instead of being rewritten.

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestVerdictU05_FetchWaitsForLock: a held lock must surface before ANY
// remote fetch — the release state is refreshed under the lock, not before
// it.
func TestVerdictU05_FetchWaitsForLock(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `{"version":"0.9.9","bins":[],"assets":{}}`)
	}))
	defer srv.Close()

	dir, hooks := installTestBinaries(t, "old-sfu", "old-sfs", "sfu")
	// Hold the lock with a provably live holder: this process's own pid.
	lock := filepath.Join(dir, lockFileName)
	content := fmt.Sprintf("pid=%d\nstarted=%s\nowner=cafe\nhost=%s\n",
		os.Getpid(), time.Now().UTC().Format(time.RFC3339), hostnameForLock())
	if err := os.WriteFile(lock, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	err := run(nil, "0.1.1", "sfu", new(bytes.Buffer), &testHooks{
		releaseURL:     srv.URL + "/releases/latest",
		executablePath: hooks.executablePath,
	})
	if err == nil || !strings.Contains(err.Error(), "another update is in progress") {
		t.Fatalf("expected the held-lock error, got: %v", err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the manifest was fetched before the lock (%d requests): the release state was not refreshed under the lock", n)
	}
}

// TestVerdictU05_AlreadyAtLatestOnDiskSkipped: the on-disk state is refreshed
// against the plan under the lock — a target already holding the manifest's
// exact bytes is not rewritten.
func TestVerdictU05_AlreadyAtLatestOnDiskSkipped(t *testing.T) {
	suffix, err := assetSuffix()
	if err != nil {
		t.Skip(err)
	}
	fixture := fixtureBytes(t)
	srv, _ := startMockReleaseServer(t, "0.1.2", suffix, fixture, fixture)
	defer srv.Close()

	dir, hooks := installTestBinaries(t, "fixture", "fixture", "sfu")
	sfuTarget := filepath.Join(dir, "sfu"+exeExt())

	var buf bytes.Buffer
	if err := run(nil, "0.1.1", "sfu", &buf, &testHooks{
		releaseURL:     srv.URL + "/releases/latest",
		executablePath: hooks.executablePath,
	}); err != nil {
		t.Fatalf("run: %v\n%s", err, buf.String())
	}
	if !strings.Contains(buf.String(), "installed binaries are already at 0.1.2") {
		t.Fatalf("expected the already-at-latest report, got:\n%s", buf.String())
	}
	if strings.Contains(buf.String(), "updated ") {
		t.Fatalf("stale plan rewrote targets that already hold the manifest bytes:\n%s", buf.String())
	}
	assertFileBytes(t, sfuTarget, fixture)
}
