//go:build !snowfast_bench

// Normal-build stubs for the test-only benchfatal pair (item 119 row 8):
// empty bodies, NO os.Getenv anywhere — production builds never read the
// trigger env var at all.

package main

import "github.com/snowx-dev/SnowFastULP/internal/sflog"

// benchTagged mirrors benchfatal_bench.go; false in the normal build.
const benchTagged = false

func benchFatal(phase string) {}

func benchFatalArmIngest(*sflog.Progress, <-chan struct{}) {}
