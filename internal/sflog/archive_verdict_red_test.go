package sflog

// RED tests for the archive-general verdict round (run_523d23a1ae6f, item 24).
//
// These are the RED half of RED/GREEN: each test encodes the verdict's
// acceptance criterion for one confirmed finding and FAILS on the current
// branch base (358f029) because the buggy behavior is still live. They must
// NOT be "fixed" by changing production code in this round; the fix round
// turns them GREEN.
//
// Finding id map (verdict.md numbering):
//
//	TestVerdict011_* — 01.1 unconfirmed encrypted salvage
//	TestVerdict012_* — 01.2 double progress credit
//	TestVerdict014_* — 01.4 duplicate .zip.01/.zip.001 skip
//	TestVerdict022_* — 02.2 input close mis-scoped on panic
//	TestVerdict031_* — 03.1 ZIP cancel ownership (leak + nil return)
//	TestVerdict032_* — 03.2 slot lend/reclaim not panic-safe
//	TestVerdict043_* — 04.3 tree leaves truncate instead of O_EXCL
//	TestVerdict051_* — 05.1 dropped-prefix drain error reported clean
//	TestVerdict052_* — 05.2 failed prefix removal doesn't veto promotion
//	TestVerdict071_* — 07.1 inferred nonexistent RAR head in the set
//
// 01.3 (gap flag lost on nonfatal parser error) is confirmed by line-read but
// has no data-reachable trigger with the current parser (see the round
// report); 06.1 (stats snapshot materializes rows) has no observable
// behavior contract until the fix introduces a counts-only reader. Neither
// gets a RED test in this round.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nwaples/rardecode/v2"
	zipenc "github.com/yeka/zip"
)

// buildVerdictRarSet packs files into a multi-volume RAR set with the real
// rar binary. Skips the test when no packer is available or the pack fails,
// matching the archive_rar_spanning_test.go convention.
func buildVerdictRarSet(t *testing.T, dir string, password string, files map[string][]byte) []string {
	t.Helper()
	rarBin, err := exec.LookPath("rar")
	if err != nil {
		t.Skip("no rar packer found; skipping verdict RAR test")
	}
	names := make([]string, 0, len(files))
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	args := []string{"a", "-m0", "-v5k", "-idq"}
	if password != "" {
		args = append(args, "-p"+password)
	}
	args = append(args, "arc.rar")
	args = append(args, names...)
	cmd := exec.Command(rarBin, args...)
	cmd.Dir = dir
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Skipf("rar pack failed (%v): %s", e, out)
	}
	parts, _ := filepath.Glob(filepath.Join(dir, "arc.part*.rar"))
	sort.Strings(parts)
	if len(parts) < 2 {
		t.Skipf("rar produced %d part(s), need >= 2", len(parts))
	}
	return parts
}

// verdictCreds builds planted-credential content in the labeled grammar.
func verdictCreds(n int, padTo int) []byte {
	var b strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "URL: https://planted-%d.example/login\nUSER: user%d\nPASS: pass%d\n", i, i, i)
	}
	for b.Len() < padTo {
		b.WriteString("# padding line\n")
	}
	return []byte(b.String())
}

