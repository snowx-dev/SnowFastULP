package sflog

import (
	"strings"

	"github.com/snowx-dev/SnowFastULP/internal/history"
)

type Credential struct {
	URL      string
	Username string
	Password string
	Source   string
}

type AmbiguityCounts struct {
	Total          int
	PathOrPassword int
	PortOrLogin    int
}

type WriteStats struct {
	Seen       int
	Emitted    int
	Duplicates int
}

// IssueKind categorises a per-source problem surfaced in the final summary.
type IssueKind int

const (
	IssuePasswordNotFound IssueKind = iota
	IssueParseError
	IssueOpenError
	// IssueReadError marks a source (a loose file or an archive member) that
	// could not be fully read. The source may still parse, but its content
	// was not fully verified, so -del keeps it.
	IssueReadError
	IssueNoULP
	// IssueMissingVolume marks a multi-volume RAR continuation part (e.g.
	// name.part2.rar) whose first volume (name.part1.rar) was not present, so
	// the set cannot be opened. Surfaced as a skip, not a failure.
	IssueMissingVolume
	// IssueEnvCopy marks a Telegram tdata (or other -env dir) copy/promote
	// failure. The source parsed; -del must keep it because the dest tree
	// did not land.
	IssueEnvCopy
	// IssueMixedFormat marks a credential source that contained BOTH labeled
	// Key: value blocks and valid label-less url:user:password lines. Labeled
	// precedence is kept (output unchanged), but the discarded colon lines
	// are reported as a parse-quality issue; they do not block history
	// completion (2026-09-30 user decision).
	IssueMixedFormat
	// IssueCookieCopy marks a -cookies sidecar member that could not be read
	// or parsed (open/CRC/read failure). The cookie class is isolated: the
	// source still records and -del keeps it, like IssueEnvCopy.
	IssueCookieCopy
	// IssueCookieParse marks a readable -cookies member whose TSV rows were
	// dropped as malformed (wrong column count). Parse-quality like
	// IssueMixedFormat: reported per member, never blocks history or -del,
	// and never inflates the parse-error counters (R2-F1 isolation).
	IssueCookieParse
	// IssueLineTooLong marks a loose source that contained line(s) over the
	// scanner cap (maxScanLineLen), which are SKIPPED and counted — the
	// source continues with its good data (done-with-warning, C-03), but the
	// skipped lines are data loss, so the source is NOT fully processed:
	// HistoryComplete stays false, no history row is recorded, and -del
	// never authorizes it (fail-safe: only fully-processed sources stay
	// delete-eligible; the source is retried under -history instead).
	IssueLineTooLong
	// IssueHistoryDisabled marks a run whose history database could not be
	// opened (corrupt or read-only). The run FAILS OPEN (owner contract): it
	// continues with history disabled for its whole lifetime (PER-RUN — no
	// dedup against history, no record) and the database file itself is
	// never touched. This is a run-level row written by the cmd layer, never
	// an engine per-source result.
	IssueHistoryDisabled
	// IssueDanglingSymlink marks an input-dir entry that is a symlink to a
	// nonexistent target. The run skips it (fail-open class): other files
	// ingest, and the run reports the drop. Run-level row, cmd-layer only.
	IssueDanglingSymlink
)

// String returns a stable, log-friendly slug for the issue kind.
func (k IssueKind) String() string {
	switch k {
	case IssuePasswordNotFound:
		return "password-not-found"
	case IssueParseError:
		return "parse-error"
	case IssueOpenError:
		return "open-error"
	case IssueReadError:
		return "read-error"
	case IssueNoULP:
		return "no-ulp"
	case IssueMissingVolume:
		return "missing-volume"
	case IssueEnvCopy:
		return "env-copy"
	case IssueMixedFormat:
		return "mixed-format"
	case IssueCookieCopy:
		return "cookie-copy"
	case IssueCookieParse:
		return "cookie-parse"
	case IssueLineTooLong:
		return "line-too-long"
	case IssueHistoryDisabled:
		return "history-disabled"
	case IssueDanglingSymlink:
		return "dangling-symlink"
	default:
		return "unknown"
	}
}

