package badge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckNoCollision(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.txt")
	if err := os.WriteFile(input, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.svg")

	// File input: same file refused, unrelated path passes.
	if err := CheckNoCollision(input, []string{input}); err == nil {
		t.Error("same file: want refusal")
	}
	if err := CheckNoCollision(other, []string{input}); err != nil {
		t.Errorf("unrelated: want pass, got %v", err)
	}
	// Directory input: anything inside it is refused.
	if err := CheckNoCollision(filepath.Join(dir, "b.svg"), []string{dir}); err == nil {
		t.Error("inside input dir: want refusal")
	}
}

// The guard refuses a badge target whose dangling final-component symlink
// refers to a protected path — os.Stat fails on the dangling link, so the
// SameFile/Stat arms can't see the referent; the Link* checks must.
func TestCheckNoCollisionDanglingSymlinkToProtectedPath(t *testing.T) {
	dir := t.TempDir()
	// Protected path not created yet (e.g. the run's -json target).
	protected := filepath.Join(dir, "out.jsonl")
	link := filepath.Join(dir, "badge.svg")
	if err := os.Symlink(protected, link); err != nil {
		t.Fatal(err)
	}
	err := CheckNoCollision(link, []string{protected})
	if err == nil {
		t.Fatal("dangling symlink to protected path: want refusal")
	}
	if !strings.Contains(err.Error(), "overlaps protected path") {
		t.Errorf("error wording: %v", err)
	}
}

// Same, for a dangling symlink pointing INSIDE a protected directory.
func TestCheckNoCollisionDanglingSymlinkInsideProtectedDir(t *testing.T) {
	dir := t.TempDir()
	protectedDir := filepath.Join(dir, "protected")
	if err := os.MkdirAll(protectedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "badge.svg")
	if err := os.Symlink(filepath.Join(protectedDir, "new.svg"), link); err != nil {
		t.Fatal(err)
	}
	err := CheckNoCollision(link, []string{protectedDir})
	if err == nil {
		t.Fatal("dangling symlink inside protected dir: want refusal")
	}
	if !strings.Contains(err.Error(), "overlaps protected directory") {
		t.Errorf("error wording: %v", err)
	}
}

// Error wording pin (contract shared with the cmd lanes).
func TestCheckNoCollisionWording(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.txt")
	if err := os.WriteFile(input, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckNoCollision(input, []string{input}); err == nil ||
		!strings.Contains(err.Error(), "overlaps protected path") {
		t.Errorf("same-file wording: %v", err)
	}
	if err := CheckNoCollision(filepath.Join(dir, "b.svg"), []string{dir}); err == nil ||
		!strings.Contains(err.Error(), "overlaps protected directory") {
		t.Errorf("inside-dir wording: %v", err)
	}
}

// A badge target spelling with a leading ~ resolves under the user's home,
// like every other filesystem config value; a mid-path ~ stays verbatim.
func TestResolveWriteTargetTilde(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	if got := ResolveWriteTarget("~/badges/", "sfu", ""); got != filepath.Join(home, "badges", "badge-sfu.png") {
		t.Errorf("trailing-sep tilde: %q", got)
	}
	if got := ResolveWriteTarget("~", "sfl", ""); got != filepath.Join(home, "badge-sfl.png") {
		t.Errorf("bare tilde: %q", got)
	}
	// Mid-path ~ is verbatim (no user named ~foo support).
	if got := ResolveWriteTarget(filepath.Join(home, "~foo", "x.svg"), "sfs", ""); got != filepath.Join(home, "~foo", "x.svg") {
		t.Errorf("mid-path tilde: %q", got)
	}
}

// Empty stamp = legacy badge-<tool>.png name (pre-stamp guard calls and
// test injections); a non-empty stamp names badge-<tool>-<stamp>.png so
// two runs into the same directory never overwrite each other.
func TestResolveWriteTargetStamp(t *testing.T) {
	dir := t.TempDir()
	stamp := "20261124_aB3xY9"
	if got := ResolveWriteTarget(dir+"/", "sfu", stamp); got != filepath.Join(dir, "badge-sfu-"+stamp+".png") {
		t.Errorf("trailing sep stamped: %q", got)
	}
	if got := ResolveWriteTarget(dir, "sfl", stamp); got != filepath.Join(dir, "badge-sfl-"+stamp+".png") {
		t.Errorf("existing dir stamped: %q", got)
	}
	// The stamp never touches an explicit file target.
	want := filepath.Join(dir, "x.svg")
	if got := ResolveWriteTarget(want, "sfs", stamp); got != want {
		t.Errorf("file path must stay verbatim: %q", got)
	}
	// Explicit file target with an EMPTY stamp: legacy name applies to the
	// dir-hint arms only, file paths resolve verbatim either way.
	if got := ResolveWriteTarget(want, "sfs", ""); got != want {
		t.Errorf("file path (empty stamp): %q", got)
	}
}

func TestResolveWriteTargetDirHint(t *testing.T) {
	dir := t.TempDir()
	// trailing / → <dir>/badge-sfu.png (PNG is the default export);
	// empty stamp = the legacy name (pre-stamp guard calls, test injections)
	if got := ResolveWriteTarget(dir+"/", "sfu", ""); got != filepath.Join(dir, "badge-sfu.png") {
		t.Errorf("trailing sep: %q", got)
	}
	// existing dir → same rule
	if got := ResolveWriteTarget(dir, "sfl", ""); got != filepath.Join(dir, "badge-sfl.png") {
		t.Errorf("existing dir: %q", got)
	}
	// plain file path verbatim
	want := filepath.Join(dir, "x.svg")
	if got := ResolveWriteTarget(want, "sfs", ""); got != want {
		t.Errorf("file path: %q", got)
	}
}
