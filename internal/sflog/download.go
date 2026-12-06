package sflog

// Still-downloading deferral and EOF-shape classification (2026-12-01 owner
// ruling, sfl monitor UX): monitor units whose file is still being written
// are DEFERRED — not failed — and a truncated container's read failure
// classifies as the EOF read shape, never "parse error".

import (
	"errors"
	"io"
	"os"
	"time"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
	zipenc "github.com/yeka/zip"
)

// DownloadProbeWindow is how long a still-downloading probe watches a file
// for a size change. Var so tests shrink it; production runs the default.
var DownloadProbeWindow = 250 * time.Millisecond

// StillDownloading reports whether path's size CHANGES across the probe
// window — the behavioral "still downloading" signal (owner ruling:
// solve the UX, not download detection). A file not written within twice
// the window (stale mtime) is decided without the sleep — a paused
// download reads as stable here; that residual rides the structural gate
// + stability timer and is documented, not solved.
func StillDownloading(path string, watch time.Duration) bool {
	s1, err := os.Stat(path)
	if err != nil {
		return false // vanished: not our signal
	}
	if time.Since(s1.ModTime()) > 2*watch {
		return false
	}
	time.Sleep(watch)
	s2, err := os.Stat(path)
	if err != nil {
		return false
	}
	return s2.Size() != s1.Size()
}

// StillDownloadingSince is the monitor loop's probe against the unit's
// approved size snapshot: any size different from approved already proves
// the file changed during its run; otherwise it watches across watch.
func StillDownloadingSince(path string, approved int64, watch time.Duration) bool {
	if s, err := os.Stat(path); err != nil {
		return false
	} else if s.Size() != approved {
		return true
	}
	return StillDownloading(path, watch)
}

// IsEOFShape reports whether err is the truncated/corrupt-container read
// shape. A truncated download rarely surfaces as io.ErrUnexpectedEOF: the
// zip container dies at its unreadable directory ("zip: not a valid zip
// file" — ErrFormat), a cut RAR member as ErrDecoderOutOfData, a cut 7z as
// a sevenzip.ReadError. The monitor maps the shape to its read-error reason
// (2026-12-01 owner ruling) instead of "parse error".
func IsEOFShape(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, zipenc.ErrFormat) ||
		errors.Is(err, rardecode.ErrDecoderOutOfData) {
		return true
	}
	var readErr *sevenzip.ReadError
	return errors.As(err, &readErr)
}

// unitParse marks a TOP-LEVEL unit's own parse failure — stamped at the same
// sites that build SourceResult.UnitIssue — so the issues stream can stream
// it while per-credential gate rejects (the same kind on a plain top-level
// path) stay debug-only (2026-12-01 owner ruling). It delegates Error and
// Unwrap, so detail text and errors.Is chains are unchanged.
type unitParse struct{ error }

func (u unitParse) Unwrap() error { return u.error }

// IsUnitParse reports whether err is a top-level unit's own parse failure
// (the UnitIssue taxonomy), as opposed to a per-credential/parse-quality
// reject.
func IsUnitParse(err error) bool {
	var up unitParse
	return errors.As(err, &up)
}
