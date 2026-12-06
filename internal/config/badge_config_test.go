package config_test

// Config-badge merge pins. Since the badge-config-bool round, [sfu] badge
// and [sfl] badge are BOOLS (true enables; false/absent off) with an
// optional badge_dir directory key; [sfs] badge stays a verbatim string
// (owner scoped sfu & sfl only). The resolution arms and dir-hint spelling
// pins live in badge_bool_config_test.go; this file keeps the canonical
// pull/precedence/absent/nil-safety matrix.

import (
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/cliargs"
	"github.com/snowx-dev/SnowFastULP/internal/config"
)

func TestApplyBadgePull(t *testing.T) {
	f := writeConfig(t, "[sfu]\nbadge = true\n\n[sfs]\nbadge = \"sfs-badge.svg\"\n\n[sfl]\nbadge = true\n")
	sfuBadge, sfsBadge, sflBadge := &cliargs.BadgeTarget{}, &cliargs.BadgeTarget{}, &cliargs.BadgeTarget{}
	if err := f.ApplySFU(config.Visited{}, config.SFUFlags{Badge: sfuBadge}); err != nil {
		t.Fatal(err)
	}
	if !sfuBadge.On || sfuBadge.Path != "." {
		t.Fatalf("[sfu] badge = true must enable the CWD default, got On=%v Path=%q", sfuBadge.On, sfuBadge.Path)
	}
	if err := f.ApplySFS(config.Visited{}, config.SFSFlags{Badge: sfsBadge}); err != nil {
		t.Fatal(err)
	}
	if sfsBadge.String() != "sfs-badge.svg" {
		t.Fatalf("[sfs] badge = %q, want sfs-badge.svg (verbatim string)", sfsBadge.String())
	}
	if err := f.ApplySFL(config.Visited{}, config.SFLFlags{Badge: sflBadge}); err != nil {
		t.Fatal(err)
	}
	if !sflBadge.On || sflBadge.Path != "." {
		t.Fatalf("[sfl] badge = true must enable the CWD default, got On=%v Path=%q", sflBadge.On, sflBadge.Path)
	}
}

func TestApplyBadgeCLIWins(t *testing.T) {
	f := writeConfig(t, "[sfu]\nbadge = true\nbadge_dir = \"cfg-dir\"\n\n[sfs]\nbadge = \"cfg.svg\"\n\n[sfl]\nbadge = true\nbadge_dir = \"cfg-dir\"\n")
	sfuBadge, sfsBadge, sflBadge := &cliargs.BadgeTarget{}, &cliargs.BadgeTarget{}, &cliargs.BadgeTarget{}
	if err := f.ApplySFU(config.Visited{"badge": true}, config.SFUFlags{Badge: sfuBadge}); err != nil {
		t.Fatal(err)
	}
	if sfuBadge.String() != "" {
		t.Fatalf("explicit -badge must suppress the [sfu] badge/badge_dir pull, got %q", sfuBadge.String())
	}
	if err := f.ApplySFS(config.Visited{"badge": true}, config.SFSFlags{Badge: sfsBadge}); err != nil {
		t.Fatal(err)
	}
	if sfsBadge.String() != "" {
		t.Fatalf("explicit -badge must suppress the [sfs] pull, got %q", sfsBadge.String())
	}
	if err := f.ApplySFL(config.Visited{"badge": true}, config.SFLFlags{Badge: sflBadge}); err != nil {
		t.Fatal(err)
	}
	if sflBadge.String() != "" {
		t.Fatalf("explicit -badge must suppress the [sfl] badge/badge_dir pull, got %q", sflBadge.String())
	}
}

func TestApplyBadgeAbsentIsEmpty(t *testing.T) {
	f := writeConfig(t, "[sfu]\n\n[sfs]\n\n[sfl]\n")
	sfuBadge, sfsBadge, sflBadge := &cliargs.BadgeTarget{}, &cliargs.BadgeTarget{}, &cliargs.BadgeTarget{}
	if err := f.ApplySFU(config.Visited{}, config.SFUFlags{Badge: sfuBadge}); err != nil {
		t.Fatal(err)
	}
	if sfuBadge.String() != "" {
		t.Fatalf("absent [sfu] badge must leave the value empty, got %q", sfuBadge.String())
	}
	if err := f.ApplySFS(config.Visited{}, config.SFSFlags{Badge: sfsBadge}); err != nil {
		t.Fatal(err)
	}
	if sfsBadge.String() != "" {
		t.Fatalf("absent [sfs] badge must leave the value empty, got %q", sfsBadge.String())
	}
	if err := f.ApplySFL(config.Visited{}, config.SFLFlags{Badge: sflBadge}); err != nil {
		t.Fatal(err)
	}
	if sflBadge.String() != "" {
		t.Fatalf("absent [sfl] badge must leave the value empty, got %q", sflBadge.String())
	}
}

func TestApplyBadgeNilPointerSafe(t *testing.T) {
	f := writeConfig(t, "[sfu]\nbadge = true\nbadge_dir = \"b\"\n\n[sfs]\nbadge = \"b.svg\"\n\n[sfl]\nbadge = true\nbadge_dir = \"b\"\n")
	if err := f.ApplySFU(config.Visited{}, config.SFUFlags{}); err != nil {
		t.Fatal(err)
	}
	if err := f.ApplySFS(config.Visited{}, config.SFSFlags{}); err != nil {
		t.Fatal(err)
	}
	if err := f.ApplySFL(config.Visited{}, config.SFLFlags{}); err != nil {
		t.Fatal(err)
	}
}
