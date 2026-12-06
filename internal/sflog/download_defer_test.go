package sflog

// RED pins for the 2026-12-01 owner ruling (sfl monitor UX, still-downloading
// files): a TOP-LEVEL unit's own parse failure carries the EOF read shape —
// which is NOT io.ErrUnexpectedEOF at the zip container (the unreadable
// directory surfaces as ErrFormat, "zip: not a valid zip file") — and a unit
// whose file is still being written is DEFERRED (no issue, no UnitIssue,
// OK stays false) instead of reported, under Engine.DeferDownloads (monitor
// units only; one-shot keeps reporting).

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwaples/rardecode/v2"
	zipenc "github.com/yeka/zip"
)

// buildZipFixture writes a valid one-member credential zip and returns its
// bytes; the caller truncates.
func buildZipFixture(t *testing.T) []byte {
	t.Helper()
	p := filepath.Join(t.TempDir(), "full.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("Passwords.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("URL: https://a.example.com/\nUSER: u\nPASS: p\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// growUntil appends one junk byte to path every tick until stop closes; it
// simulates an active download so the size probe sees change.
func growUntil(t *testing.T, path string, tick time.Duration, stop <-chan struct{}) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tk := time.NewTicker(tick)
	defer tk.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tk.C:
			if _, err := f.Write([]byte{0x00}); err != nil {
				return
			}
		}
	}
}

// TestTopLevelUnitParseFailureIsEOFShape pins the exact wrapped shape of the
// observed 16:35 defect: a truncated (still-downloading) zip fails at its
// unreadable directory with zipenc.ErrFormat — errors.Is against
// io.ErrUnexpectedEOF is FALSE there — and IsEOFShape must classify it (and
// the rar/7z read shapes) as the EOF read shape so the monitor maps it to
// "read error", never "parse error". A decoy (ErrNotAnArchive) is NOT the
// EOF shape: it stays the bad-archive class.
func TestTopLevelUnitParseFailureIsEOFShape(t *testing.T) {
	raw := buildZipFixture(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "cut.zip")
	if err := os.WriteFile(src, raw[:len(raw)*6/10], 0o600); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Workers: 1}
	var iss []Issue
	e.OnIssue = func(path string, k IssueKind, err error) {
		iss = append(iss, Issue{Path: path, Kind: k, Err: err})
	}
	_, results, _ := e.Run(context.Background(), src, &bytes.Buffer{})
	if len(results) != 1 || results[0].UnitIssue == nil {
		t.Fatalf("truncated zip must stamp its unit issue: %+v", results)
	}
	ui := results[0].UnitIssue
	if ui.Kind != IssueParseError {
		t.Fatalf("unit issue kind = %v, want parse-error", ui.Kind)
	}
	if !errors.Is(ui.Err, zipenc.ErrFormat) {
		t.Fatalf("exact shape pin: err = %v, want errors.Is(zipenc.ErrFormat)", ui.Err)
	}
	if errors.Is(ui.Err, io.ErrUnexpectedEOF) {
		t.Fatalf("the truncated-zip shape must NOT be io.ErrUnexpectedEOF: %v", ui.Err)
	}
	if !IsEOFShape(ui.Err) {
		t.Fatalf("IsEOFShape must classify the real truncated-zip shape: %v", ui.Err)
	}
	for _, shape := range []error{
		io.ErrUnexpectedEOF,
		fmt.Errorf("member %s: %w", "a", rardecode.ErrDecoderOutOfData),
	} {
		if !IsEOFShape(shape) {
			t.Fatalf("IsEOFShape must classify %v as the EOF read shape", shape)
		}
	}
	if IsEOFShape(ErrNotAnArchive) {
		t.Fatalf("a decoy (not-a-real-archive) is the bad-archive class, not the EOF shape")
	}
	if IsEOFShape(nil) {
		t.Fatalf("nil is not an EOF shape")
	}
}

// TestEngineDefersStillDownloadingUnit: a monitor engine (DeferDownloads)
// whose unit file is still being written defers the failure — no issue
// reaches OnIssue, UnitIssue stays nil, and OK stays false (the loop must
// still see the unit as un-ingested). The zero-value engine (one-shot)
// records the issue unchanged.
func TestEngineDefersStillDownloadingUnit(t *testing.T) {
	old := DownloadProbeWindow
	DownloadProbeWindow = 30 * time.Millisecond
	t.Cleanup(func() { DownloadProbeWindow = old })

	run := func(deferDownloads bool) ([]SourceResult, []Issue) {
		t.Helper()
		raw := buildZipFixture(t)
		src := filepath.Join(t.TempDir(), "cut.zip")
		if err := os.WriteFile(src, raw[:len(raw)*6/10], 0o600); err != nil {
			t.Fatal(err)
		}
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			growUntil(t, src, 5*time.Millisecond, stop)
		}()
		e := &Engine{Workers: 1, DeferDownloads: deferDownloads}
		var iss []Issue
		e.OnIssue = func(path string, k IssueKind, err error) {
			iss = append(iss, Issue{Path: path, Kind: k, Err: err})
		}
		_, results, _ := e.Run(context.Background(), src, &bytes.Buffer{})
		close(stop)
		wg.Wait()
		return results, iss
	}
	results, iss := run(true)
	if len(iss) != 0 {
		t.Fatalf("a still-downloading unit must record no issue: %+v", iss)
	}
	if len(results) != 1 || results[0].UnitIssue != nil {
		t.Fatalf("a deferred unit must stamp no UnitIssue: %+v", results)
	}
	if len(results) == 1 && results[0].OK {
		t.Fatalf("a deferred unit must stay OK=false (un-ingested)")
	}
	// The Scrutizer fold (2026-12-01): the deferred result is flagged so the
	// cmd layer drops its stale candidate from the history commit, and
	// HistoryComplete=false so no seen-only row is recorded.
	if len(results) == 1 && (!results[0].DownloadDeferred || results[0].HistoryComplete) {
		t.Fatalf("a deferred unit must carry DownloadDeferred with HistoryComplete=false: %+v", results[0])
	}
	results, iss = run(false)
	if len(iss) == 0 || len(results) != 1 || results[0].UnitIssue == nil {
		t.Fatalf("one-shot (DeferDownloads off) must still record the failure: iss=%+v results=%+v", iss, results)
	}
}

// TestEngineDeferProbeStableFileStillRecords: the probe only defers ACTIVE
// growth — a stable truncated file keeps its recorded issue even under
// DeferDownloads (it streams into the issues log per the 2026-12-01 part-1
// ruling).
func TestEngineDeferProbeStableFileStillRecords(t *testing.T) {
	old := DownloadProbeWindow
	DownloadProbeWindow = 30 * time.Millisecond
	t.Cleanup(func() { DownloadProbeWindow = old })
	raw := buildZipFixture(t)
	src := filepath.Join(t.TempDir(), "cut.zip")
	if err := os.WriteFile(src, raw[:len(raw)*6/10], 0o600); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Workers: 1, DeferDownloads: true}
	var iss []Issue
	e.OnIssue = func(path string, k IssueKind, err error) {
		iss = append(iss, Issue{Path: path, Kind: k, Err: err})
	}
	_, results, _ := e.Run(context.Background(), src, &bytes.Buffer{})
	if len(iss) == 0 || len(results) != 1 || results[0].UnitIssue == nil {
		t.Fatalf("a stable truncated file must keep its recorded failure: iss=%+v results=%+v", iss, results)
	}
}
