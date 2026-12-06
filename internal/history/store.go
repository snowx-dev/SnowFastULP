package history

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/pathident"

	_ "modernc.org/sqlite"
)

const (
	applicationID = 1397114953
	schemaVersion = 4
)

const schemaHead = `CREATE TABLE history_entries (
    digest        BLOB    NOT NULL CHECK(length(digest) = 8),
    size_bytes    INTEGER NOT NULL CHECK(size_bytes >= 0),
    completed_at  INTEGER NOT NULL`
const schemaTail = `,
    PRIMARY KEY (digest, size_bytes)
) WITHOUT ROWID;`
const passwordHashColumn = `pw_hash BLOB CHECK(pw_hash IS NULL OR length(pw_hash) = 32)`

// processedOKColumn is the processed-OK bit (verdict round rec 1): 1 when the
// entry was recorded from a successful run. The ALTER-appended default 0
// marks every pre-upgrade entry seen-only — never deletable (fail-safe).
const processedOKColumn = `processed_ok INTEGER NOT NULL DEFAULT 0`

// outcomeColumn distinguishes a completed entry from a rejected-seen one
// (v4, front5 round). The default keeps every pre-upgrade row (and every
// freshly recorded row) completed, so old databases migrate without
// changing their meaning.
const outcomeColumn = `outcome INTEGER NOT NULL DEFAULT 0`
const createSchemaV1 = schemaHead + schemaTail
const createSchemaV2 = schemaHead + ", " + passwordHashColumn + schemaTail
const createSchemaV3 = schemaHead + ", " + passwordHashColumn + ", " + processedOKColumn + schemaTail
const createSchemaV4 = schemaHead + ", " + passwordHashColumn + ", " + processedOKColumn + ", " + outcomeColumn + schemaTail

type sqliteStore struct {
	db *sql.DB
	// version is the store's schema version. A writer migrates on open, so
	// it is always schemaVersion; a read-only open keeps the on-disk
	// version and its lookup column set follows it (a v1 store has no
	// pw_hash, a v2 store no processed_ok, a v3 store no outcome).
	version int
}

// hasPasswordHash reports whether the store's schema carries the pw_hash
// column (v2+).
func (s *sqliteStore) hasPasswordHash() bool { return s.version >= 2 }

// hasProcessedOK reports whether the store's schema carries the
// processed_ok column (v3+).
func (s *sqliteStore) hasProcessedOK() bool { return s.version >= 3 }

// hasOutcomes reports whether the store's schema carries the outcome
// column (v4+).
func (s *sqliteStore) hasOutcomes() bool { return s.version >= 4 }

func Open(path string) (EntryStore, error) {
	return openWithClaimHook(path, nil)
}

func openWithClaimHook(path string, afterInspection func() error) (EntryStore, error) {
	resolved, err := resolveDatabasePath(path)
	if err != nil {
		return nil, err
	}
	path = resolved
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("history: create database directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err == nil {
		if closeErr := f.Close(); closeErr != nil {
			return nil, fmt.Errorf("history: create database: %w", closeErr)
		}
	} else if os.IsExist(err) {
		// The claim runs on the resolved FILE path, so two processes given
		// the same empty directory still serialize on O_EXCL. The recheck
		// below is advisory: a racing process could swap the file for a
		// directory between stat and openDatabase — in that case sqlite
		// still fails closed with its own open error.
		info, statErr := os.Stat(path)
		if statErr != nil {
			return nil, fmt.Errorf("history: stat database: %w", statErr)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("history: database is a directory: %s", path)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("history: database path is not a regular file: %s", path)
		}
	} else {
		return nil, fmt.Errorf("history: create database: %w", err)
	}

	db, err := openDatabase(path, false, false)
	if err != nil {
		return nil, err
	}
	closeOnError := func(err error) (EntryStore, error) {
		db.Close()
		return nil, err
	}
	if err := claimOrValidate(db, afterInspection); err != nil {
		return closeOnError(err)
	}
	if err := configureWriter(db); err != nil {
		return closeOnError(err)
	}
	if err := bootstrapWAL(db); err != nil {
		return closeOnError(err)
	}
	return &sqliteStore{db: db, version: schemaVersion}, nil
}

