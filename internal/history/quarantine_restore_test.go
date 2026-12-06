package history_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

func TestDeleteStagedRestoresOnRemoveFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.txt")
	const body = "restore-me"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	candidate, err := history.FingerprintFile(context.Background(), path, nil)
	if err != nil {
		t.Fatal(err)
	}

	history.SetRemoveStagedFn(func(history.StagedPath) error {
		return errors.New("injected remove failure")
	})
	defer history.SetRemoveStagedFn(nil)

	removed, err := history.DeleteStaged(context.Background(), []string{path}, []history.Candidate{candidate}, nil)
	if err == nil {
		t.Fatal("DeleteStaged accepted injected remove failure")
	}
	if !strings.Contains(err.Error(), "injected remove failure") {
		t.Fatalf("error = %v, want injected remove failure", err)
	}
	if len(removed) != 0 {
		t.Fatalf("removed = %#v, want none for failed item", removed)
	}

	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatalf("source not restored to Original: %v", readErr)
	}
	if string(got) != body {
		t.Fatalf("restored content = %q", got)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if history.IsQuarantineDirName(e.Name()) {
			t.Fatalf("quarantine container left behind: %s", e.Name())
		}
	}

	files, err := ulpengine.CollectInputs(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.Contains(f, ".snowfast-quarantine-") {
			t.Fatalf("quarantine leaked into CollectInputs: %s", f)
		}
	}
}

func TestDeleteStagedPartialRemoveRestoresRemainingSiblings(t *testing.T) {
	parts := multipartFixture(t, t.TempDir())
	candidate, err := history.FingerprintMultipart(context.Background(), "archive", parts, nil)
	if err != nil {
		t.Fatal(err)
	}

	var failOn string
	history.SetRemoveStagedFn(func(item history.StagedPath) error {
		if failOn == "" {
			// stageRoots sorts; first successful remove is whichever sorts first.
			if err := history.RemoveStagedForTest(item); err != nil {
				return err
			}
			failOn = item.Original
			return nil
		}
		return errors.New("injected remove failure")
	})
	defer history.SetRemoveStagedFn(nil)

	removed, err := history.DeleteStaged(context.Background(), parts, []history.Candidate{candidate}, nil)
	if err == nil {
		t.Fatal("DeleteStaged accepted injected remove failure")
	}
	if !strings.Contains(err.Error(), "injected remove failure") {
		t.Fatalf("error = %v, want injected remove failure", err)
	}
	if len(removed) != 1 || removed[0] != failOn {
		t.Fatalf("removed = %#v, want only already-removed %q", removed, failOn)
	}
	if _, statErr := os.Stat(failOn); !os.IsNotExist(statErr) {
		t.Fatalf("already-removed path %s still exists: %v", failOn, statErr)
	}

	for _, p := range parts {
		if p == failOn {
			continue
		}
		if _, statErr := os.Stat(p); statErr != nil {
			t.Fatalf("sibling %s was not restored: %v", p, statErr)
		}
	}
}

func TestIsQuarantineDirName(t *testing.T) {
	ok := ".snowfast-quarantine-" + strings.Repeat("ab", 16)
	if !history.IsQuarantineDirName(ok) {
		t.Fatalf("expected match for %q", ok)
	}
	if history.IsQuarantineDirName(".snowfast-quarantine-short") {
		t.Fatal("short name must not match")
	}
	if history.IsQuarantineDirName("not-quarantine") {
		t.Fatal("plain name must not match")
	}
}
