package main

import (
	"github.com/snowx-dev/SnowFastULP/internal/search"
	"github.com/snowx-dev/SnowFastULP/internal/zstdframe"
)

func indexActivity(metrics *search.Metrics) *zstdframe.Activity {
	if metrics == nil {
		return nil
	}
	return &zstdframe.Activity{
		FrameScan: func(start bool) {
			if start {
				metrics.BeginFrameScan()
			} else {
				metrics.EndFrameScan()
			}
		},
		Decode: func(start bool) {
			if start {
				metrics.BeginDecode()
			} else {
				metrics.EndDecode()
			}
		},
	}
}