// defaultDatabaseName is the database file adopted when -history-path names
// a directory. It is the same name internal/config's DefaultHistoryPath and
// README's default pick, so a directory that previously held the default
// database is found instead of shadowed.
const defaultDatabaseName = "history.sqlite3"

// EffectiveDatabasePaths resolves a user-supplied -history-path spelling into
// the database file exactly as Open will, plus the SQLite WAL/SHM sidecar
// paths that live next to it while the connection is open. Callers that must
// protect the database from being clobbered by other artifacts (JSON-stream
// targets, deletion protection) use this before the store is opened.
func EffectiveDatabasePaths(path string) ([]string, error) {
	resolved, err := resolveDatabasePath(path)
	if err != nil {
		return nil, err
	}
	return []string{resolved, resolved + "-wal", resolved + "-shm"}, nil
}

// JSONOutHistoryCollision reports whether a prospective -json stream
// target names the effective history database or one of its WAL/SHM sidecars,
// returning the colliding path ("" when clear). rawPath is the user-supplied
// -history-path spelling; "" (history off) is always clear. The stream
// truncates its target before the store opens, so this must resolve the
// database exactly as Open will and run before anything is opened; it
// performs no writes. A target or history path that cannot be resolved here
// is reported by the callers' own validation or by Open, not here.
func JSONOutHistoryCollision(target, rawPath string) string {
	if target == "" || target == "-" || strings.TrimSpace(rawPath) == "" {
		return ""
	}
	paths, err := EffectiveDatabasePaths(rawPath)
	if err != nil {
		return ""
	}
	tgt, err := pathident.CanonicalProspective(target)
	if err != nil {
		return ""
	}
	for _, p := range paths {
		if c, e := pathident.CanonicalProspective(p); e == nil && pathident.Equal(c, tgt) {
			return p
		}
		if same, e := pathident.SameFile(tgt, p); e == nil && same {
			return p
		}
	}
	// The target's final component may itself be a symlink — possibly
	// dangling, since the database does not exist yet. Canonical and SameFile
	// compares both pass on a dangling link, and the stream's create follows
	// the link, materializing and truncating the database when the store
	// opens. Compare the referent chain against every protected endpoint too.
	for _, p := range paths {
		if pathident.LinkRefersTo(target, p) {
			return p
		}
	}
	return ""
}

// resolveDatabasePath maps a user-supplied history path onto the database
// file to open. A trailing separator is a directory hint (the same
// convention as -o / outdir.IsDirHint): the path is adopted as a directory
// even when it does not exist yet — the writer creates it (Open's
// MkdirAll), a read-only open finds no database instead of creating
// anything. An existing regular file is used as-is; with a trailing
// separator that is a conflict and an error, since the user asked for a
// directory. An existing directory adopts the default database name inside
// it, opening that file when it exists and creating it otherwise. The
// database name is fixed, so a directory's other contents never influence
// the decision beyond the presence or absence of the default database
// itself — unrelated files like logs or notes are simply left alone.
func resolveDatabasePath(path string) (string, error) {
	dirHint := strings.HasSuffix(path, "/") || strings.HasSuffix(path, string(os.PathSeparator))
	path = filepath.Clean(path)
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			if dirHint {
				return filepath.Join(path, defaultDatabaseName), nil
			}
			return path, nil
		}
		return "", fmt.Errorf("history: stat database: %w", err)
	}
	if info.Mode().IsRegular() {
		if dirHint {
			return "", fmt.Errorf("history: database path ends with a separator but names a regular file: %s", path)
		}
		return path, nil
	}
	if !info.IsDir() {
		return "", fmt.Errorf("history: database path is not a regular file: %s", path)
	}
	return filepath.Join(path, defaultDatabaseName), nil
}

