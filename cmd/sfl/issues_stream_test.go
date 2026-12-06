package main

// Issues-stream UX pins (2026-11-30 owner ruling, run_dc18e0bc0171): the
// issues stream — the durable per-run sfl-issues-*.log AND the live monitor
// tee — carries ONLY top-level import failures ("I couldn't open this file
// because X"), one line per top-level imported archive/unit. Per-credential
// parse rejects are debug material: never streamed, AGGREGATED as one line
// per source member in the -debug log instead. The 45,582 "malformed" and
// 1,730 password>64 rejects from the owner's 11 GB RAR are real bad data
// (audited by the requester — no parser change), they just never belonged in
// an issues file.
//
// RED-first: the filter and the aggregation did not exist at base, so these
// pins are RED there by construction (parse rejects streamed; no aggregate
// line); the two unit pins they re-aim are listed in the round report.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/sflog"
)

// newIssuesStreamHarness wires the real run shape: an engine whose OnIssue
// feeds the real issueLogger (which tees the live stream), -debug on, so the
// aggregated per-member reject lines are captured too.
type issuesStreamHarness struct {
	iss    *issueLogger
	dbg    bytes.Buffer
	engine *sflog.Engine
}

func newIssuesStreamHarness(t *testing.T) *issuesStreamHarness {
	t.Helper()
	dir := t.TempDir()
	h := &issuesStreamHarness{}
	h.iss = newIssueLogger(runConfig{RunStamp: "20261130_issueux", OutputDir: dir})
	h.engine = &sflog.Engine{Workers: 2, OnIssue: h.iss.Record, Debug: func(format string, args ...any) {
		h.dbg.WriteString(fmt.Sprintf(format, args...) + "\n")
	}}
	t.Cleanup(func() { h.iss.Close() })
	return h
}

// A healthy corpus (every credential accepted) must leave the issues stream
// empty: no durable file, zero count, zero tee lines.
func TestIssuesStreamHealthyCorpusEmpty(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Passwords.txt")
	if err := os.WriteFile(src, []byte("https://ok.example:alice:pw1\nhttps://ok.example:bob:pw2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newIssuesStreamHarness(t)
	if _, _, err := h.engine.Run(context.Background(), src, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	res := h.iss.Close()
	if res.Count != 0 || res.Path != "" || res.Err != nil {
		t.Fatalf("healthy corpus issues = %+v, want zero result", res)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "sfl-issues-20261130_issueux-*.log"))
	if len(matches) != 0 {
		t.Fatalf("healthy corpus must create no issues file: %v", matches)
	}
}

// A yielding corpus whose per-credential rejects are real bad data (labeled
// blocks with a >64-char password and an underscore host) must keep the
// rejects OUT of the issues stream entirely and produce the ONE aggregated
// per-member debug line instead. The engine's own reject counters stay.
func TestIssuesStreamRejectsAreAggregatedDebugOnly(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Passwords.txt")
	bad64 := strings.Repeat("x", 65)
	// The labeled scan admits any values; the shared emit gate rejects these
	// two and accepts the clean line (the run yields).
	body := "URL: https://a.example/login\nUSER: u\nPASS: " + bad64 + "\n" +
		"URL: https://bad_host.example/login\nUSER: u\nPASS: p\n" +
		"https://ok.example:alice:pw\n"
	if err := os.WriteFile(src, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newIssuesStreamHarness(t)
	stats, _, err := h.engine.Run(context.Background(), src, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if stats.CredentialRejects != 2 {
		t.Fatalf("CredentialRejects = %d, want 2 (the counters stay)", stats.CredentialRejects)
	}
	res := h.iss.Close()
	if res.Count != 0 || res.Path != "" {
		t.Fatalf("rejects must not stream: %+v", res)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "sfl-issues-20261130_issueux-*.log"))
	if len(matches) != 0 {
		t.Fatalf("rejects must not create an issues file: %v", matches)
	}
	dbg := h.dbg.String()
	if !strings.Contains(dbg, "credentials rejected: malformed=1, password>64=1") {
		t.Fatalf("aggregated per-member debug line missing:\n%s", dbg)
	}
	// Exactly ONE aggregate line for the member, after the per-reject detail.
	if n := strings.Count(dbg, "credentials rejected:"); n != 1 {
		t.Fatalf("aggregate lines = %d, want 1:\n%s", n, dbg)
	}
}

// A password-locked top-level archive with no working candidate produces
// EXACTLY ONE top-level password-not-found line in the issues stream — the
// canonical "I couldn't open this file because X" issue.
func TestIssuesStreamPasswordNotFoundOneLine(t *testing.T) {
	orig, err := os.ReadFile(filepath.Join("..", "..", "internal", "sflog", "testdata", "nested-only-passwords.rar"))
	if err != nil {
		t.Skipf("rar fixture unavailable: %v", err)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "locked.rar")
	if err := os.WriteFile(src, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	h := newIssuesStreamHarness(t)
	if _, _, err := h.engine.Run(context.Background(), src, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	res := h.iss.Close()
	if res.Count != 1 || res.Path == "" {
		t.Fatalf("issues result = %+v, want exactly one streamed line", res)
	}
	data, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	if got := strings.Count(body, "password-not-found\t"+src); got != 1 {
		t.Fatalf("password-not-found lines = %d, want 1:\n%s", got, body)
	}
	if strings.Contains(body, "parse-error") {
		t.Fatalf("parse rejects must never reach the issues stream:\n%s", body)
	}
}

// A TOP-LEVEL file whose NAME contains "!" (Hello!.txt) is not a nesting —
// its import failure must stream (2026-11-30 reviewer fix: the plain
// Contains(path, "!") test suppressed it). Nested outer!member paths stay
// filtered.
func TestIssuesStreamTopLevelBangNameStreams(t *testing.T) {
	dir := t.TempDir()
	cfg := runConfig{RunStamp: "20261130_bang", OutputDir: dir}
	l := newIssueLogger(cfg)
	l.Record(filepath.Join(dir, "Hello!.txt"), sflog.IssueOpenError, errors.New("boom"))
	res := l.Close()
	if res.Count != 1 || res.Path == "" {
		t.Fatalf("top-level '!'-named file must stream: %+v", res)
	}
	data, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); !strings.Contains(got, "open-error\t"+filepath.Join(dir, "Hello!.txt")) {
		t.Fatalf("streamed line missing:\n%s", got)
	}
}

func TestIssuesStreamNestedBangPathStillFiltered(t *testing.T) {
	dir := t.TempDir()
	cfg := runConfig{RunStamp: "20261130_bang2", OutputDir: dir}
	l := newIssueLogger(cfg)
	l.Record("/w/outer.zip!inner.txt", sflog.IssueOpenError, errors.New("boom"))
	res := l.Close()
	if res.Count != 0 || res.Path != "" {
		t.Fatalf("nested path must stay filtered: %+v", res)
	}
}