// IsNestedDisplay reports whether a display path is an outer!member archive
// nesting (the archive layer's own convention: ec.display+"!"+member, built
// throughout archive.go) rather than a plain file name that merely contains
// "!". The marker must sit between a container and its member: either the
// member side carries its own path separator (dir/file members), or the
// container side is itself a slashed path whose final name carries the
// archive extension the marker follows. A bare extensionless container with
// a root member ("outer!member") cannot be told apart lexically from a file
// literally named that way — it classifies as top-level (a suppression miss
// in the issues stream, never the reverse), and a top-level "Hello!.txt"
// classifies as top-level, not nested.
func IsNestedDisplay(path string) bool {
	i := strings.IndexByte(path, '!')
	if i <= 0 || i == len(path)-1 {
		return false
	}
	outer, member := path[:i], path[i+1:]
	if strings.ContainsAny(member, "/\\") {
		return true
	}
	sep := strings.LastIndexAny(outer, "/\\")
	return strings.Contains(outer[sep+1:], ".")
}

// Issue records a single non-fatal problem tied to a source path so the
// summary can tell the analyst exactly what was skipped and why.
type Issue struct {
	Path string
	Kind IssueKind
	Err  error
}

// SourceResult reports the parse outcome for one discovered source (a loose
// credential file or an archive). Callers use it to decide -del eligibility.
type SourceResult struct {
	Path      string
	IsArchive bool
	OK        bool
	// HadIssue is set when the source parsed without a fatal error but recorded
	// an isolated problem (e.g. a nested archive whose password was not found,
	// or parse-quality rejects/mixed-format discards). Exit classification
	// (cmd/sfl) clears a yielding run's parse-quality HadIssue — issue-log
	// noise under the 2026-11-29 "if data came in it's good" lock — but never
	// a storage one.
	HadIssue bool
	// HadStorageIssue marks extraction/storage problems (open/read/password/
	// missing-volume, env-copy, cookie-copy) as opposed to parse-quality
	// outcomes (parse rejects, mixed format, no ULP). A yielding run clears
	// only parse-quality HadIssue; storage issues keep the source failed.
	HadStorageIssue bool
	// HistoryComplete records whether the source was fully extracted and read.
	// Parse-quality outcomes (gate rejects, mixed-format discards) count as
	// complete since 2026-09-30 — rejected lines are deterministic — and so do
	// extraction failures (open/read/password/missing-volume/env-copy): failed
	// sources are recorded complete and are NOT retried under -history (the
	// same decision; see cmd/sfl/main.go commitHistory). Only interrupted runs
	// record nothing. A fully-read source with no credentials is complete
	// even though HadIssue is true. The one exception is the C-03
	// partially-processed loose source (over-cap lines skipped): data was
	// lost non-deterministically, so HistoryComplete stays false — no history
	// row, no -del authorization, and a -history rerun retries the source
	// (the library dedups the re-ingest).
	HistoryComplete  bool
	HistoryCandidate history.Candidate
	HistoryHit       bool
	// ScanID is the source's on-disk identity captured at scan time (07.6):
	// post-run deletion re-captures and refuses a group whose identity
	// changed. Zero when not captured — never triggers the refusal.
	ScanID SourceID
	// UnitIssue is the typed issue the SOURCE UNIT itself hit (password
	// miss, undecodable/bad archive, open/read failure, missing volume, no
	// ULP) — as opposed to member/nested/row-level issues inside its
	// extraction, which stay debug/issue-log noise. Set only by the
	// engine's own unit-level classification sites; nil for units whose
	// issues were all member/nested/row-level (2026-11-30 monitor run-
	// status UX: only these may color a run row orange).
	UnitIssue *Issue
	// DownloadDeferred marks a source whose failure the engine deferred as
	// a still-downloading partial (2026-12-01 owner ruling): its stale
	// prepare-time candidate must NOT ride the history commit's validation
	// (the file changed mid-run; validating it would abort the whole run's
	// commit and strand healthy siblings as 'history error'), and
	// HistoryComplete is false so no seen-only row is recorded. The unit's
	// re-approval happens next poll.
	DownloadDeferred bool
	// AllGateRejected marks the M01-equivalent lane (owner ruling 2
	// harmonize, 2026-12-01): the parse ran and every discovered line was
	// gate-rejected — the source records rejected-seen, never completed.
	AllGateRejected bool
}