// 01.1 — the missing-volume salvage branch confirms the password gate
// unconditionally (archive.go:2328) and returns nil, which promotes the
// candidate to the run winner (archive.go:2256-2259) even though nothing
// proved the password. Acceptance: unverified truncation emits nothing and
// does not change the winner. At HEAD both gates are violated: the wrong
// password is promoted and the truncation reports success.
func TestVerdict011_salvage_unproven_promotes_winner(t *testing.T) {
	dir := t.TempDir()
	parts := buildVerdictRarSet(t, dir, "wrongpw123", map[string][]byte{
		"Passwords.txt": verdictCreds(300, 180_000), // store mode, spans volumes
	})
	// The trailing volumes are absent: a truncated download.
	for _, p := range parts[len(parts)-2:] {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	present := parts[:len(parts)-2]

	winner := &runWinner{}
	var creds []Credential
	var issues []Issue
	ec := extractCtx{
		passwords: []string{"wrongpw123"}, // never proven against anything
		winner:    winner,
		tempDir:   t.TempDir(),
		display:   present[0],
		emit:      func(c Credential) { creds = append(creds, c) },
		onIssue:   func(p string, k IssueKind, e error) { issues = append(issues, Issue{Path: p, Kind: k, Err: e}) },
		debug:     func(f string, a ...any) {},
	}
	if _, err := readRarVolumes(context.Background(), present, ec, 200_000); err == nil {
		t.Errorf("RED 01.1: unverified truncation returned success (nil); the missing-volume branch must not report a clean salvage for an unproven password\nissues=%+v", issues)
	}
	if got := winner.get(); got == "wrongpw123" {
		t.Errorf("RED 01.1: unproven password %q promoted to the run winner by the salvage path", got)
	}
	if len(creds) != 0 {
		t.Errorf("unverified truncation must emit nothing; got %d credentials", len(creds))
	}
	if t.Failed() {
		t.FailNow()
	}
}

// 01.2 — the cookie/sysinfo member arm adds the member's packed bytes at
// archive.go:2507, then falls through to the common add at 2518: the member
// is credited twice against the progress bar. Acceptance: one packed-size
// credit per member. Drive readRarVolumeStream directly with our own
// creditor (no finish() top-up) so DoneBytes exposes the raw adds. The
// expected credit is derived from the real header PackedSize values (a
// volume-spanning member's PackedSize is only its first block), so the
// assertion is exactly "each member credited once".
func TestVerdict012_sysinfo_member_double_credit(t *testing.T) {
	dir := t.TempDir()
	sysinfo := bytes.Repeat([]byte("Operating System: TestOS\nUser Agent: TestAgent\n"), 60)
	passwords := verdictCreds(40, 12_000)
	parts := buildVerdictRarSet(t, dir, "", map[string][]byte{
		"sysinfo.txt":   sysinfo,
		"Passwords.txt": passwords,
	})

	// Pass 1: collect the real per-member PackedSize values.
	sizeOf := map[string]int64{}
	var sysinfoPacked int64
	prc, err := rardecode.OpenReader(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	for {
		h, nerr := prc.Next()
		if nerr != nil {
			break
		}
		sizeOf[h.Name] = h.PackedSize
		if isSysinfoFile(h.Name) {
			sysinfoPacked = h.PackedSize
		}
	}
	prc.Close()
	if sysinfoPacked == 0 {
		t.Fatalf("test setup: no sysinfo member seen in the set")
	}
	var sum int64
	for _, v := range sizeOf {
		sum += v
	}

	// Pass 2: run the stream under our own creditor and read raw credits.
	rc, err := rardecode.OpenReader(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	p := NewProgress()
	cr := newCreditor(p, 1_000_000, 1) // weight >> payload: no clamping
	ec := extractCtx{
		passwords: []string{""},
		tempDir:   t.TempDir(),
		display:   parts[0],
		p:         p,
		ck:        newCookieSink(nil, p),
		emit:      func(Credential) {},
		onIssue:   func(string, IssueKind, error) {},
	}
	if _, err := readRarVolumeStream(context.Background(), ec, rc, cr, len(parts)); err != nil {
		t.Fatalf("readRarVolumeStream: %v", err)
	}
	if got := p.DoneBytes(); got != sum {
		t.Fatalf("RED 01.2: packed credit = %d, want %d (sum of member PackedSize) — one member was credited twice; sysinfo PackedSize=%d over-credit=%d", got, sum, sysinfoPacked, got-sum)
	}
}

// 01.4 — ".zip.01" and ".zip.001" are two heads for the same numeric key
// (volumes.go:142-153,295-302), so the set groups as a duplicate-index set:
// both heads emit their own skip item (volumes.go:403-420) claiming a missing
// first volume that isn't missing. Acceptance: the ambiguous part set is
// skipped ONCE with an explicit duplicate-index reason.
func TestVerdict014_duplicate_split_heads_skip_once(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "foo.zip.01")
	b := filepath.Join(dir, "foo.zip.001")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, []byte("PK\x03\x04 junk part"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	items := groupArchiveVolumes([]string{a, b}, fileWeight, func(p string) string { return p })
	if len(items) != 1 {
		t.Fatalf("RED 01.4: duplicate-index split set (.zip.01 + .zip.001) produced %d work items, want exactly one skip\nitems=%+v", len(items), items)
	}
	if len(items[0].missingParts) != 0 {
		t.Fatalf("duplicate-index set has no actual hole; phantom missing parts claimed: %v", items[0].missingParts)
	}
}

// 02.2 — a panic in the input read bypasses the caller's rc.Close() at
// archive.go:851-860: the close is a plain statement after spillToTemp
// returns, not scoped to the spill call. The spill writer's own defer
// cleans up its output, but the INPUT handle leaks. Acceptance: no owned
// spill or missing close after a panic.
func TestVerdict022_panic_input_close(t *testing.T) {
	dir := t.TempDir()
	closed := false
	ec := extractCtx{
		tempDir: dir,
		display: "outer.zip!nested.7z",
		onIssue: func(string, IssueKind, error) {},
	}
	func() {
		defer func() { _ = recover() }()
		_, _ = recurseNested(context.Background(), ec,
			func() (io.ReadCloser, error) {
				return verdictPanicReader{closed: &closed}, nil
			},
			nil, "nested.7z", nil)
	}()
	if !closed {
		t.Fatalf("RED 02.2: panic during input read skipped rc.Close() — input handle leaked")
	}
	// Green-neutral guard: the spill scratch itself must still be cleaned up.
	if ents, rerr := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("spill scratch left on disk after panic: %v", rerr)
	}
}

type verdictPanicReader struct{ closed *bool }

func (r verdictPanicReader) Read(p []byte) (int, error) { panic("verdict 02.2: input read panic") }
func (r verdictPanicReader) Close() error               { *r.closed = true; return nil }

// 03.1 (discard half) — a joined task with ctxErr makes the chunk merge
// return (archive.go:1365-1368) before later completed sinks are replayed /
// discarded: a spilled credSink temp file (and its open fd) is left owned.
// Acceptance: no owned spill after cancel. c0 (encrypted, wrong candidate)
// sets ctxErr during its password sweep; c1 (plain, >8KiB) has already
// completed with a spilled sink that sits at a LATER merge index.
func TestVerdict031_cancel_leaves_owned_spill(t *testing.T) {
	dir := t.TempDir()
	outer := filepath.Join(dir, "outer.zip")
	var buf bytes.Buffer
	zw := zipenc.NewWriter(&buf)
	// c0: AES-encrypted cred member whose password is NOT among candidates.
	fh := &zipenc.FileHeader{Name: "enc/Passwords.txt", Method: zipenc.Store}
	fh.SetPassword("realpw")
	fh.SetEncryptionMethod(zipenc.AES256Encryption)
	w, err := zw.CreateHeader(fh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("URL: https://e.example\nUSER: u\nPASS: p\n")); err != nil {
		t.Fatal(err)
	}
	// c1: plain cred member big enough to force a credSink spill (>8KiB).
	w, err = zw.Create("big/Passwords.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(verdictCreds(120, 10_000)); err != nil {
		t.Fatal(err)
	}
	// n: plain deflated nested zip — its spill fires the hook that cancels.
	w, err = zw.Create("hookcancel.zip")
	if err != nil {
		t.Fatal(err)
	}
	inner := zipBytes(t, map[string][]byte{"x/Passwords.txt": []byte("URL: https://n.example\nUSER: u\nPASS: p\n")})
	if _, err := w.Write(inner); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outer, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	zr, err := zipenc.OpenReader(outer)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	var credFiles, nestedFiles []*zipenc.File
	for _, f := range zr.File {
		switch {
		case isArchiveFile(f.Name):
			nestedFiles = append(nestedFiles, f)
		case isPasswordFile(f.Name):
			credFiles = append(credFiles, f)
		}
	}
	if len(credFiles) != 2 || len(nestedFiles) != 1 {
		t.Fatalf("test setup: cred=%d nested=%d, want 2/1", len(credFiles), len(nestedFiles))
	}

	tmp := t.TempDir()
	p := NewProgress()
	cands := make([]string, 0, 4096)
	for i := 0; i < 4096; i++ { // long sweep: cancel must land mid-loop
		cands = append(cands, fmt.Sprintf("cand%04d", i))
	}
	ec := extractCtx{
		passwords: cands,
		tempDir:   tmp,
		display:   outer,
		p:         p,
		emit:      func(Credential) {},
		onIssue:   func(string, IssueKind, error) {},
		sem:       make(chan struct{}, 2),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldHook := spillHook
	spillHook = func(name string) {
		if strings.HasSuffix(name, "hookcancel.zip") {
			cancel()
		}
	}
	defer func() { spillHook = oldHook }()

	_, err = readZipMembersParallel(ctx, credFiles, nestedFiles, ec, "", newCreditor(p, 1<<20, 1))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	leaked, gerr := filepath.Glob(filepath.Join(tmp, "sfl-creds-*"))
	if gerr != nil {
		t.Fatal(gerr)
	}
	if len(leaked) != 0 {
		t.Fatalf("RED 03.1: %d credSink spill file(s) left owned after cancellation: %v", len(leaked), leaked)
	}
}

// 03.1 (nil-return half) — cancellation that lands during the LAST chunk's
// merge leaves every outcome ctxErr-free (all tasks completed before the
// cancel), so the chunk merge finds nothing and readZipMembersParallel
// returns nil (archive.go:1377) for a cancelled context. The cancel fires
// from the onIssue hook at member 257's IssuePasswordNotFound replay, which
// happens inside the final chunk's merge — after every task has already
// completed clean. Acceptance: return cancellation even if no task
// recorded it.
func TestVerdict031_cancel_last_chunk_returns_nil(t *testing.T) {
	dir := t.TempDir()
	outer := filepath.Join(dir, "members.zip")
	var buf bytes.Buffer
	zw := zipenc.NewWriter(&buf)
	// 256 plain members fill chunk 1 (memberFlushChunk) and complete clean.
	for i := 0; i < 256; i++ {
		w, err := zw.Create(fmt.Sprintf("k%03d/Passwords.txt", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("URL: https://s.example\nUSER: u\nPASS: p\n")); err != nil {
			t.Fatal(err)
		}
	}
	// member 257 (chunk 2): encrypted, password unresolvable -> the task
	// completes clean with an IssuePasswordNotFound issue.
	fh := &zipenc.FileHeader{Name: "enc/Passwords.txt", Method: zipenc.Store}
	fh.SetPassword("realpw")
	fh.SetEncryptionMethod(zipenc.AES256Encryption)
	w, err := zw.CreateHeader(fh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("URL: https://e.example\nUSER: u\nPASS: p\n")); err != nil {
		t.Fatal(err)
	}
	// member 258 (chunk 2): plain, clean.
	w, err = zw.Create("last/Passwords.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("URL: https://l.example\nUSER: u\nPASS: p\n")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outer, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	zr, err := zipenc.OpenReader(outer)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()

	tmp := t.TempDir()
	p := NewProgress()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ec := extractCtx{
		passwords: []string{""},
		tempDir:   tmp,
		display:   outer,
		p:         p,
		emit:      func(Credential) {},
		onIssue: func(string, IssueKind, error) {
			// First issue = member 257's replay inside the final chunk's
			// merge, when no task can report ctxErr anymore.
			cancel()
		},
		sem: make(chan struct{}, 2),
	}
	_, err = readZipMembersParallel(ctx, zr.File, nil, ec, "", newCreditor(p, 1<<20, 1))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RED 03.1: cancellation during the last chunk's merge returned %v, want context.Canceled", err)
	}
}

// 03.2 — the slot lend/reclaim bracket (archive.go:1109-1111) covers the
// whole parallel call including merge/replay, with no deferred reclaim: a
// parent-side unwind (panic during the merge's replay/emit) skips the
// compensating send and the borrowed extraction slot is lost. Acceptance:
// no missing slot after a panic.
func TestVerdict032_panic_skips_slot_reclaim(t *testing.T) {
	path := buildBigZip(t, 9, nil) // >= minParallelZipMembers
	sem := make(chan struct{}, 2)
	sem <- struct{}{} // the worker's own slot, as the engine worker holds one
	// (released manually at the end — a deferred release would hang if a RED
	// Fatalf fires while the borrowed token is lost.)
	ec := extractCtx{
		passwords: []string{""},
		tempDir:   t.TempDir(),
		display:   path,
		emit:      func(Credential) { panic("verdict 03.2: emit callback panic during merge replay") },
		onIssue:   func(string, IssueKind, error) {},
		sem:       sem,
	}
	runErr := func() (err error) {
		defer recoverAsError(&err, ec)
		_, err = readArchiveCredentials(context.Background(), path, ec, fileWeight(path))
		return err
	}()
	if runErr == nil {
		t.Fatalf("emit-callback panic must surface as a run error")
	}
	// The worker's own slot is the only one that may remain held: at HEAD the
	// borrowed slot was consumed by the lend and never reclaimed, so the
	// channel is empty. No blocking defer here — Fatalf's Goexit must not
	// wait on a token that never comes back.
	if got := len(sem); got != 1 {
		t.Fatalf("RED 03.2: extraction slot lost across the parent-side panic unwind: len(sem)=%d, want 1 (worker slot only; borrowed slot never reclaimed)", got)
	}
	<-sem
}

// 04.3 — tree leaves are opened with O_CREATE|O_WRONLY|O_TRUNC
// (envcopy.go:763) instead of O_EXCL: an existing file at the leaf
// destination is silently truncated. Acceptance: new tree files are created
// exclusively.
func TestVerdict043_tree_leaf_overwrites_existing(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dest := filepath.Join(dir, "dest.bin")
	if err := os.WriteFile(src, []byte("NEW"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("OLD"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := copyTree(src, dest, nil); err == nil {
		t.Fatalf("RED 04.3: tree leaf copy overwrote an existing destination (O_TRUNC, not O_EXCL)")
	}
	if got, rerr := os.ReadFile(dest); rerr != nil || string(got) != "OLD" {
		t.Fatalf("RED 04.3: existing destination contents replaced: %q (%v)", got, rerr)
	}
}

// verdictErrReader always fails, simulating a decode/I-O failure mid-drain.
type verdictErrReader struct{ err error }

func (r verdictErrReader) Read(p []byte) (int, error) { return 0, r.err }

// 05.1 — for an already-dropped prefix, stage() drains the reader and
// returns (true, nil) (telegram.go:203-205): a failed drain reports clean
// consumption. Acceptance: failed discard cannot report clean consumption.
func TestVerdict051_dropped_prefix_drain_error_silent(t *testing.T) {
	copier := NewEnvCopier(filepath.Join(t.TempDir(), "env-dest"), nil, EnvCopyMaxLen)
	tg := newTdataStager(copier)
	defer tg.cleanup()
	if consumed, err := tg.stage("Victim/tdata/key_datas", strings.NewReader("x")); !consumed || err != nil {
		t.Fatalf("setup stage: consumed=%v err=%v", consumed, err)
	}
	tg.dropPrefix("Victim/tdata")
	boom := errors.New("verdict 05.1: decoder read failure")
	consumed, err := tg.stage("Victim/tdata/other.bin", verdictErrReader{err: boom})
	if !consumed {
		t.Fatalf("dropped-prefix member must still be consumed (drained)")
	}
	if err == nil {
		t.Fatalf("RED 05.1: failed drain of an already-dropped prefix reported clean consumption (true, nil); want the drain error surfaced")
	}
}

// 05.2 — dropPrefix marks the prefix dropped in memory and ignores the
// RemoveAll result (telegram.go:309-317); promote() walks the staging root
// and never consults the dropped set (telegram.go:326-346), so a rejected
// prefix whose on-disk cleanup failed is still published. Acceptance: a
// surviving rejected prefix is never published.
func TestVerdict052_failed_removal_publishes_rejected(t *testing.T) {
	copier := NewEnvCopier(filepath.Join(t.TempDir(), "env-dest"), nil, EnvCopyMaxLen)
	tg := newTdataStager(copier)
	defer tg.cleanup()
	if consumed, err := tg.stage("Victim/tdata/key_datas", strings.NewReader("session")); !consumed || err != nil {
		t.Fatalf("setup stage: consumed=%v err=%v", consumed, err)
	}
	tdataDir := filepath.Join(tg.root, safeRelPath("Victim/tdata"))
	if err := os.Chmod(tdataDir, 0o550); err != nil { // RemoveAll of children now fails
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tdataDir, 0o750) })
	tg.dropPrefix("Victim/tdata") // removal fails silently (telegram.go:315)
	if _, serr := os.Stat(filepath.Join(tdataDir, "key_datas")); serr != nil {
		t.Skipf("could not stage the removal failure (RemoveAll succeeded): %v", serr)
	}
	copier.Start()
	promoteErr := tg.promote(copier)
	es := copier.Close()
	if promoteErr == nil && es.DirsCopied != 0 {
		t.Fatalf("RED 05.2: rejected prefix published after a failed discard cleanup (DirsCopied=%d, promoteErr=%v)", es.DirsCopied, promoteErr)
	}
}

// 07.1 — oldStyleRarSet derives the set head "<base>.rar" from a named
// continuation and prepends it WITHOUT proving it exists (volumes.go:51-57,
// 92-96). A nonexistent inferred name must not enter the work set (and from
// there, the removal candidates). Acceptance: reject inferred nonexistent
// heads before creating work items.
func TestVerdict071_inferred_head_not_on_disk(t *testing.T) {
	dir := t.TempDir()
	cont := filepath.Join(dir, "foo.r00")
	if err := os.WriteFile(cont, []byte("continuation bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The head "foo.rar" deliberately does NOT exist.
	set := oldStyleRarSet(cont)
	if len(set) == 0 {
		// Post-fix acceptance: the inferred head was refused (nil), so the
		// continuation stays on the orphan path — this IS the fix, not a
		// setup failure.
		return
	}
	for _, p := range set {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("RED 07.1: set contains a nonexistent inferred head %q (%v); inferred names must be proven on disk", p, err)
		}
	}
}
