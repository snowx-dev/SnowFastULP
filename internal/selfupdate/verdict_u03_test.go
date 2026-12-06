package selfupdate

// Verdict U03 (frontier-five round, 2026-11-30): download/apply verify the
// manifest hash, but the manifest trusts the packager — a correctly hashed
// but mispackaged payload (another product's binary, another platform's
// build, or not a Go binary at all) could replace a good binary. RED-free by
// verdict (the trigger needs a mispackaged release); the corrected design
// ships here with the validation seam (stagedReleaseHook) that lets tests
// drive run() with real staged-product state.

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"debug/buildinfo"
	"runtime/debug"
)

// sfuReleasePayload / sfsReleasePayload build the real ./cmd/sfu and
// ./cmd/sfs binaries of this module tree (once per process): genuine release
// payloads, as the packager would stage them. Build errors fail the test;
// results are cached.
var sfuReleasePayload = sync.OnceValues(func() ([]byte, error) {
	return buildCmdPayload("sfu")
})

var sfsReleasePayload = sync.OnceValues(func() ([]byte, error) {
	return buildCmdPayload("sfs")
})

func buildCmdPayload(bin string) ([]byte, error) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		return nil, fmt.Errorf("cannot locate verdict_u03_test.go for module path")
	}
	moduleRoot := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	tmpDir, err := os.MkdirTemp("", "snowfast-u03-payload-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	out := filepath.Join(tmpDir, bin+exeExt())
	cmd := exec.Command("go", "build", "-o", out, "-trimpath", "-buildvcs=false", "./cmd/"+bin)
	cmd.Dir = moduleRoot
	if b, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("building ./cmd/%s: %v\n%s", bin, err, b)
	}
	return os.ReadFile(out)
}

