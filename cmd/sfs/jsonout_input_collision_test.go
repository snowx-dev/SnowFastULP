package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// F1: a -json file target that aliases a DISCOVERED input file (hardlink or
// symlink) must be refused. The stream truncates its target before the scan
// starts, so a shared inode destroys the input: the spelling/containment
// checks in rejectJSONOutTargetCollisions never converge on a hardlink
// outside the root, and only the discovered-input identity compare closes
// the gap. RED on 40a3bf5: exit 0, input.txt replaced by the NDJSON stream.

// TestJSONOutRefusesHardlinkToDiscoveredInput is the review's F1 proof: the
// stream target is a hardlink of the file root. The run must be refused with
// the usage code, the input must survive byte-identical, and the refused run
// must leave no output debris.
func TestJSONOutRefusesHardlinkToDiscoveredInput(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.txt")
	if err := os.WriteFile(input, []byte("needle:original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias.json")
	if err := os.Link(input, alias); err != nil {
		t.Skipf("hardlink: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-txt", "-o", filepath.Join(dir, "results.txt"),
		"-json", alias, input, "needle")
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (usage)\nstderr:\n%s", code, stderr)
	}
	if !strings.Contains(stderr, "overlaps") {
		t.Fatalf("stderr missing collision reason:\n%s", stderr)
	}
	// The input must survive byte-identical (the shared inode was never
	// truncated) — and through the hardlink, neither was the target.
	for _, p := range []string{input, alias} {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != "needle:original\n" {
			t.Fatalf("%s destroyed: %q", p, data)
		}
	}
	// No debris from the refused run: the -o file was never created.
	if _, err := os.Lstat(filepath.Join(dir, "results.txt")); !os.IsNotExist(err) {
		t.Fatalf("refused run left results.txt behind (stat err = %v)\nstderr:\n%s", err, stderr)
	}
}

// TestJSONOutUnrelatedTargetStillWorks is the companion assertion: the
// discovered-input identity compare must not refuse an unrelated -json
// target — the run completes, the stream carries NDJSON, the input and the
// hits survive.
func TestJSONOutUnrelatedTargetStillWorks(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.txt")
	if err := os.WriteFile(input, []byte("needle:original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "stats.jsonl")
	hits := filepath.Join(dir, "hits.txt")
	_, stderr, code := runSFSCapture(t, dir,
		"-config", filepath.Join(dir, "empty.toml"), "-no-update-check",
		"-txt", "-o", hits, "-json", target, input, "needle")
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr:\n%s", code, stderr)
	}
	snaps := decodeSFSJSONL(t, mustReadSFS(t, target))
	if snaps[0]["event"] != "start" || snaps[len(snaps)-1]["event"] != "summary" {
		t.Fatalf("stream events = %v ... %v, want start ... summary", snaps[0]["event"], snaps[len(snaps)-1]["event"])
	}
	data, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "needle:original\n" {
		t.Fatalf("input destroyed: %q", data)
	}
	if hitData, herr := os.ReadFile(hits); herr != nil || !strings.Contains(string(hitData), "needle") {
		t.Fatalf("hits missing the match: %v %q", herr, hitData)
	}
}

// Unit coverage for the discovered-input identity compare itself: a
// hardlink AND a symlink alias of the input are both refused; an unrelated
// existing target stays clear.
func TestRejectJSONOutTargetCollisionsInputIdentity(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.txt")
	if err := os.WriteFile(input, []byte("needle:original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hard := filepath.Join(dir, "alias.json")
	if err := os.Link(input, hard); err != nil {
		t.Skipf("hardlink: %v", err)
	}
	if err := rejectJSONOutTargetCollisions(hard, "", "", input); err == nil {
		t.Fatal("expected refusal for hardlink alias of a discovered input")
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(input, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if err := rejectJSONOutTargetCollisions(link, "", "", input); err == nil {
		t.Fatal("expected refusal for symlink alias of a discovered input")
	}
	unrelated := filepath.Join(dir, "stats.jsonl")
	if err := os.WriteFile(unrelated, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := rejectJSONOutTargetCollisions(unrelated, filepath.Join(dir, "hits.txt"), "", input); err != nil {
		t.Fatalf("unrelated target refused: %v", err)
	}
}