// OpenReadOnly opens an existing history database read-only WITHOUT freezing
// it: plain mode=ro honors the live WAL sidecars, so a concurrent writer's
// commits stay visible while the store is open (H01/H03). Use it for every
// live path. Only genuinely read-only media — where the database cannot
// change — belongs to OpenSnapshot.
func OpenReadOnly(path string) (store EntryStore, exists bool, err error) {
	return openReadOnlyStore(path, false)
}

// OpenSnapshot opens a database as a frozen snapshot, for genuinely read-only
// media or copies: immutable=1 makes SQLite skip locking and sidecar creation
// and read the main file as of the last clean checkpoint. An uncheckpointed
// WAL tail is invisible to a snapshot open — that is acceptable only when the
// source cannot change. Never point it at a live path.
func OpenSnapshot(path string) (store EntryStore, exists bool, err error) {
	return openReadOnlyStore(path, true)
}

func openReadOnlyStore(path string, immutable bool) (store EntryStore, exists bool, err error) {
	resolved, err := resolveDatabasePath(path)
	if err != nil {
		return nil, true, err
	}
	path = resolved
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("history: stat database: %w", err)
	}
	if info.IsDir() {
		return nil, true, fmt.Errorf("history: database is a directory: %s", path)
	}

	db, err := openDatabase(path, true, immutable)
	if err != nil {
		return nil, true, err
	}
	// Read the version and schema in one snapshot, even during a concurrent
	// writer upgrade. Dry runs can read v1 without migrating it.
	version, err := readOnlySchemaVersion(db)
	if err != nil {
		db.Close()
		return nil, true, err
	}
	return &sqliteStore{db: db, version: version}, true, nil
}

func readOnlySchemaVersion(db *sql.DB) (int, error) {
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		return 0, fmt.Errorf("history: begin schema check: %w", err)
	}
	defer tx.Rollback()
	appID, version, err := readOwnership(tx)
	if err != nil {
		return 0, err
	}
	if appID != applicationID {
		return 0, fmt.Errorf("history: database application ID is %d, want %d", appID, applicationID)
	}
	if version < 1 || version > schemaVersion {
		return 0, fmt.Errorf("history: database schema version is %d, want 1..%d", version, schemaVersion)
	}
	return version, validateSchemaQuery(tx, version)
}

func openDatabase(path string, readOnly, immutable bool) (*sql.DB, error) {
	// Classification happens on the raw path: on Windows a UNC path is
	// already absolute, and Unix semantics resolve it themselves below.
	uri, err := sqliteFileURI(path)
	if err != nil {
		return nil, fmt.Errorf("history: build database URI: %w", err)
	}
	u, err := url.Parse(uri)
	if err != nil {
		return nil, fmt.Errorf("history: build database URI: %w", err)
	}
	query := u.Query()
	// busy_timeout rides the DSN so every pooled connection waits out lock
	// contention (up to 5s) instead of surfacing SQLITE_BUSY: writers block on
	// a concurrent claim in BEGIN IMMEDIATE, and read-only connections —
	// which skip the retrySQLite belt below entirely — still contend with
	// writers that hold RESERVED while draining a write transaction.
	query.Add("_pragma", "busy_timeout(5000)")
	if readOnly {
		query.Set("mode", "ro")
		// immutable=1 is the OpenSnapshot contract (H-11): SQLite skips
		// locking and sidecar creation and reads the main file as a snapshot
		// of the last clean checkpoint — which is what read-only media needs,
		// since a cleanly closed database on non-writable media could not be
		// consulted at all otherwise. Only OpenSnapshot sets it; a live-path
		// open (OpenReadOnly) must never infer immutability from a
		// missing-sidecar probe — a writer that simply has not checkpointed
		// yet would be frozen out (H01, and H03's alias arm).
		if immutable {
			query.Set("immutable", "1")
		}
	} else {
		query.Set("_txlock", "immediate")
	}
	u.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("history: open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("history: open database: %w", err)
	}
	return db, nil
}

