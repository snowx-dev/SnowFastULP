package cliargs_test

import (
	"flag"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/cliargs"
	"github.com/snowx-dev/SnowFastULP/internal/config"
)

func TestResolveMonitor(t *testing.T) {
	const second = time.Second
	const rule = "-monitor takes a time interval; the watched folder is the input folder"
	for _, tc := range []struct {
		name  string
		argv  []string
		every time.Duration
		input string
	}{
		{"unvisited", []string{"1d"}, 0, "1d"},
		{"bare", []string{"-monitor"}, 30 * second, ""},
		{"bare after input", []string{"./dir", "-monitor"}, 30 * second, "./dir"},
		{"bare before config", []string{"-monitor", "-config", "cfg.toml", "./dir"}, 30 * second, "./dir"},
		{"bare before equals config", []string{"-monitor", "--config=cfg.toml", "./dir"}, 30 * second, "./dir"},
		{"bare before terminator", []string{"-monitor", "--", "5"}, 30 * second, "5"},
		{"seconds", []string{"-monitor", "5"}, 5 * second, ""},
		{"one second", []string{"-monitor", "1"}, second, ""},
		{"suffixed seconds", []string{"-monitor", "6s"}, 6 * second, ""},
		{"day", []string{"-monitor", "1d"}, 24 * time.Hour, ""},
		{"mixed span", []string{"-monitor", "1m30s"}, 90 * second, ""},
		{"seconds and input", []string{"-monitor", "5s", "./dir"}, 5 * second, "./dir"},
		{"duration-shaped input", []string{"-monitor", "5s", "1d"}, 5 * second, "1d"},
		{"equals duration", []string{"-monitor=5s"}, 5 * second, ""},
		{"equals seconds", []string{"-monitor=5"}, 5 * second, ""},
		{"equals true", []string{"-monitor=TRUE"}, 30 * second, ""},
		{"equals one", []string{"-monitor=1"}, 30 * second, ""},
		{"equals false", []string{"-monitor=false"}, 0, ""},
		{"equals zero", []string{"-monitor=0"}, 0, ""},
		{"last valid flag wins", []string{"-monitor", "1s", "-monitor=false"}, 0, ""},
		{"space bool refused", []string{"-monitor", "true"}, -1, ""},
		{"empty refused", []string{"-monitor="}, -1, ""},
		{"zero refused", []string{"-monitor", "0"}, -1, ""},
		{"negative refused", []string{"-monitor=-1s"}, -1, ""},
		{"overflow refused", []string{"-monitor", "9999999999999999999"}, -1, ""},
		{"path refused", []string{"-monitor", "./dir"}, -1, ""},
		{"invalid cannot be overridden", []string{"-monitor", "./dir", "-monitor=5s"}, -1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("monitor", flag.ContinueOnError)
			arg := &cliargs.MonitorInterval{Default: 30 * second}
			fs.Var(arg, "monitor", "")
			flags, pos := cliargs.SplitPositional(tc.argv, fs, "config")
			if err := fs.Parse(config.StripConfigArgv(flags)); err != nil {
				t.Fatal(err)
			}
			var wantPos []string
			if tc.input != "" {
				wantPos = []string{tc.input}
			}
			if !slices.Equal(pos, wantPos) {
				t.Fatalf("positionals = %q, want %q", pos, wantPos)
			}
			d, err := arg.Resolve()
			if tc.every < 0 {
				if err == nil || !strings.Contains(err.Error(), rule) {
					t.Fatalf("interval = %v, error = %v; want %q", d, err, rule)
				}
			} else if err != nil || d != tc.every {
				t.Fatalf("interval = %v, error = %v; want %v", d, err, tc.every)
			}
		})
	}
}
