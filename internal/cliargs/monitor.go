package cliargs

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/timespan"
)

// MonitorInterval is the optional -monitor flag value. Resolve validates it
// separately so callers can keep their config-merge order.
type MonitorInterval struct {
	Default  time.Duration
	interval time.Duration
	err      error
}

func (v *MonitorInterval) String() string { return v.interval.String() }

func (*MonitorInterval) BareFlagValue() string { return "true" }

func (v *MonitorInterval) Set(s string) error {
	if v.err != nil {
		return nil // Do not let a later valid flag hide an invalid interval.
	}
	// SplitPositional marks space-form values with a leading space, so
	// legacy Go bool spellings are recognized only in equals form.
	if on, err := strconv.ParseBool(s); err == nil {
		v.interval = 0
		if on {
			v.interval = v.Default
		}
		return nil
	}
	s = strings.TrimSpace(s)
	if s != "" && strings.Trim(s, "0123456789") == "" {
		s += "s"
	}
	if d, err := timespan.Parse(s); err == nil && d > 0 {
		v.interval = d
	} else {
		v.err = errors.New("-monitor takes a time interval; the watched folder is the input folder")
	}
	return nil
}

// Resolve returns zero when unvisited or explicitly disabled.
func (v *MonitorInterval) Resolve() (time.Duration, error) { return v.interval, v.err }
