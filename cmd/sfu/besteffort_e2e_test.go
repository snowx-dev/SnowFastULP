package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// best-effort fallback end-to-end: the silent lanes recover tagged + glue
// lines through the real binary, the -debug footer carries the lane counters
// (or the custom-parser marker), and -json add-only keys mirror them.
func TestBestEffortE2E(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "in.txt")
	if err := os.WriteFile(in, []byte(
		"GB https://example.com/a:john doe:S3cret!\n"+
			"https://example.com/path:mino1974:Oldor:🎯🎯 DAILY PRIVATE LINES https://https://t.me/+Ab3CdEfGh5Jk9Lm🎯🎯\n"+
			"2026-11-24 10:00:00 ERROR https://x.com:login:pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	jsonl := filepath.Join(dir, "stats.jsonl")
	runSFUE2E(t, bin, dir, in, "-debug", "-json="+jsonl)

	logs, err := filepath.Glob(filepath.Join(dir, "sfu-debug-*.log"))
	if err != nil || len(logs) == 0 {
		t.Fatalf("no sfu-debug log: %v", err)
	}
	raw, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, "tmStrip=1 anchor=1") {
		t.Fatalf("debug footer missing tmStrip=1 anchor=1:\n%s", s)
	}

	lines := strings.Split(strings.TrimRight(mustRead(t, jsonl), "\n"), "\n")
	found := false
	for _, line := range lines {
		var ev map[string]any
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		sum, ok := ev["summary"].(map[string]any)
		if !ok {
			continue
		}
		rec, ok := sum["recovered"].(map[string]any)
		if !ok {
			t.Fatalf("summary missing recovered block: %v", sum)
		}
		if rec["tm_strip"].(float64) != 1 || rec["anchor"].(float64) != 1 {
			t.Fatalf("recovered = %v, want tm_strip=1 anchor=1", rec)
		}
		found = true
	}
	if !found {
		t.Fatalf("no summary event in %s", jsonl)
	}
}

// -parse-rules short-circuits the lanes: zero counters, and the footer marks
// the custom parser so 0/0 never reads as "no fallback activity".
func TestBestEffortE2ECustomParser(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "in.txt")
	if err := os.WriteFile(in, []byte(
		"https://example.com/a:alice:hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rules := filepath.Join(dir, "rules.txt")
	if err := os.WriteFile(rules, []byte(
		`(?P<url>https://[^:]+):(?P<login>[^:]+):(?P<password>.+)`), 0o600); err != nil {
		t.Fatal(err)
	}
	runSFUE2E(t, bin, dir, in, "-debug", "-parse-rules", rules)

	logs, err := filepath.Glob(filepath.Join(dir, "sfu-debug-*.log"))
	if err != nil || len(logs) == 0 {
		t.Fatalf("no sfu-debug log: %v", err)
	}
	raw, err := os.ReadFile(logs[0])
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, "custom-parser rules (1) (best-effort lanes disabled)") {
		t.Fatalf("debug footer missing custom-parser marker:\n%s", s)
	}
	if strings.Contains(s, "tmStrip=") {
		t.Fatalf("footer printed fallback counters with a custom parser:\n%s", s)
	}
}
