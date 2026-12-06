package main

import (
	"crypto/md5"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// qa-bench item 119 row 1 (owner contract): a corrupt or unwritable history
// database FAILS OPEN — the run completes, warns one line, records the
// history-disabled fact, and the database file itself is left byte-identical
// with no -wal/-shm sidecars. RED at base: the pre-fix run exits 1 with
// "open history: file is not a database".
func hashFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", md5.Sum(b))
}

func assertNoHistorySidecars(t *testing.T, dir, base string) {
	t.Helper()
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(base + suffix); err == nil {
			t.Fatalf("history sidecar %s%s appeared during the failed-open run", base, suffix)
		}
	}
}

func TestHistoryFailOpenE2E_CorruptDBCompletesRun(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "in")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "creds.txt"), []byte("https://example.com:user:pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "corrupt.sqlite3")
	if err := os.WriteFile(db, []byte("this is not a sqlite database at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := hashFile(t, db)

	output, err := runSFUE2EResult(t, bin, dir, input, "-history", "-history-path", db, "-o", out)
	if err != nil {
		t.Fatalf("fail-open run must complete, got error:\n%s\n%s", err, output)
	}
	if !strings.Contains(output, "history disabled") || !strings.Contains(output, "dedup against history skipped") {
		t.Fatalf("run did not warn about disabled history:\n%s", output)
	}
	if after := hashFile(t, db); after != before {
		t.Fatalf("corrupt database was modified by the failed-open run")
	}
	assertNoHistorySidecars(t, dir, db)
}

func TestHistoryFailOpenE2E_ReadOnlyFileAndParent(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "in")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "creds.txt"), []byte("https://example.com:user:pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}

	// Read-only FILE arm: a real database first (so the file is valid
	// sqlite), then deny writes. The rerun must complete, warn, and leave
	// the file byte-identical.
	db := filepath.Join(dir, "ro.sqlite3")
	if output, err := runSFUE2EResult(t, bin, dir, input, "-history", "-history-path", db, "-o", out); err != nil {
		t.Fatalf("seeding run failed:\n%s\n%s", err, output)
	}
	before := hashFile(t, db)
	if err := os.Chmod(db, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(db, 0o644) })
	// Fresh content: the all-skip short-circuit must not preempt the open
	// (a rerun of the seeded source skips before history is consulted).
	if err := os.WriteFile(filepath.Join(input, "creds2.txt"), []byte("https://example.net:u2:p2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	output, err := runSFUE2EResult(t, bin, dir, input, "-history", "-history-path", db, "-o", out)
	if err != nil {
		t.Fatalf("read-only-FILE fail-open run must complete:\n%s\n%s", err, output)
	}
	if !strings.Contains(output, "history disabled") {
		t.Fatalf("read-only FILE run did not warn:\n%s", output)
	}
	if after := hashFile(t, db); after != before {
		t.Fatalf("read-only database was modified")
	}
	assertNoHistorySidecars(t, dir, db)

	// Read-only PARENT arm: a fresh database inside an unwritable directory.
	roDir := filepath.Join(dir, "rodir")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
	output, err = runSFUE2EResult(t, bin, dir, input, "-history", "-history-path", filepath.Join(roDir, "h.sqlite3"), "-o", out)
	if err != nil {
		t.Fatalf("read-only-PARENT fail-open run must complete:\n%s\n%s", err, output)
	}
	if !strings.Contains(output, "history disabled") {
		t.Fatalf("read-only PARENT run did not warn:\n%s", output)
	}
}

// The default history path (no -history-path) walks the same fail-open arm:
// a corrupt default-path database disables history instead of failing the run.
func TestHistoryFailOpenE2E_CorruptDefaultPath(t *testing.T) {
	bin := buildSFUE2E(t)
	dir := t.TempDir()
	input := filepath.Join(dir, "in")
	if err := os.MkdirAll(input, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(input, "creds.txt"), []byte("https://example.com:user:pass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	// The default path resolves under XDG_DATA_HOME (sfuE2ECommand sets it
	// to <workdir>/data-home): seed a corrupt default-path database.
	dataHome := filepath.Join(dir, "data-home")
	defDir := filepath.Join(dataHome, "snowfast")
	if err := os.MkdirAll(defDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(defDir, "history.sqlite3")
	if err := os.WriteFile(db, []byte("not a database"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := hashFile(t, db)

	output, err := runSFUE2EResult(t, bin, dir, input, "-history", "-o", out)
	if err != nil {
		t.Fatalf("default-path fail-open run must complete:\n%s\n%s", err, output)
	}
	if !strings.Contains(output, "history disabled") {
		t.Fatalf("default-path run did not warn:\n%s", output)
	}
	if after := hashFile(t, db); after != before {
		t.Fatalf("default-path database was modified")
	}
	assertNoHistorySidecars(t, defDir, db)
}
