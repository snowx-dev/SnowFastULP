//go:build windows

package main

import (
	"path/filepath"
	"testing"
)

func TestRejectJSONOutCaseFoldProspectiveO(t *testing.T) {
	dir := t.TempDir()
	json := filepath.Join(dir, "Out.jsonl")
	hits := filepath.Join(dir, "out.jsonl") // neither exists
	if err := rejectJSONOutTargetCollisions(json, hits, ""); err == nil {
		t.Fatal("expected refusal for case-only -json vs -o")
	}
}
