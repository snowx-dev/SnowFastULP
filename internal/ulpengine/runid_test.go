package ulpengine

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// run id length + crockford alphabet only, opsec guarantee
func TestNewRunIDShape(t *testing.T) {
	const N = 256
	seen := make(map[string]struct{}, N)
	for i := 0; i < N; i++ {
		id, err := NewRunID()
		if err != nil {
			t.Fatal(err)
		}
		if len(id) != runIDLen {
			t.Fatalf("id %q length = %d, want %d", id, len(id), runIDLen)
		}
		for _, c := range id {
			if !strings.ContainsRune(crockfordAlphabet, c) {
				t.Fatalf("id %q contains non-alphabet char %q", id, c)
			}
		}
		seen[id] = struct{}{}
	}
	// 256 draws from 30-bit space, virtually certain to be unique
	if len(seen) < N-1 {
		t.Fatalf("got %d unique ids of %d, entropy degraded", len(seen), N)
	}
}

// opsec lock (round 17): the run stamp carries NO time-of-day — exactly
// date(8) + "_" + id, never ":" and never an HHMM(SS) suffix, regardless of
// the clock's hour/minute/second or timezone.
func TestRunStampNoTimeOfDay(t *testing.T) {
	const id = "48gsye"
	want := "20261126_" + id
	for _, tc := range []struct {
		name string
		at   time.Time
	}{
		{"afternoon CET", time.Date(2026, 11, 26, 15, 30, 42, 0, time.FixedZone("CET", 3600))},
		{"morning UTC", time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)},
		{"UTC-midnight edge", time.Date(2026, 11, 26, 23, 59, 59, 0, time.FixedZone("UTC+14", 14*3600))},
	} {
		if got := RunStamp(tc.at, id); got != want {
			t.Errorf("%s: RunStamp = %q, want %q (time-of-day leaked)", tc.name, got, want)
		}
	}
	// full-shape pin: date(8) + underscore + crockford id(6), nothing else
	shape := regexp.MustCompile(`^\d{8}_[0-9a-hjkmnp-tvwxyz]{6}$`)
	for _, got := range []string{RunStamp(time.Now(), id), RunStamp(time.Date(1999, 12, 31, 23, 0, 0, 0, time.UTC), "f0ghjk")} {
		if strings.Contains(got, ":") {
			t.Errorf("RunStamp %q contains ':'", got)
		}
		if !shape.MatchString(got) {
			t.Errorf("RunStamp %q violates date(8)+underscore+id(6) shape", got)
		}
	}
}
