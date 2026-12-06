package discover_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/discover"
)

func TestListZstSorted(t *testing.T) {
	dir := t.TempDir()
	mustTouch(t, filepath.Join(dir, "b.zst"))
	mustTouch(t, filepath.Join(dir, "a.zst"))
	mustTouch(t, filepath.Join(dir, "note.txt"))

	paths, err := discover.ListZst(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("got %d paths", len(paths))
	}
	if filepath.Base(paths[0]) != "a.zst" || filepath.Base(paths[1]) != "b.zst" {
		t.Fatalf("order = %v", paths)
	}
}

func TestListZstEmpty(t *testing.T) {
	dir := t.TempDir()
	_, err := discover.ListZst(dir)
	if err == nil {
		t.Fatal("expected error for empty dir")
	}
}

func TestListTxtSorted(t *testing.T) {
	dir := t.TempDir()
	mustTouch(t, filepath.Join(dir, "b.txt"))
	mustTouch(t, filepath.Join(dir, "a.txt"))
	mustTouch(t, filepath.Join(dir, "skip.zst"))

	paths, err := discover.ListTxt(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 {
		t.Fatalf("got %d paths", len(paths))
	}
	if filepath.Base(paths[0]) != "a.txt" || filepath.Base(paths[1]) != "b.txt" {
		t.Fatalf("order = %v", paths)
	}
}

func TestListTxtExcludesTxtZst(t *testing.T) {
	dir := t.TempDir()
	mustTouch(t, filepath.Join(dir, "archive.txt.zst"))
	_, err := discover.ListTxt(dir)
	if err == nil {
		t.Fatal("expected error when only .txt.zst present")
	}
}

func TestListTxtEmpty(t *testing.T) {
	dir := t.TempDir()
	_, err := discover.ListTxt(dir)
	if err == nil {
		t.Fatal("expected error for empty dir")
	}
}

func TestListZstSinceFiltersByMtime(t *testing.T) {
	dir := t.TempDir()
	recent := filepath.Join(dir, "recent.zst")
	old := filepath.Join(dir, "old.zst")
	mustTouch(t, recent)
	mustTouch(t, old)

	// backdate old.zst to 30 days ago.
	old30 := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(old, old30, old30); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	paths, err := discover.ListZstSince(dir, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || filepath.Base(paths[0]) != "recent.zst" {
		t.Fatalf("got %v, want only recent.zst", paths)
	}
}

func TestListZstSinceAllTooOld(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.zst")
	mustTouch(t, old)
	old30 := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(old, old30, old30); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	if _, err := discover.ListZstSince(dir, cutoff); err == nil {
		t.Fatal("expected error when all files older than cutoff")
	}
}

func mustTouch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Invariant lock: discovery never follows symlinks. A symlink to a
// directory is reported by its LINK type (WalkDir does not resolve the
// referent), so nothing under it is ever reached — no RED was possible
// against the pre-fix code; this pins the observable invariant.
func TestListTxtSkipsDirectorySymlink(t *testing.T) {
	dir := t.TempDir()
	mustTouch(t, filepath.Join(dir, "real.txt"))
	if err := os.Mkdir(filepath.Join(dir, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustTouch(t, filepath.Join(dir, "target", "linked.txt"))
	if err := os.Symlink(filepath.Join(dir, "target"), filepath.Join(dir, "alias")); err != nil {
		t.Skipf("symlink: %v", err)
	}

	paths, err := discover.ListTxt(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if strings.Contains(p, "alias") {
			t.Fatalf("walk followed directory symlink: %s", p)
		}
	}
	// real.txt (root) + target/linked.txt (real subdir) — nothing via alias.
	if len(paths) != 2 {
		t.Fatalf("got %v, want real.txt + target/linked.txt", paths)
	}
	if filepath.Base(paths[0]) != "real.txt" || filepath.Base(paths[1]) != "linked.txt" {
		t.Fatalf("got %v, want [real.txt target/linked.txt]", paths)
	}
}

// Deliberate-behavior pin (F4, locked allow+document): the ROOT the user
// names is followed as given — an explicit symlink FILE root resolves onto
// its referent via os.Stat, while walk entries are lstat-checked and
// skipped. ListTxt accepts the symlink root and the search runs over the
// target's line.
func TestListTxtFollowsExplicitSymlinkFileRoot(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret.conf")
	if err := os.WriteFile(secret, []byte("needle:symlink-target\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(secret, link); err != nil {
		t.Skipf("symlink: %v", err)
	}

	paths, err := discover.ListTxt(link)
	if err != nil {
		t.Fatalf("explicit symlink file root refused: %v", err)
	}
	if len(paths) != 1 || paths[0] != link {
		t.Fatalf("ListTxt = %v, want the named root [%s]", paths, link)
	}
	// The returned path reads through the link onto the target's line.
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "needle:symlink-target") {
		t.Fatalf("root does not resolve onto the referent: %q", data)
	}
}

// An empty match on a library path is usually a wrong path, so the error must
// say so and point at the likely fix instead of bare "no .zst files under X".
func TestEmptyDiscoveryMessageIsActionable(t *testing.T) {
	dir := t.TempDir()

	_, err := discover.ListZst(dir)
	if err == nil {
		t.Fatal("expected error for empty .zst dir")
	}
	msg := err.Error()
	if !strings.Contains(msg, "path may be wrong") || !strings.Contains(msg, "library is empty") ||
		!strings.Contains(msg, "sfl -od") {
		t.Fatalf("zst empty-dir error lacks the actionable hint: %s", msg)
	}

	_, err = discover.ListTxt(dir)
	if err == nil {
		t.Fatal("expected error for empty .txt dir")
	}
	msg = err.Error()
	if !strings.Contains(msg, "path may be wrong") || !strings.Contains(msg, "no matching files") {
		t.Fatalf("txt empty-dir error lacks the actionable hint: %s", msg)
	}
}

// File-root inputs: a regular file matching ext is the whole corpus; a wrong
// ext is a fatal shape error (not IsEmptyResult); non-regular existing roots
// keep the not-a-directory error.
func TestListFileRoots(t *testing.T) {
	dir := t.TempDir()

	txt := filepath.Join(dir, "logins.txt")
	mustTouch(t, txt)
	absTxt, err := filepath.Abs(txt)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := discover.ListTxt(txt)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != absTxt {
		t.Fatalf("got %v, want [%s]", paths, absTxt)
	}

	log := filepath.Join(dir, "data.log")
	mustTouch(t, log)
	if _, err := discover.ListTxt(log); err == nil || !strings.Contains(err.Error(), "is not a .txt file") {
		t.Fatalf("err = %v, want is not a .txt file", err)
	} else if discover.IsEmptyResult(err) {
		t.Fatal("wrong-ext file root must not be IsEmptyResult")
	}

	zst := filepath.Join(dir, "lib.zst")
	mustTouch(t, zst)
	absZst, err := filepath.Abs(zst)
	if err != nil {
		t.Fatal(err)
	}
	paths, err = discover.ListZst(zst)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != absZst {
		t.Fatalf("got %v, want [%s]", paths, absZst)
	}
}

func TestListTxtSinceFileRootOld(t *testing.T) {
	dir := t.TempDir()
	txt := filepath.Join(dir, "logins.txt")
	mustTouch(t, txt)
	old30 := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(txt, old30, old30); err != nil {
		t.Fatal(err)
	}

	_, err := discover.ListTxtSince(txt, time.Now().Add(-7*24*time.Hour))
	if err == nil {
		t.Fatal("expected empty-window error for old file root")
	}
	if !discover.IsEmptyResult(err) {
		t.Fatalf("err = %v; want IsEmptyResult==true", err)
	}
}

func TestListTxtSinceFileRootFresh(t *testing.T) {
	dir := t.TempDir()
	txt := filepath.Join(dir, "logins.txt")
	mustTouch(t, txt)
	absTxt, err := filepath.Abs(txt)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := discover.ListTxtSince(txt, time.Now().Add(-7*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != absTxt {
		t.Fatalf("got %v, want [%s]", paths, absTxt)
	}
}

// A -since window that matches nothing names the window in the hint, so the
// user can tell a wrong path from "everything is older than 1s".
func TestEmptySinceDiscoveryMessageNamesWindow(t *testing.T) {
	dir := t.TempDir()
	mustTouch(t, filepath.Join(dir, "old.zst"))

	_, err := discover.ListZstSince(dir, time.Now().Add(time.Hour))
	if err == nil {
		t.Fatal("expected error when nothing matches the since window")
	}
	msg := err.Error()
	if !strings.Contains(msg, "modified on/after") || !strings.Contains(msg, "older") {
		t.Fatalf("since empty-match error lacks the actionable hint: %s", msg)
	}
}
