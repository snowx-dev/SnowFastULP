package config_test

// RED-first pins for the badge-config-bool round (item 25). Each test fails
// at dev tip 6a5579c exactly for its criterion — a TOML `badge = true` /
// `badge = false` cannot decode into the string-only config field — and
// greens once [sfu]/[sfl] badge is a bool with badge_dir support.
//
// Sandbox: every fixture lives in t.TempDir(); the owner's real config and
// Library are never touched.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/cliargs"
	"github.com/snowx-dev/SnowFastULP/internal/config"
)

// writeBadgeConfig loads a config body through the real loader so decode
// errors surface like they do for the owner.
func writeBadgeConfig(t *testing.T, body string) config.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "badge-bool.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := config.Load(path, true)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// (a) badge = true with no badge_dir enables the badge with the CLI-run
// default target: auto-named badge-<tool>-<stamp>.png in the CWD.
func TestBadgeBoolEnablesCWDDefault(t *testing.T) {
	for _, section := range []struct {
		name  string
		apply func(config.File, config.Visited, *cliargs.BadgeTarget) error
	}{
		{"sfu", func(f config.File, v config.Visited, b *cliargs.BadgeTarget) error {
			return f.ApplySFU(v, config.SFUFlags{Badge: b})
		}},
		{"sfl", func(f config.File, v config.Visited, b *cliargs.BadgeTarget) error {
			return f.ApplySFL(v, config.SFLFlags{Badge: b})
		}},
	} {
		t.Run(section.name, func(t *testing.T) {
			sec := "[" + section.name + "]\nbadge = true\n"
			f := writeBadgeConfig(t, sec)
			badge := &cliargs.BadgeTarget{}
			if err := section.apply(f, config.Visited{}, badge); err != nil {
				t.Fatal(err)
			}
			if !badge.On {
				t.Fatalf("[%s] badge = true must enable the badge, got off", section.name)
			}
			if badge.Path != "." {
				t.Fatalf("[%s] badge = true target = %q, want the CWD default \".\"", section.name, badge.Path)
			}
		})
	}
}

// (b) badge_dir pointing at an existing directory dir-hints the target so
// resolveWritePath auto-names badge-<tool>-<stamp>.png inside it.
func TestBadgeDirExistingDirAutoNames(t *testing.T) {
	dir := t.TempDir()
	body := "[sfu]\nbadge = true\nbadge_dir = \"" + filepath.ToSlash(dir) + "\"\n"
	f := writeBadgeConfig(t, body)
	badge := &cliargs.BadgeTarget{}
	if err := f.ApplySFU(config.Visited{}, config.SFUFlags{Badge: badge}); err != nil {
		t.Fatal(err)
	}
	if !badge.On {
		t.Fatal("badge = true with badge_dir must enable the badge")
	}
	want := filepath.Clean(dir) + string(os.PathSeparator)
	if badge.Path != want {
		t.Fatalf("badge_dir %q target = %q, want the dir-hint %q", dir, badge.Path, want)
	}
}

// (b, tilde) a home-relative badge_dir dir-hints with the user's spelling
// kept verbatim (the badge writer's expandTilde stays the resolution
// authority), and the ~ probe itself must expand: an existing FILE under
// home falls back to the CWD default, which only happens when the probe
// really Stat'ed the expanded path.
func TestBadgeDirTildeProbe(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "badges")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f := writeBadgeConfig(t, "[sfl]\nbadge = true\nbadge_dir = \"~/badges\"\n")
	badge := &cliargs.BadgeTarget{}
	if err := f.ApplySFL(config.Visited{}, config.SFLFlags{Badge: badge}); err != nil {
		t.Fatal(err)
	}
	if badge.Path != "~/badges"+string(os.PathSeparator) {
		t.Fatalf("badge_dir \"~/badges\" target = %q, want the verbatim dir-hint", badge.Path)
	}

	file := filepath.Join(home, "not-a-dir.png")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	f2 := writeBadgeConfig(t, "[sfl]\nbadge = true\nbadge_dir = \"~/not-a-dir.png\"\n")
	badge2 := &cliargs.BadgeTarget{}
	if err := f2.ApplySFL(config.Visited{}, config.SFLFlags{Badge: badge2}); err != nil {
		t.Fatal(err)
	}
	if badge2.Path != "." {
		t.Fatalf("tilde badge_dir pointing at an existing file = %q, want CWD default \".\"", badge2.Path)
	}
}

// (c) badge_dir set to an existing FILE falls back to the CLI-run default:
// auto-named PNG in the CWD, never the file path as a badge filename.
func TestBadgeDirExistingFileFallsBackToCWD(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "not-a-dir.png")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	body := "[sfu]\nbadge = true\nbadge_dir = \"" + filepath.ToSlash(file) + "\"\n"
	f := writeBadgeConfig(t, body)
	badge := &cliargs.BadgeTarget{}
	if err := f.ApplySFU(config.Visited{}, config.SFUFlags{Badge: badge}); err != nil {
		t.Fatal(err)
	}
	if !badge.On {
		t.Fatal("badge = true with a file badge_dir must still enable the badge")
	}
	if badge.Path != "." {
		t.Fatalf("file badge_dir target = %q, want the CWD default \".\"", badge.Path)
	}
}