func TestVerdictU03_StagedProductPlatformValidated(t *testing.T) {
	suffix, err := assetSuffix()
	if err != nil {
		t.Skip(err)
	}

	t.Run("accept", func(t *testing.T) {
		payload, err := sfuReleasePayload()
		if err != nil {
			t.Fatal(err)
		}
		srv := startMockReleaseServerWithBins(t, "0.1.2", suffix, []mockBin{
			{bin: "sfu", prefix: "SnowFastULP", payload: payload},
		})
		stagedReleaseHook = nil // exercise the REAL validator

		dir := t.TempDir()
		sfuPath := filepath.Join(dir, "sfu"+exeExt())
		installSnowFastFixture(t, sfuPath)
		var buf bytes.Buffer
		if err := run(nil, "0.1.1", "sfu", &buf, &testHooks{
			releaseURL:     srv.URL + "/releases/latest",
			executablePath: sfuPath,
		}); err != nil {
			t.Fatalf("genuine sfu payload must validate: %v\n%s", err, buf.String())
		}
		assertFileBytes(t, sfuPath, payload)
	})

	t.Run("reject wrong product", func(t *testing.T) {
		// A SnowFast binary from a DIFFERENT main package (sfs) under the
		// sfu asset name: module-level checks alone would accept it, and
		// its bytes differ from the installed binary so the plan keeps it.
		payload, err := sfsReleasePayload()
		if err != nil {
			t.Fatal(err)
		}
		srv := startMockReleaseServerWithBins(t, "0.1.2", suffix, []mockBin{
			{bin: "sfu", prefix: "SnowFastULP", payload: payload},
		})
		stagedReleaseHook = nil

		dir := t.TempDir()
		sfuPath := filepath.Join(dir, "sfu"+exeExt())
		installSnowFastFixture(t, sfuPath)
		err = run(nil, "0.1.1", "sfu", new(bytes.Buffer), &testHooks{
			releaseURL:     srv.URL + "/releases/latest",
			executablePath: sfuPath,
		})
		if err == nil {
			t.Fatal("mispackaged payload (wrong product) must be rejected")
		}
		if !strings.Contains(err.Error(), "release validation failed") {
			t.Fatalf("expected the release-validation error, got: %v", err)
		}
		// Nothing was replaced and nothing staged/journaled: the rejection
		// precedes the first destructive replacement.
		assertFileBytes(t, sfuPath, fixtureBytes(t))
		if _, statErr := os.Stat(filepath.Join(dir, journalFileName)); !os.IsNotExist(statErr) {
			t.Fatalf("no journal may exist on a rejected release, err=%v", statErr)
		}
	})

	t.Run("reject not a binary", func(t *testing.T) {
		payload := []byte("#!/bin/sh\necho sfu-0.1.2\n")
		srv := startMockReleaseServerWithBins(t, "0.1.2", suffix, []mockBin{
			{bin: "sfu", prefix: "SnowFastULP", payload: payload},
		})
		stagedReleaseHook = nil

		dir := t.TempDir()
		sfuPath := filepath.Join(dir, "sfu"+exeExt())
		installSnowFastFixture(t, sfuPath)
		err := run(nil, "0.1.1", "sfu", new(bytes.Buffer), &testHooks{
			releaseURL:     srv.URL + "/releases/latest",
			executablePath: sfuPath,
		})
		if err == nil || !strings.Contains(err.Error(), "not a Go binary") {
			t.Fatalf("non-binary payload must be rejected, got: %v", err)
		}
		assertFileBytes(t, sfuPath, fixtureBytes(t))
	})

	t.Run("classifiers", func(t *testing.T) {
		// Platform: synthetic BuildInfo needs no real file. The mismatched
		// platform must differ from the HOST, not from linux: this suite also
		// runs on windows/amd64 CI runners, where a windows/amd64 payload is
		// legitimately accepted.
		mismatch := &buildinfo.BuildInfo{Settings: []debug.BuildSetting{
			{Key: "GOOS", Value: "darwin"}, {Key: "GOARCH", Value: "arm64"},
		}}
		if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
			mismatch.Settings[0].Value = "windows"
			mismatch.Settings[1].Value = "amd64"
		}
		if err := validateStagedPlatform(mismatch); err == nil {
			t.Fatalf("payload built for %s/%s must be refused on %s/%s",
				mismatch.Settings[0].Value, mismatch.Settings[1].Value, runtime.GOOS, runtime.GOARCH)
		}
		host := &buildinfo.BuildInfo{Settings: []debug.BuildSetting{
			{Key: "GOOS", Value: runtime.GOOS}, {Key: "GOARCH", Value: runtime.GOARCH},
		}}
		if err := validateStagedPlatform(host); err != nil {
			t.Fatalf("matching platform refused: %v", err)
		}
		noPlatform := &buildinfo.BuildInfo{Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "deadbeef"},
		}}
		if err := validateStagedPlatform(noPlatform); err == nil {
			t.Fatal("payload with no GOOS/GOARCH settings must be refused")
		}
		// Product: main package must match bin. Genuine builds set
		// BuildInfo.Path; the go-install spelling leaves Path empty and
		// carries the package path in Main.Path.
		if err := validateStagedProduct("sfu", &buildinfo.BuildInfo{
			Path: snowfastModulePath + "/cmd/sfs",
		}); err == nil {
			t.Fatal("sfs bytes must be refused under the sfu asset")
		}
		if err := validateStagedProduct("sfu", &buildinfo.BuildInfo{
			Path: snowfastModulePath + "/cmd/sfu",
		}); err != nil {
			t.Fatalf("genuine sfu main package refused: %v", err)
		}
		if err := validateStagedProduct("sfu", &buildinfo.BuildInfo{
			Main: debug.Module{Path: snowfastModulePath + "/cmd/sfu"},
		}); err != nil {
			t.Fatalf("go-install spelling refused: %v", err)
		}
		if err := validateStagedProduct("sfu", &buildinfo.BuildInfo{
			Main: debug.Module{Path: snowfastModulePath + "/cmd/sfs"},
		}); err == nil {
			t.Fatal("go-install spelling must still discriminate products")
		}
		// Full validator: checksum runs first.
		bad := []byte("genuine")
		sum := sha256.Sum256(bad)
		if err := validateStagedRelease("sfu", bad, sum[:]); err == nil {
			t.Fatal("checksum mismatch must be refused")
		}
	})
}