// SourceID captures the on-disk identity of a source at scan time (device +
// inode on Unix; volume serial + file index on Windows) so post-run deletion
// (cmd/sfl -del) can refuse a path whose bytes were replaced between the scan
// and the delete (07.6: the scan authorizes deleting what it parsed, never
// whatever occupies the path later). Zero means "not captured" — e.g. the
// source vanished before the stat — and never triggers the refusal; sources
// without a captured identity keep their existing history/candidate anchor.
type SourceID struct {
	Dev uint64
	Ino uint64
}

// Valid reports whether the identity was captured.
func (id SourceID) Valid() bool { return id.Dev != 0 || id.Ino != 0 }

// NewSourceID captures the on-disk identity of path at call time (zero when
// the stat/open fails). Exported for post-run deletion, which re-captures at
// delete time and compares against the scan-time SourceResult.ScanID.
func NewSourceID(path string) SourceID { return newSourceID(path) }

type ExtractStats struct {
	FilesScanned            int
	ArchivesScanned         int
	Logs                    int // distinct logs (top-level subfolder or archive)
	Credentials             int
	AmbiguityTotal          int
	AmbiguityPathOrPassword int
	AmbiguityPortOrLogin    int
	Emitted                 int
	Duplicates              int
	CredentialRejects       int // individual records refused by the format gate
	SkippedFiles            int
	SkippedArchives         int
	HistoryChecked          int
	HistorySkipped          int

	// granular issue counters for the summary
	PasswordNotFound int
	ParseErrors      int // legacy mixed count of parse-related issues and gate rejects
	OpenErrors       int
	ReadErrors       int
	NoULP            int
	MissingVolumes   int

	// FailedSources counts sources still failed after the exit-classification
	// yield gate (internal/exitcode): hard !OK sources, storage-issue sources,
	// and any HadIssue source on a run that yielded nothing. Populated by
	// cmd/sfl from the per-source results, not by the engine; nothing renders
	// it as a recap row (the issues log and exit code carry failures).
	FailedSources int
	// DeletedSources is the -del transparency counter: how many source units
	// -del removed. Populated by cmd/sfl after deletion runs.
	DeletedSources int

	// Env copy counters (-env). Populated from EnvCopier.Close().
	EnvCopied          int
	EnvDeduped         int
	EnvSkippedOverCap  int
	EnvWriteErrors     int
	EnvOpenErrors      int
	EnvReadErrors      int
	EnvWriteFailures   int
	EnvCollisionErrors int
	EnvTdataErrors     int
	// EnvDirsCopied counts Telegram tdata folders copied whole under -env
	// (loose on-disk or promoted from archive staging). Kept separate from
	// EnvCopied (flat env/key files only).
	EnvDirsCopied int
	// EnvDirsSkippedOverCap counts tdata folders skipped for exceeding
	// TdataCopyMaxBytes. Distinct from EnvSkippedOverCap (flat env/key files).
	EnvDirsSkippedOverCap int

	// Cookie sidecar counters (-cookies). CookieFiles counts cookie TSV
	// members read (pre-dedup), CookieEntries the matched rows kept in the
	// shared sink, CookieVictims the DISTINCT victim folder names (base
	// names) holding ≥1 matched row. Recap rendering is cmd-side; the
	// live Progress row is an explicit v1 exclusion.
	CookieFiles   int
	CookieEntries int
	CookieVictims int

	// capped, ordered list of concrete problems (see issueCap)
	Issues []Issue
}