// (d) badge = false and absent badge write nothing: the target stays off in
// both arms, and an explicit false must not fall back to badge_dir.
func TestBadgeFalseAndAbsentWriteNothing(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{
		"[sfl]\nbadge = false\nbadge_dir = \"" + filepath.ToSlash(dir) + "\"\n",
		"[sfl]\nbadge_dir = \"" + filepath.ToSlash(dir) + "\"\n",
	} {
		f := writeBadgeConfig(t, body)
		badge := &cliargs.BadgeTarget{}
		if err := f.ApplySFL(config.Visited{}, config.SFLFlags{Badge: badge}); err != nil {
			t.Fatal(err)
		}
		if badge.On || badge.Path != "" {
			t.Fatalf("badge off must leave the target off, got On=%v Path=%q (body %q)",
				badge.On, badge.Path, body)
		}
	}
}

// CLI precedence: an explicit -badge on the command line suppresses BOTH
// badge and badge_dir from the config (existing precedence shape).
func TestBadgeBoolCLIWinsOverBadgeDir(t *testing.T) {
	dir := t.TempDir()
	body := "[sfu]\nbadge = true\nbadge_dir = \"" + filepath.ToSlash(dir) + "\"\n"
	f := writeBadgeConfig(t, body)
	badge := &cliargs.BadgeTarget{}
	if err := f.ApplySFU(config.Visited{"badge": true}, config.SFUFlags{Badge: badge}); err != nil {
		t.Fatal(err)
	}
	if badge.On || badge.Path != "" {
		t.Fatalf("visited -badge must suppress the config pull, got On=%v Path=%q", badge.On, badge.Path)
	}
}

// A badge_dir carrying a trailing separator already stays a dir-hint (no
// double separator, no fallback), and a nonexistent plain badge_dir
// dir-hints too — the owner's key names a directory, badge.Write creates
// missing parents.
func TestBadgeDirHintSpellingArms(t *testing.T) {
	dir := t.TempDir()
	body := "[sfl]\nbadge = true\nbadge_dir = \"" + filepath.ToSlash(dir) + "/\"\n"
	f := writeBadgeConfig(t, body)
	badge := &cliargs.BadgeTarget{}
	if err := f.ApplySFL(config.Visited{}, config.SFLFlags{Badge: badge}); err != nil {
		t.Fatal(err)
	}
	want := filepath.Clean(dir) + string(os.PathSeparator)
	if badge.Path != want {
		t.Fatalf("trailing-sep badge_dir target = %q, want %q", badge.Path, want)
	}

	nonexistent := filepath.Join(dir, "made-later")
	body2 := "[sfu]\nbadge = true\nbadge_dir = \"" + filepath.ToSlash(nonexistent) + "\"\n"
	f2 := writeBadgeConfig(t, body2)
	badge2 := &cliargs.BadgeTarget{}
	if err := f2.ApplySFU(config.Visited{}, config.SFUFlags{Badge: badge2}); err != nil {
		t.Fatal(err)
	}
	want2 := filepath.Clean(nonexistent) + string(os.PathSeparator)
	if !badge2.On || badge2.Path != want2 {
		t.Fatalf("nonexistent badge_dir target = On=%v %q, want the dir-hint %q",
			badge2.On, badge2.Path, want2)
	}
}

// (c, E6) a badge_dir that Stat's unreadable (parent chmod 000) falls back
// silently to the CWD default — a badge misconfig must never abort the run
// at config load (the badge write contract is non-fatal).
func TestBadgeDirStatErrorFallsBackToCWD(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skipf("running as root: permission checks are bypassed")
	}
	dir := t.TempDir()
	noAccess := filepath.Join(dir, "noaccess")
	if err := os.Mkdir(noAccess, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(noAccess, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(noAccess, 0o755) })
	body := "[sfu]\nbadge = true\nbadge_dir = \"" + filepath.ToSlash(filepath.Join(noAccess, "sub")) + "\"\n"
	f := writeBadgeConfig(t, body)
	badge := &cliargs.BadgeTarget{}
	if err := f.ApplySFU(config.Visited{}, config.SFUFlags{Badge: badge}); err != nil {
		t.Fatalf("an unreadable badge_dir must fall back silently, got: %v", err)
	}
	if !badge.On || badge.Path != "." {
		t.Fatalf("unreadable badge_dir = On=%v %q, want the CWD default \".\"", badge.On, badge.Path)
	}
}

// sfs parity: [sfs] badge keeps its string shape (owner scoped sfu & sfl);
// a bool there still errors on decode.
func TestBadgeSFSStaysString(t *testing.T) {
	f := writeBadgeConfig(t, "[sfs]\nbadge = \"sfs-badge.png\"\n")
	badge := &cliargs.BadgeTarget{}
	if err := f.ApplySFS(config.Visited{}, config.SFSFlags{Badge: badge}); err != nil {
		t.Fatal(err)
	}
	if badge.String() != "sfs-badge.png" {
		t.Fatalf("[sfs] badge = %q, want verbatim string pass-through", badge.String())
	}
}

// The effective target always dir-hints or is the CWD default: it must never
// be a plain file path, so the end-of-run write auto-names the PNG.
func TestBadgeBoolTargetsAreDirHintedOrCWD(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "badges")
	body := "[sfl]\nbadge = true\nbadge_dir = \"" + filepath.ToSlash(sub) + "\"\n"
	f := writeBadgeConfig(t, body)
	badge := &cliargs.BadgeTarget{}
	if err := f.ApplySFL(config.Visited{}, config.SFLFlags{Badge: badge}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(badge.Path, string(os.PathSeparator)) {
		t.Fatalf("badge_dir target %q must end in a separator (dir-hint)", badge.Path)
	}
}