// sqliteFileURI converts a database path into a SQLite file URI. The path's
// own shape decides: a drive path keeps its drive in the path component
// (file:///C:/...), a UNC path becomes file:////server/share/dir/db.sqlite3 —
// an empty authority plus the //server/share/... path, the form SQLite's own
// docs give for network filenames. An authority-bearing file://server/... URI
// is NOT emitted: SQLite rejects any authority but empty/localhost with
// "invalid uri authority" unless built with SQLITE_ALLOW_URI_AUTHORITY, which
// the vendored modernc build is not. A malformed UNC — a server without a
// share, or neither — is an actionable error instead of an invalid URI. Every
// other path is filename data that is percent-escaped verbatim; notably a
// Unix backslash must survive as literal data, never be read as a separator.
func sqliteFileURI(path string) (string, error) {
	normalized, err := fileURIPath(path)
	if err != nil {
		return "", err
	}
	return (&url.URL{Scheme: "file", Path: normalized}).String(), nil
}

// fileURIPath classifies a database path into a URI path component. UNC
// classification must see the raw path: \\server\share is already absolute,
// and resolving it first would hide the shape behind the process working
// directory.
func fileURIPath(path string) (normalized string, err error) {
	if strings.HasPrefix(path, `\\`) {
		parts := strings.Split(strings.TrimPrefix(path, `\\`), `\`)
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return "", fmt.Errorf("history: database path %s is a malformed UNC path: a UNC database needs \\server\\share\\dir\\history.sqlite3", path)
		}
		// file:////server/share/... — the authority stays empty (SQLite
		// errors on any other value) and the //server/share/... path is
		// handed to the VFS, which reads it as a UNC filename on Windows.
		return "//" + strings.Join(parts, "/"), nil
	}
	if len(path) >= 2 && path[1] == ':' {
		return driveURIPath(path), nil
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("history: resolve database path: %w", err)
	}
	// Abs on Windows resolves relative paths onto the current drive.
	if len(absolute) >= 2 && absolute[1] == ':' {
		return driveURIPath(absolute), nil
	}
	return absolute, nil
}

// driveURIPath keeps the drive in the path component. Without the leading
// slash net/url emits file://C:/..., which SQLite interprets as an invalid
// URI authority.
func driveURIPath(path string) string {
	normalized := strings.ReplaceAll(path, `\`, "/")
	if normalized[0] != '/' {
		normalized = "/" + normalized
	}
	return normalized
}

func configureWriter(db *sql.DB) error {
	// busy_timeout is deliberately absent here: openDatabase bakes it into
	// every connection's DSN, so a pool-level Exec could only ever restate it.
	for _, statement := range []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA synchronous = FULL",
		"PRAGMA trusted_schema = OFF",
	} {
		if _, err := db.Exec(statement); err != nil {
			return fmt.Errorf("history: configure database: %w", err)
		}
	}
	return nil
}

func readOwnership(db schemaQueryer) (appID, version int, err error) {
	if err := db.QueryRow("PRAGMA application_id").Scan(&appID); err != nil {
		return 0, 0, fmt.Errorf("history: read application ID: %w", err)
	}
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, 0, fmt.Errorf("history: read schema version: %w", err)
	}
	return appID, version, nil
}

func verifyWritableOwnership(appID, version int) error {
	if appID != 0 && appID != applicationID {
		return fmt.Errorf("history: foreign database application ID %d", appID)
	}
	if version > schemaVersion {
		return fmt.Errorf("history: database schema version %d is newer than supported version %d", version, schemaVersion)
	}
	if version < 0 {
		return fmt.Errorf("history: invalid database schema version %d", version)
	}
	if version > 0 && appID != applicationID {
		return fmt.Errorf("history: database schema version %d has no SnowFast application ID", version)
	}
	return nil
}

func bootstrapWAL(db *sql.DB) error {
	return retrySQLite(func() error {
		var mode string
		if err := db.QueryRow("PRAGMA journal_mode = WAL").Scan(&mode); err != nil {
			return fmt.Errorf("history: enable WAL: %w", err)
		}
		if !strings.EqualFold(mode, "wal") {
			return fmt.Errorf("history: enable WAL: journal mode is %q", mode)
		}
		return nil
	})
}

func claimOrValidate(db *sql.DB, afterInspection func() error) error {
	return retrySQLite(func() error {
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			return fmt.Errorf("history: begin ownership claim: %w", err)
		}
		defer tx.Rollback()

		var appID, version int
		if err := tx.QueryRow("PRAGMA application_id").Scan(&appID); err != nil {
			return fmt.Errorf("history: read application ID during claim: %w", err)
		}
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return fmt.Errorf("history: read schema version during claim: %w", err)
		}
		if err := verifyWritableOwnership(appID, version); err != nil {
			return err
		}
		// Literal reserved-prefix check: GLOB's * is a wildcard but its other
		// pattern chars are not LIKE's, so the underscore is data here — a user
		// table named like the prefix (sqliteXprobe) must make the schema look
		// user-owned (this database is refused, never claimed).
		var hasUserSchema bool
		if err := tx.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM sqlite_master WHERE name NOT GLOB 'sqlite_*'
		)`).Scan(&hasUserSchema); err != nil {
			return fmt.Errorf("history: inspect database schema during claim: %w", err)
		}
		if afterInspection != nil {
			if err := afterInspection(); err != nil {
				return fmt.Errorf("history: ownership claim inspection hook: %w", err)
			}
		}

		switch {
		case appID == 0 && version == 0:
			if hasUserSchema {
				return errors.New("history: refusing to claim unowned database with an existing schema")
			}
			if _, err := tx.Exec(fmt.Sprintf("PRAGMA application_id = %d", applicationID)); err != nil {
				return fmt.Errorf("history: set application ID: %w", err)
			}
			if _, err := tx.Exec(createSchemaV4); err != nil {
				return fmt.Errorf("history: create schema: %w", err)
			}
		case appID == applicationID && version >= 1 && version <= schemaVersion:
			if err := validateSchemaQuery(tx, version); err != nil {
				return err
			}
			if version == 1 {
				if _, err := tx.Exec("ALTER TABLE history_entries ADD COLUMN " + passwordHashColumn); err != nil {
					return fmt.Errorf("history: migrate schema to version 2: %w", err)
				}
			}
			if version < 3 {
				if _, err := tx.Exec("ALTER TABLE history_entries ADD COLUMN " + processedOKColumn); err != nil {
					return fmt.Errorf("history: migrate schema to version 3: %w", err)
				}
			}
			if version < schemaVersion {
				if _, err := tx.Exec("ALTER TABLE history_entries ADD COLUMN " + outcomeColumn); err != nil {
					return fmt.Errorf("history: migrate schema to version %d: %w", schemaVersion, err)
				}
			}
		default:
			return fmt.Errorf("history: SnowFast database schema version is %d, want %d", version, schemaVersion)
		}
		if version != schemaVersion {
			if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
				return fmt.Errorf("history: set schema version: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("history: commit ownership claim: %w", err)
		}
		return nil
	})
}

type schemaQueryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

func validateSchemaQuery(db schemaQueryer, version int) error {
	var schema string
	if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'history_entries'").Scan(&schema); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("history: history_entries table is missing")
		}
		return fmt.Errorf("history: read schema: %w", err)
	}
	want := createSchemaV4
	switch version {
	case 1:
		want = createSchemaV1
	case 2:
		want = createSchemaV2
	case 3:
		want = createSchemaV3
	}
	if normalizeSQL(schema) != normalizeSQL(strings.TrimSuffix(want, ";")) {
		return fmt.Errorf("history: history_entries schema does not match version %d", version)
	}
	return nil
}

func normalizeSQL(statement string) string {
	return strings.ToLower(strings.Join(strings.Fields(statement), " "))
}

func retrySQLite(operation func() error) error {
	deadline := time.Now().Add(5 * time.Second)
	backoff := 10 * time.Millisecond
	for {
		err := operation()
		if err == nil || !isBusyOrLocked(err) || time.Now().After(deadline) {
			return err
		}
		jitter := time.Duration(rand.IntN(int(backoff/2) + 1))
		delay := backoff + jitter
		if remaining := time.Until(deadline); delay > remaining {
			delay = remaining
		}
		if delay <= 0 {
			return err
		}
		time.Sleep(delay)
		if backoff < 250*time.Millisecond {
			backoff *= 2
		}
	}
}

