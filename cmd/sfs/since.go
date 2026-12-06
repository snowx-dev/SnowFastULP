package main

import (
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/timespan"
)

// parseSince parses an age window for the -since flag, e.g. "7d", "12h",
// "90m", or a combo like "1d6h". Thin wrapper over timespan.Parse (which
// owns the day handling and the overflow bounds) so the flag layer stays
// free of parsing details.
func parseSince(s string) (time.Duration, error) {
	return timespan.Parse(s)
}
