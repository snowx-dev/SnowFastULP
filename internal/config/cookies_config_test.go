package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/snowx-dev/SnowFastULP/internal/config"
)

// [sfl] cookies is a path key: the CONFIG value resolves via
// config.ResolvePath (relative joins CWD, leading ~ expands); the CLI
// -cookies value is used verbatim by main.go. Four assertions per
// config-keys.md, one key per run.

func TestApplySFLCookiesConfigResolved(t *testing.T) {
	f := writeConfig(t, "[sfl]\ncookies = \"sub/domains.txt\"\n")
	p := ""
	if err := f.ApplySFL(config.Visited{}, config.SFLFlags{Cookies: &p}); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	want := filepath.Join(wd, "sub", "domains.txt")
	if p != want {
		t.Fatalf("cookies = %q, want the ResolvePath'd %q", p, want)
	}
}

func TestApplySFLCookiesCLIWins(t *testing.T) {
	f := writeConfig(t, "[sfl]\ncookies = \"sub/domains.txt\"\n")
	p := "cli-domains.txt"
	if err := f.ApplySFL(config.Visited{"cookies": true}, config.SFLFlags{Cookies: &p}); err != nil {
		t.Fatal(err)
	}
	if p != "cli-domains.txt" {
		t.Fatalf("visited -cookies must keep the CLI value, got %q", p)
	}
}

func TestApplySFLCookiesAbsentLeavesEmpty(t *testing.T) {
	f := writeConfig(t, "[sfl]\n")
	p := ""
	if err := f.ApplySFL(config.Visited{}, config.SFLFlags{Cookies: &p}); err != nil {
		t.Fatal(err)
	}
	if p != "" {
		t.Fatalf("absent [sfl] cookies must leave the flag empty, got %q", p)
	}
}

func TestApplySFLCookiesNilPointerNoOp(t *testing.T) {
	f := writeConfig(t, "[sfl]\ncookies = \"sub/domains.txt\"\n")
	if err := f.ApplySFL(config.Visited{}, config.SFLFlags{}); err != nil {
		t.Fatal(err)
	}
}