func isBusyOrLocked(err error) bool {
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return false
	}
	code := coded.Code() & 0xff
	return code == 5 || code == 6
}

func (s *sqliteStore) Lookup(ctx context.Context, identities []Identity) (map[Identity]struct{}, error) {
	hits := make(map[Identity]struct{})
	err := s.lookup(ctx, identities, func(id Identity, _ Entry) { hits[id] = struct{}{} })
	if err != nil {
		return nil, err
	}
	return hits, nil
}

func (s *sqliteStore) LookupEntries(ctx context.Context, identities []Identity) (map[Identity]*[sha256.Size]byte, error) {
	hits := make(map[Identity]*[sha256.Size]byte)
	err := s.lookup(ctx, identities, func(id Identity, e Entry) { hits[id] = e.PasswordHash })
	if err != nil {
		return nil, err
	}
	return hits, nil
}

// LookupProcessed reports each matched identity's processed-OK bit. A store
// whose schema predates the bit (read-only v1/v2 open) has no bit at all, so
// every entry reports false — the fail-safe non-deletable default.
func (s *sqliteStore) LookupProcessed(ctx context.Context, identities []Identity) (map[Identity]bool, error) {
	hits := make(map[Identity]bool)
	err := s.lookup(ctx, identities, func(id Identity, e Entry) { hits[id] = e.ProcessedOK })
	if err != nil {
		return nil, err
	}
	return hits, nil
}

func (s *sqliteStore) lookup(ctx context.Context, identities []Identity, hit func(Identity, Entry)) error {
	unique := deduplicateIdentities(identities)
	columns := "digest, size_bytes"
	if s.hasPasswordHash() {
		columns += ", pw_hash"
	}
	okCol := s.hasProcessedOK()
	if okCol {
		columns += ", processed_ok"
	}
	for start := 0; start < len(unique); start += 400 {
		end := min(start+400, len(unique))
		chunk := unique[start:end]
		predicates := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)*2)
		for i, identity := range chunk {
			predicates[i] = "(digest = ? AND size_bytes = ?)"
			args = append(args, encodeDigest(identity.Hash), identity.Size)
		}
		// Rejected-seen rows never satisfy the completed-hit path (H-contract):
		// Lookup/LookupEntries report entries whose class satisfies the skip
		// predicate — completed hits (processed_ok=1) AND failed-seen rows
		// (owner ruling 1: a failed record skips re-runs, content-addressed;
		// legacy outcome=0/ok=0 rows read as failed-seen on read). Pre-v4
		// stores have no outcome column. The predicate group is
		// parenthesized: AND binds tighter than OR, so a bare
		// "... OR ... AND outcome = 0" would filter only the last chunk term.
		outcomeFilter := ""
		if s.hasOutcomes() {
			outcomeFilter = " AND outcome IN (0, 2)"
		}
		query := "SELECT " + columns + " FROM history_entries WHERE (" + strings.Join(predicates, " OR ") + ")" + outcomeFilter
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("history: lookup: %w", err)
		}
		for rows.Next() {
			var digest, hash []byte
			var size int64
			var ok int
			var err error
			if okCol {
				err = rows.Scan(&digest, &size, &hash, &ok)
			} else if s.hasPasswordHash() {
				err = rows.Scan(&digest, &size, &hash)
			} else {
				err = rows.Scan(&digest, &size)
			}
			if err != nil {
				rows.Close()
				return fmt.Errorf("history: scan lookup: %w", err)
			}
			if len(digest) != 8 {
				rows.Close()
				return fmt.Errorf("history: invalid digest length %d in database", len(digest))
			}
			var e Entry
			if hash != nil {
				if len(hash) != sha256.Size {
					rows.Close()
					return fmt.Errorf("history: invalid password hash length %d in database", len(hash))
				}
				e.PasswordHash = (*[sha256.Size]byte)(hash)
			}
			e.ProcessedOK = ok == 1
			hit(Identity{Hash: binary.BigEndian.Uint64(digest), Size: size}, e)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("history: lookup rows: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("history: close lookup rows: %w", err)
		}
	}
	return nil
}

