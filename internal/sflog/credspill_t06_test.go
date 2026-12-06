package sflog

import (
	"errors"
	"io"
	"os"
	"reflect"
	"testing"
)

func TestCredSinkReplayEmptyMemoryAndSpill(t *testing.T) {
	for _, spill := range []bool{false, true} {
		t.Run(map[bool]string{false: "memory", true: "empty-spill"}[spill], func(t *testing.T) {
			sink := newCredSink(t.TempDir(), "source-id")
			if spill {
				if err := sink.spill(); err != nil {
					t.Fatal(err)
				}
			}
			var got []Credential
			if err := sink.replay(func(c Credential) error {
				got = append(got, c)
				return nil
			}); err != nil {
				t.Fatalf("replay empty sink: %v", err)
			}
			if len(got) != 0 {
				t.Fatalf("empty sink replayed %d records: %+v", len(got), got)
			}
			sink.discard()
		})
	}
}

func TestCredSinkReplayTruncatedSpillRecord(t *testing.T) {
	sink := newCredSink(t.TempDir(), "source-id")
	defer sink.discard()
	want := Credential{URL: "https://example.com/" + string(make([]byte, credSinkMemCap)), Username: "alice", Password: "p:a:ss"}
	if err := sink.add(want); err != nil {
		t.Fatal(err)
	}
	if !sink.spilled || sink.f == nil {
		t.Fatal("large record did not enter spill path")
	}
	if err := sink.bw.Flush(); err != nil {
		t.Fatal(err)
	}
	info, err := sink.f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() < 2 {
		t.Fatalf("spill record unexpectedly short: %d bytes", info.Size())
	}
	if err := os.Truncate(sink.f.Name(), info.Size()-1); err != nil {
		t.Fatal(err)
	}
	var got []Credential
	err = sink.replay(func(c Credential) error {
		got = append(got, c)
		return nil
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("replay truncated record error = %v, want io.ErrUnexpectedEOF", err)
	}
	if len(got) != 0 {
		t.Fatalf("truncated record was emitted as corrupt metadata: %+v", got)
	}
}

// F7 pins (converted from the post-review probe): only a zero-byte read at a
// record boundary is a clean end; a partial 12-byte header is a truncated
// record and surfaces io.ErrUnexpectedEOF, with the records before the
// truncation still replayed.
func TestCredSinkReplayPartialHeaderIsTruncation(t *testing.T) {
	sink := newCredSink(t.TempDir(), "source-id")
	defer sink.discard()
	if err := sink.spill(); err != nil {
		t.Fatal(err)
	}
	a := Credential{URL: "https://a.example", Username: "u", Password: "p"}
	b := Credential{URL: "https://b.example", Username: "u", Password: "p"}
	for _, c := range []Credential{a, b} {
		if err := sink.add(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.bw.Flush(); err != nil {
		t.Fatal(err)
	}
	// Truncate into the second record's header: 4 of its 12 bytes remain.
	recLen := int64(12 + len(a.URL) + len(a.Username) + len(a.Password))
	if err := sink.f.Truncate(recLen + 4); err != nil {
		t.Fatal(err)
	}
	var got []Credential
	err := sink.replay(func(c Credential) error {
		got = append(got, c)
		return nil
	})
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("partial-header replay error = %v, want io.ErrUnexpectedEOF", err)
	}
	if len(got) != 1 || got[0].URL != a.URL {
		t.Fatalf("records before the truncation = %+v, want just the first", got)
	}
}

// The clean counterpart: a spill ending exactly at a record boundary
// (zero-byte EOF after the last full record) replays everything with no
// error.
func TestCredSinkReplayCleanBoundaryAfterFullRecords(t *testing.T) {
	sink := newCredSink(t.TempDir(), "source-id")
	defer sink.discard()
	if err := sink.spill(); err != nil {
		t.Fatal(err)
	}
	want := []Credential{
		{URL: "https://a.example", Username: "u", Password: "p"},
		{URL: "https://b.example", Username: "v", Password: "q"},
	}
	for _, c := range want {
		if err := sink.add(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.bw.Flush(); err != nil {
		t.Fatal(err)
	}
	var got []Credential
	if err := sink.replay(func(c Credential) error {
		got = append(got, c)
		return nil
	}); err != nil {
		t.Fatalf("clean-boundary replay error = %v, want nil", err)
	}
	if len(got) != len(want) {
		t.Fatalf("replayed %d records, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].URL != want[i].URL || got[i].Source != "source-id" {
			t.Fatalf("record[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCredSinkReplayMemoryToSpillPreservesOrderAndMetadata(t *testing.T) {
	sink := newCredSink(t.TempDir(), "source-id")
	defer sink.discard()
	want := []Credential{
		{URL: "https://first.example", Username: "first", Password: "one"},
		{URL: "https://large.example/" + string(make([]byte, credSinkMemCap)), Username: "second", Password: "two:three"},
		{URL: "https://last.example", Username: "last", Password: "four"},
	}
	for _, c := range want {
		if err := sink.add(c); err != nil {
			t.Fatal(err)
		}
	}
	var got []Credential
	if err := sink.replay(func(c Credential) error {
		got = append(got, c)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i := range want {
		want[i].Source = "source-id"
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replay = %+v, want ordered records %+v", got, want)
	}
}