func (s *sqliteStore) Record(ctx context.Context, identities []Identity) error {
	entries := make(map[Identity]Entry, len(identities))
	for _, id := range identities {
		// Identity-only records carry no provenance: the processed-OK bit
		// defaults to 0 — seen-only, never deletable (fail-safe).
		entries[id] = Entry{}
	}
	return s.RecordEntries(ctx, entries)
}

func (s *sqliteStore) RecordEntries(ctx context.Context, entries map[Identity]Entry) error {
	if len(entries) == 0 {
		return nil
	}
	return retrySQLite(func() error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("history: begin record: %w", err)
		}
		defer tx.Rollback()
		// Retry-pin + class preserving upsert (2026-12-01 audit fix 1 +
		// owner ruling 2): a failed record updates the pin only when it
		// carries a NEW password-file hash (the last miss's file, stable
		// until that file changes); a pw-hash-less failed record keeps
		// the stored pin; a success clears it; a failed record never
		// downgrades a processed-OK row (the WHERE). The outcome CASE is
		// the harmonize guard: a success completes; a failure NEVER
		// flips a rejected-seen row (sfu's M01 lane) and records
		// failed-seen otherwise.
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO history_entries(digest,size_bytes,completed_at,pw_hash,processed_ok,outcome)
VALUES(?,?,?,?,?,?) ON CONFLICT(digest,size_bytes) DO UPDATE SET
pw_hash=CASE WHEN excluded.processed_ok=1 THEN excluded.pw_hash ELSE COALESCE(excluded.pw_hash, history_entries.pw_hash) END,
processed_ok=excluded.processed_ok,
outcome=CASE WHEN excluded.processed_ok=1 THEN 0 WHEN history_entries.outcome=1 THEN 1 ELSE excluded.outcome END
WHERE NOT (history_entries.processed_ok=1 AND excluded.processed_ok=0)`)
		if err != nil {
			return fmt.Errorf("history: prepare record: %w", err)
		}
		defer stmt.Close()
		completedAt := time.Now().Unix()
		for id, e := range entries {
			var value []byte
			if e.PasswordHash != nil {
				value = e.PasswordHash[:]
			}
			ok := 0
			if e.ProcessedOK {
				ok = 1
			}
			if _, err := stmt.ExecContext(ctx, encodeDigest(id.Hash), id.Size, completedAt, value, ok, int(e.Outcome)); err != nil {
				return fmt.Errorf("history: record identity: %w", err)
			}
		}
		if err := stmt.Close(); err != nil {
			return fmt.Errorf("history: close record statement: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("history: commit record: %w", err)
		}
		return nil
	})
}

func deduplicateIdentities(identities []Identity) []Identity {
	seen := make(map[Identity]struct{}, len(identities))
	unique := make([]Identity, 0, len(identities))
	for _, identity := range identities {
		if _, ok := seen[identity]; ok {
			continue
		}
		seen[identity] = struct{}{}
		unique = append(unique, identity)
	}
	return unique
}

func encodeDigest(hash uint64) []byte {
	digest := make([]byte, 8)
	binary.BigEndian.PutUint64(digest, hash)
	return digest
}

func (s *sqliteStore) Close() error {
	return s.db.Close()
}
