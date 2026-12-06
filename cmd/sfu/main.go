package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/badge"
	"github.com/snowx-dev/SnowFastULP/internal/bell"
	"github.com/snowx-dev/SnowFastULP/internal/cliargs"
	"github.com/snowx-dev/SnowFastULP/internal/config"
	"github.com/snowx-dev/SnowFastULP/internal/console"
	"github.com/snowx-dev/SnowFastULP/internal/exitcode"
	"github.com/snowx-dev/SnowFastULP/internal/fileabort"
	"github.com/snowx-dev/SnowFastULP/internal/history"
	"github.com/snowx-dev/SnowFastULP/internal/monitortable"
	"github.com/snowx-dev/SnowFastULP/internal/outdir"
	"github.com/snowx-dev/SnowFastULP/internal/pathident"
	"github.com/snowx-dev/SnowFastULP/internal/selfupdate"
	"github.com/snowx-dev/SnowFastULP/internal/termctl"
	"github.com/snowx-dev/SnowFastULP/internal/tuistat"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
	"github.com/snowx-dev/SnowFastULP/internal/version"
)

// reg is the shared terminal restore/exit registry: the live frame registers
// its teardown via Set, and every exit path (graceful ExitWithCode, force-exit
// on a second Ctrl-C, cleanup timeout, fatal/usage) routes through it so the
// alt-screen is always left cleanly. ulpengine.PrintManualCleanupHint prints
// stranded scratch paths on a force-exit.
var reg = termctl.New(os.Stderr, ulpengine.PrintManualCleanupHint)

var bellEnabled bool

// outputMode captures which output sink the run targets and whether it's a
// dry-run preview. Kept pure so the -o / -od / -odr mutual-exclusion and
// config-odr rules are unit-testable independently of main()'s exit path.
type outputMode struct {
	destDedup   bool // -od or -odr: incremental dedup against a library
	dryRun      bool // -odr: write nothing, just preview
	outArg      string
	outFlagName string // "-o" | "-od" | "-odr", for error messages
}

// resolveOutputMode enforces the -o / -od / -odr mutual exclusion and the
// config-odr-on-od rule. odPassed/odrPassed are whether the user set those
// flags on the CLI (flag.Visit); odrCfg is the resolved [sfu].odr bool.
func resolveOutputMode(out, outDedup, outDryRun string, odPassed, odrPassed, odrCfg bool) (outputMode, error) {
	outCount := 0
	if out != "" {
		outCount++
	}
	if outDedup != "" {
		outCount++
	}
	if outDryRun != "" {
		outCount++
	}
	if outCount > 1 {
		return outputMode{}, fmt.Errorf("-o, -od, and -odr are mutually exclusive; pick one")
	}
	if odPassed && strings.TrimSpace(outDedup) == "" {
		return outputMode{}, fmt.Errorf("-od requires a directory path; got empty string")
	}
	if odrPassed && strings.TrimSpace(outDryRun) == "" {
		return outputMode{}, fmt.Errorf("-odr requires a directory path; got empty string")
	}
	m := outputMode{outArg: out, outFlagName: "-o"}
	if outDedup != "" {
		m.destDedup = true
		m.outArg = outDedup
		m.outFlagName = "-od"
	}
	if outDryRun != "" {
		m.destDedup = true
		m.dryRun = true
		m.outArg = outDryRun
		m.outFlagName = "-odr"
	}
	// config odr=true flips dry-run on a -od run, reusing the od path.
	if !m.dryRun && odrCfg {
		if !m.destDedup {
			return outputMode{}, fmt.Errorf("[sfu] odr=true requires a library path; set [sfu].od or pass -od/-odr DIR")
		}
		m.dryRun = true
		m.outFlagName = "-odr"
	}
	return m, nil
}

// outputUnderInputTree is the shared nesting predicate (internal/outdir
// UnderInputTree); kept here under the local name so the -del wording site
// stays readable.
func outputUnderInputTree(outDir, inputDir string) (bool, error) {
	return outdir.UnderInputTree(outDir, inputDir)
}

// rejectDelOutputInInputTree is the RR-6.6 refusal: uncompressed output
// inside the scanned input tree is rediscovered by the next -del run and
// deleted as a "source". Shared by the one-shot run and the -monitor
// session start (whose per-unit runs see a FILE input and skip the check).
func rejectDelOutputInInputTree(outDirAbs, inputDir string) error {
	under, err := outputUnderInputTree(outDirAbs, inputDir)
	if err != nil {
		return err
	}
	if under {
		return fmt.Errorf("-del with uncompressed output cannot nest the output directory inside the input tree: %s is the same as or inside %s; a rerun would collect and delete the previous sfu_*.txt output. Use -zst (compressed output is not a .txt candidate; with -shared-zst on, place any .zst output outside the input tree) or place the output outside the input tree.", outDirAbs, inputDir)
	}
	return nil
}

// sfuBadgeProtected is the -badge guard's protected set: every durable
// artifact the run owns — inputs, the loaded config, -parse-rules, the
// -o/-od/-odr destinations, the -json FILE target, the history database.
// The one-shot run and the -monitor session start both build it here so the
// two lists cannot drift; it must stay a superset of what
// rejectJSONOutInputCollision refuses (TestBadgeProtectedCoversJSONGuard).
func sfuBadgeProtected(cfg *runConfig, inputs ...string) []string {
	protected := append([]string(nil), inputs...)
	for _, p := range []string{cfg.configPath, cfg.parseRules, cfg.out, cfg.outDedup, cfg.outDryRun} {
		if strings.TrimSpace(p) != "" {
			protected = append(protected, p)
		}
	}
	// -od/-odr are directories by semantic even before they exist (a fresh
	// library): the dir-intent spelling lets the guard's directory arm see
	// them via outdir.IsDirHint; the guard trims it from the message.
	for _, p := range []string{cfg.outDedup, cfg.outDryRun} {
		if strings.TrimSpace(p) != "" {
			protected = append(protected, p+string(os.PathSeparator))
		}
	}
	if cfg.jsonTarget != "" && (cfg.jsonTarget != "-" || cfg.jsonLiteral) {
		protected = append(protected, cfg.jsonTarget)
	}
	if cfg.historyPath != "" {
		if paths, err := history.EffectiveDatabasePaths(cfg.historyPath); err == nil {
			protected = append(protected, paths...)
		}
	}
	return protected
}

// joutRef carries the -json stream into main's panic hook once it
// exists, so a mid-run panic still emits the error terminal before the
// crash, and into fatalf/usagef so os.Exit paths close the stream. It is set
// only after Start returned; before that it is nil and every exit is a
// no-op for the stream. Package scope because os.Exit funnels in fatalf and
// usagef are package-level.
var joutRef *jsonOut

// tuiStop tears down the live TUI monitor (alt-screen frame) before fatal or
// usage prose: prose written while the alt-screen is up vanishes when the
// registry restores the terminal at the exit seam. Set in the per-run unit
// as soon as the monitor can be running (after Resolve, before the run); nil
// and no-op before that. Package scope because fatalf and usagef are.
var tuiStop func()

// runConfig carries the per-invocation flag surface into the per-run unit
// (runOnce). Values are copied in main() after the config merge; -monitor
// builds a per-file copy with Input swapped (§II.5).
type runConfig struct {
	Input string // the input path this run ingests (file or directory)

	// Inputs, when non-empty, is the EXACT source list this run ingests —
	// the monitor's coalesced poll-batch (2026-11-30 owner decision: a
	// poll that finds N ready files runs them as ONE run, one library
	// load). Nil in one-shot mode: runOnce collects from Input exactly as
	// before, byte-identical.
	Inputs []string

	out, outDedup, outDryRun    string
	odPassed, odrPassed, odrCfg bool

	workers, dedupW, buckets int
	tempDir                  string
	noTUI, zst               bool
	splitZst                 int64
	splitZstPassed           bool
	delSrc                   bool
	// sharedZst is the resolved shared-.zst-ingest state: the -shared-zst
	// pro param combined with the [sfu] shared_zst_ingest kill switch
	// (config false wins over the pro param; see resolveSharedZst).
	sharedZst               bool
	noURI, loose            bool
	parseDelims, parseRules string
	noEncodingSniff         bool
	noFastPath              bool
	debug, debugReject      bool
	historyOn               bool
	historyPath             string
	// configPath is the config file the -config loader actually loaded,
	// exactly as it resolved it ("" = nothing loaded — a missing default
	// config adds nothing). The badge guards protect it: the badge write
	// truncates its target at end of run, so a -badge naming the config
	// would replace the config with the SVG (2026-11-22 review F1).
	configPath  string
	jsonTarget  string
	jsonLiteral bool // -json=file:- escaped a literal file named "-"
	badge       string
	jsonEvery   time.Duration
	bell        bool

	// -monitor / -silent wiring (§II.4, §II.6).
	monitor    bool
	silent     bool // quiet on BOTH streams; usage errors + exit codes survive
	quietRecap bool // suppress the per-run human recap surfaces
	showTable  bool // -monitor renders the session table on stderr

	vtOK          bool
	updateChecker *selfupdate.Checker

	// -monitor session plumbing (nil in one-shot mode): the session signal
	// context the loop owns, and the -json FILE writer opened once per
	// invocation (§II.7).
	sessionCtx         context.Context
	sessionSignaled    func() bool
	jsonSessionWriter  io.Writer
	monitorDiagnostics io.Writer
	// engineSink, when non-nil, receives the per-run engine objects so the
	// session table's live percentage can read them (§II.5); one-shot mode
	// leaves it nil and the run builds a private tuiEngine.
	engineSink *tuiEngine
}

// runResult is the terminal outcome of one per-input run through the
// extracted unit (§II.8): every former os.Exit/fatalf path in the one-shot
// body returns one of these instead, so the -monitor loop can keep watching
// after a failed file (§II.5) — non-signal failures are not marked seen and
// retry on the next poll. The non-monitor arm maps exit straight back to the
// registry exit (byte-identical to the pre-extraction flow).
type runResult struct {
	exit     int // process exit code: 0 clean, 130 signal, 1/2/4 failure classes
	failure  monitorFailure
	signaled bool     // a user signal ended the run (loop: stop row + exit 130)
	u, d, r  int64    // table data columns for this run (§II.11)
	outputs  []string // the run's actual generated artifact paths
	// skipped: the history check completed every source — no run happened.
	// The monitor loop counts these in the skipped badge; one-shot ignores it.
	skipped bool
	// delOK: the -del preconditions that live inside the run (not a dry-run
	// and the outcome reached the clean return, which implies the history
	// commit succeeded or history is off). The -monitor loop deletes a unit
	// only when exit == 0, !skipped, and this holds — the same gate one-shot
	// deletion enforces inline.
	delOK bool
	// historyCandidates are this run's history.Candidate entries (one per
	// parsed input), handed to the monitor loop so its per-unit -del reuses
	// the staged-deletion helpers. Set only under -monitor -del with history.
	historyCandidates []history.Candidate
	// lateHits are the run's OWN history-check hits under -monitor
	// (coalescing): members of a coalesced batch that became history hits
	// between the loop's batch precheck and this run. The loop skip-counts
	// and purges them per member; empty outside -monitor.
	lateHits []history.Candidate
	// rejectedPaths are this run's all-rejected input sources (canonical
	// path keys — M01 middle path, 2026-11-30): the monitor retains these
	// members — no -del, no deleteMonitorUnit, seen-marked so the session
	// never re-runs them. Empty unless the parse rejected at least one line
	// of the source without accepting any. Under -monitor a whole-batch
	// all-reject run parks (2026-12-03): the members recorded rejected-seen
	// ride the same field, and the loop's failure arm takes the park
	// disposition instead of the retry.
	rejectedPaths []string
	// linesRead / linesAccepted fold the run's parse counters (m.LinesRead /
	// m.LinesAccepted) so the -monitor loop can classify a deterministic
	// format rejection (exit 4, read>0, accepted==0 — the park class,
	// 2026-12-03) without touching the engine: the loop's engine pointers
	// are cleared right after the run returns, so the counters must ride the
	// result. Zero on the arms that return before the counter fold (run
	// errors, prepare-history errors) — exactly right, those must never
	// classify as park.
	linesRead     int64
	linesAccepted int64
	// rejectedStats carries the per-source line accounting (park/rejected
	// issues detail, 2026-12-03) keyed by the SAME canonical path keys as
	// rejectedPaths. The loop's issue lines are monitor-authored (the tee
	// never sees child-run diagnostics), so the numbers must ride the
	// result. Nil when no source is all-rejected.
	rejectedStats map[string]ulpengine.SourceLineStats
	// Clean-run snapshot fields for the -monitor session summary: the
	// library state after THIS run (libraryLineCountTotal — the bordered
	// `N lines in library` box's number; odLibrary mirrors renderODSummary's
	// -od-archives condition), and the engine's committed output paths
	// (r.OutputPaths — NOT outputs, which also carries the debug/reject
	// artifacts) for the summary's Output footer. Zero on every failed path.
	libraryTotal int64
	odLibrary    bool
	// odScanOK/odFailed feed the item-64 (a) `Library loaded` badge latch:
	// the od scan completed (r.OdResult non-nil) vs a real library-load
	// failure (engine Resolved.OdFailed). A signaled arm's bare runResult
	// carries both false → a no-op latch write.
	odScanOK    bool
	odFailed    bool
	outputPaths []string
}

func main() {
	// A panic anywhere below (e.g. inside ulpengine.Run) would otherwise crash
	// with the alt-screen still up and the cursor hidden. Restore first, then
	// re-panic so the stack trace prints on a clean screen. No-op until the
	// monitor installs the hook.
	defer func() {
		if r := recover(); r != nil {
			reg.Restore()
			if joutRef != nil {
				joutRef.stop(tuistat.EventError, fmt.Sprintf("panic: %v", r))
			}
			panic(r)
		}
	}()

	// enable VT processing on Windows so TUI ANSI renders. no-op on Unix.
	// vtOK is false only on a legacy console that can't render ANSI, which
	// forces plain mode below so escapes never leak as raw text.
	vtOK := console.EnableVT()

	// flag.Usage is the trivial-error footer: a single hint line, not the
	// full help dump — the full help stays on explicit -h (printHelp). The
	// flag package also calls it after a parse error (ExitOnError), so
	// undefined or malformed flags stay short too.
	flag.Usage = func() { fmt.Fprintln(os.Stderr, "run with -h for help") }

	// resolve --version before loading cfg so bad cfg
	// doesnt block diagnostic output
	if cliargs.IsVersionRequest(os.Args[1:]) {
		fmt.Printf("SnowFastULP %s\n", version.String)
		return
	}

	// `update` / `upgrade`: replace installed SnowFast binaries with the latest release.
	// Handled before --help so `sfu update --help` reaches the update subcommand's
	// own help text instead of the generic top-level help. Also before cfg load so a
	// bad config can't block self-update.
	if handled, err := selfupdate.Dispatch(os.Args[1:], version.String, os.Stdout); handled {
		if err != nil {
			fatalf("%v", err)
		}
		return
	}

	if cliargs.IsHelpRequest(os.Args[1:]) {
		printHelp(filepath.Base(os.Args[0]), os.Stdout)
		reg.ExitWithCode(0)
	}

	// Gate color on stderr (the TUI + summary target): a redirected stderr log
	// must never accumulate ANSI escapes even when stdout is a TTY.
	applyStderrColorProfile()

	config.EnsureMigrated(os.Args[1:], version.String, os.Stderr)
	fileCfg, err := config.LoadFromArgv(os.Args[1:])
	if err != nil {
		// Usage class (internal/exitcode: invalid configuration = exit 2):
		// a bad or nonexistent config file is operator-fixed invocation
		// data (qa-bench item 119 row 7 reconciliation).
		usagef("%v", err)
	}

	out := flag.String("o", "", "output directory (default: CWD; see -h for file naming)")
	outDedup := flag.String("od", "", "output directory with incremental dedup against past sfu_*.txt.zst archives in the same dir (auto-enables -zst; mutually exclusive with -o)")
	outDryRun := flag.String("odr", "", "like -od but writes nothing: preview what a run would add to the library (auto-enables -zst; mutually exclusive with -o and -od)")
	workers := flag.Int("workers", 0, "phase-1 parser goroutines (0=auto)")
	workersAlias := flag.Int("j", 0, "alias for -workers")
	dedupW := flag.Int("dedup", 0, "phase-2 dedup goroutines (0=auto)")
	buckets := flag.Int("buckets", 0, "override adaptive bucket count (0=auto)")
	tempDir := flag.String("temp-dir", "", "directory for shard temp files (default: same dir as -o)")
	noTUI := flag.Bool("no-tui", false, "disable live TUI; print plain summary at end")
	zst := flag.Bool("zst", false, "compress output with zstd (highly efficient and searchable)")
	splitZst := flag.Int64("split-zst", ulpengine.DefaultZstChunkLines, "with -zst: split every N unique lines (default ~1.5GB/part); 0=single archive")
	sharedZst := flag.Bool("shared-zst", false, "also ingest shared .zst ingest archives found in the input (opt-in; [sfu] shared_zst_ingest overrides)")
	delSrc := flag.Bool("del", false, "after success, delete all parsed input .txt files (irreversible)")
	noURI := flag.Bool("no-uri", false, "emit host:login:password (drop URL path/query)")
	loose := flag.Bool("loose", false, "high-recall parser: also accepts bare host/IP forms and other less precise shapes")
	parseDelims := flag.String("parse-delims", "", "replace built-in parser: split each line as url<SEP>login<SEP>password (exactly 3 fields; ignores -loose)")
	parseRules := flag.String("parse-rules", "", "replace built-in parser: file of regexps, one per line, with named groups url|host, login, password (ignores -loose)")
	noEncodingSniff := flag.Bool("no-encoding-sniff", false, "skip BOM detection; treat all inputs as UTF-8 (debug / A-B benchmark)")
	noFastPath := flag.Bool("no-fast-path", false, "disable the single-goroutine fast path (debugging)")
	debug := flag.Bool("debug", false, "write structured job debug log in current working directory (CWD at start)")
	debugReject := flag.Bool("debug-reject", false, "append parser-rejected lines to a file in CWD")
	noUpdateCheck := flag.Bool("no-update-check", false, "disable background update availability check")
	bellOn := flag.Bool("bell", false, "play a short sound when the run finishes")
	historyOn := flag.Bool("history", false, "skip sources already completed in the shared history database")
	historyPath := flag.String("history-path", "", "shared history SQLite database path (does not enable history)")
	jsonOutFlag := &cliargs.OutTarget{}
	flag.Var(jsonOutFlag, "json", "stream live stats as one JSON object per line: bare = stdout, =FILE = file")
	jsonEvery := flag.Duration("json-every", defaultJSONEvery, "update interval for -json")
	badgeFlag := &cliargs.BadgeTarget{}
	flag.Var(badgeFlag, "badge", "write a badge of the run results to this file or directory (bare: CWD)")
	monitorFlag := &cliargs.MonitorInterval{Default: monitortable.DefaultInterval}
	flag.Var(monitorFlag, "monitor", "watch the input directory at an optional poll interval (default 30s)")
	silentOn := flag.Bool("silent", false, "quiet mode: suppress live TUI, recaps, and interrupt prose on both streams; usage errors and -json survive")

	// The shared parser reads a bare -json followed by `-` as stdout plus a
	// `-` INPUT_PATH, which dies later with the unrelated "stdin not
	// supported" error. Reject the ambiguous spelling up front with the
	// targeted hint (sfl's guard, same wording).
	preArgv := config.StripConfigArgv(os.Args[1:])
	for i, arg := range preArgv {
		if arg == "--" {
			break
		}
		if arg == "-json" && i+1 < len(preArgv) && preArgv[i+1] == "-" {
			usagef("-json - is ambiguous; use bare -json or -json=- for stdout, or -json=file:- for a literal file named -")
		}
	}
	// Split before stripping -config so it can still separate a bare flag
	// from a following positional (e.g. -monitor -config FILE INPUT).
	flagArgs, positional := cliargs.SplitPositional(os.Args[1:], flag.CommandLine, "config")
	if err := flag.CommandLine.Parse(config.StripConfigArgv(flagArgs)); err != nil {
		// CommandLine defaults to ExitOnError, this branch only fires
		// if mode is ever switched. treat as usage failure
		reg.ExitWithCode(2)
	}
	visited := config.NewVisited()
	if err := fileCfg.ApplyHistory(visited, config.HistoryFlags{Enabled: historyOn, Path: historyPath}); err != nil {
		fatalf("%v", err)
	}
	if visited["history-path"] && strings.TrimSpace(*historyPath) == "" {
		usagef("-history-path requires a file or directory path; got empty string")
	}
	// Accept -j as an alias for -workers (sfs uses -j) so the same invocation
	// works across all three CLIs; explicit -workers wins.
	visited.ResolveIntAlias(workers, workersAlias, "workers", "j")
	var odrCfg bool
	monitorCfg := time.Duration(0)
	if err := fileCfg.ApplySFU(visited, config.SFUFlags{
		O: out, OD: outDedup, ODR: &odrCfg, TempDir: tempDir,
		Workers: workers, Dedup: dedupW, Buckets: buckets,
		SplitZst: splitZst,
		NoTUI:    noTUI, Zst: zst, Del: delSrc, NoURI: noURI,
		Loose: loose, NoEncodingSniff: noEncodingSniff,
		ParseDelims: parseDelims, ParseRules: parseRules,
		NoFastPath: noFastPath,
		Debug:      debug, DebugReject: debugReject,
		NoUpdateCheck: noUpdateCheck,
		Bell:          bellOn,
		JSONOut:       jsonOutFlag, JSONEvery: jsonEvery,
		Badge:   badgeFlag,
		Monitor: &monitorCfg,
	}); err != nil {
		fatalf("%v", err)
	}
	bellEnabled = *bellOn

	// A visited CLI flag (including -monitor=false) overrides config.
	monitorEvery, monitorErr := monitorFlag.Resolve()
	if monitorErr != nil {
		usagef("%v", monitorErr)
	}
	if !visited["monitor"] {
		monitorEvery = monitorCfg
	}
	monitorOn := monitorEvery > 0
	// -monitor implies history ON (§II.4): applied after the config merge,
	// before resolving the default history path.
	if monitorOn {
		*historyOn = true
	}
	if *historyOn && *historyPath == "" {
		resolved, err := config.DefaultHistoryPath()
		if err != nil {
			fatalf("history path: %v", err)
		}
		*historyPath = resolved
	}

	// -silent implies the -no-tui gate (§II.6): quiet mode covers both
	// streams, so the live screen (and its interrupt frames) never render.
	if *silentOn {
		*noTUI = true
	}

	// shared-zst enable state, resolved ONCE per process (both one-shot and
	// -monitor read it): [sfu] shared_zst_ingest is the kill switch and
	// wins over the -shared-zst pro param.
	sharedZstEnabled := resolveSharedZst(fileCfg.SFU.SharedZstIngest, *sharedZst)

	var inputArg string
	switch len(positional) {
	case 0:
		// no CLI positional, try [sfu].input from config
		cfgInput, err := fileCfg.ResolvedSFUDir("input")
		if err != nil {
			fatalf("%v", err)
		}
		if cfgInput == "" {
			cfgHint := "set [sfu].input in your config or pass INPUT_PATH on the CLI"
			if fileCfg.Path() != "" {
				cfgHint = fmt.Sprintf("set [sfu].input in %s or pass INPUT_PATH on the CLI", fileCfg.Path())
			}
			fmt.Fprintf(os.Stderr, "sfu: no input path provided; %s\n", cfgHint)
			flag.Usage()
			reg.ExitWithCode(2)
		}
		inputArg = cfgInput
	case 1:
		inputArg = positional[0]
	default:
		fmt.Fprintf(os.Stderr, "sfu: expected exactly one input path; got %d\n", len(positional))
		flag.Usage()
		reg.ExitWithCode(2)
	}

	// -monitor watches a directory, never a single file.
	if monitorOn {
		if info, statErr := os.Stat(inputArg); statErr != nil || !info.IsDir() {
			usagef("-monitor input must be a directory to watch: %s", inputArg)
		}
	}

	updateChecker := selfupdate.NewChecker(version.String, os.Args[0], *noUpdateCheck)
	// The update availability check is a per-process concern (§II.8): start it
	// once here instead of per run, so a monitored session does not restart it
	// for every ingested file.
	updateChecker.Start()

	cfg := runConfig{
		Input:           inputArg,
		out:             *out,
		outDedup:        *outDedup,
		outDryRun:       *outDryRun,
		odPassed:        visited["od"],
		odrPassed:       visited["odr"],
		odrCfg:          odrCfg,
		workers:         *workers,
		dedupW:          *dedupW,
		buckets:         *buckets,
		tempDir:         *tempDir,
		noTUI:           *noTUI,
		zst:             *zst,
		splitZst:        *splitZst,
		splitZstPassed:  visited["split-zst"],
		delSrc:          *delSrc,
		sharedZst:       sharedZstEnabled,
		noURI:           *noURI,
		loose:           *loose,
		parseDelims:     *parseDelims,
		parseRules:      *parseRules,
		noEncodingSniff: *noEncodingSniff,
		noFastPath:      *noFastPath,
		debug:           *debug,
		debugReject:     *debugReject,
		historyOn:       *historyOn,
		historyPath:     *historyPath,
		configPath:      fileCfg.Path(),
		jsonTarget:      jsonOutTarget(jsonOutFlag),
		jsonLiteral:     jsonOutFlag.Literal,
		jsonEvery:       *jsonEvery,
		bell:            *bellOn,
		badge:           badgeFlag.String(),
		monitor:         monitorOn,
		silent:          *silentOn,
		// 4th review fix 1: -silent is quiet in ONE-SHOT mode too — the
		// monitor branch below overrides this for its own display matrix,
		// but a plain `sfu -silent INPUT` used to print the full recap.
		quietRecap:    *silentOn,
		vtOK:          vtOK,
		updateChecker: updateChecker,
	}

	if monitorOn {
		// Display matrix (§II.4/§II.6): the session table replaces the per-run
		// recap surfaces on a capable setup; -no-tui keeps plain per-run
		// recaps and drops the table; -silent drops both. ANY enabled -json
		// target also drops the table (§II.7, external review M8): NDJSON is
		// THE output under -json — the stream lands on stdout or its FILE,
		// never as a table on stderr — so the plain per-run recaps stay.
		cfg.showTable = !cfg.noTUI && !cfg.silent && cfg.jsonTarget == ""
		cfg.quietRecap = cfg.silent || cfg.showTable
		runMonitorSession(&cfg, inputArg, monitorEvery)
		return
	}

	res := runOnce(cfg)
	if res.exit != 0 {
		reg.ExitWithCode(res.exit)
	}
}

// runOnce is the per-run unit (§II.8): the whole one-shot flow that used to
// live inline in main(), from input collection to the final summary. Every
// os.Exit/fatalf path returns a runResult instead so the -monitor loop can
// call it once per approved file with a fresh run identity — started, runID,
// and stamp are minted HERE, per run (v6 blocker 3), never per process.
//
// One-shot mode passes session zero-values (sessionCtx nil): the run then owns
// its signal context exactly as before, so the non-monitor flow is
// byte-identical and pinned by the existing suite.
func runOnce(cfg runConfig) runResult {
	// The run's -json stream and the fatal/usage outcome helpers. The
	// helpers print exactly what fatalf/usagef print (minus the exit) and
	// return the outcome instead (§II.8); joutStarted is this run's stream,
	// set once Start returned — the guard mirrors fatalf's joutRef check.
	// tuiStop is not needed: every fatal site below runs before the live
	// monitor can be up.
	diagnostic := cfg.monitorDiagnostics
	if diagnostic == nil {
		diagnostic = os.Stderr
	}
	var jout, joutStarted *jsonOut
	// genArtifacts collects this run's artifact paths OUTSIDE the engine's
	// outputs — the -debug log and the -debug-reject recorder file — as they
	// are minted below. They ride every returned runResult, clean OR failed
	// (external review H3): a reject file is a .txt, so under -monitor with
	// CWD inside the watched tree each poll's rejects would otherwise come
	// back as the next poll's candidates and multiply.
	var genArtifacts []string
	failRunResult := func(format string, args ...any) runResult {
		res := failRunResult0(joutStarted, diagnostic, format, args...)
		res.outputs = append(res.outputs, genArtifacts...)
		return res
	}
	usageRunResult := func(format string, args ...any) runResult {
		res := usageRunResult0(joutStarted, diagnostic, format, args...)
		res.outputs = append(res.outputs, genArtifacts...)
		return res
	}

	cwd, err := os.Getwd()
	if err != nil {
		return failRunResult("getwd: %v", err)
	}

	// Per-run identity (v6 blocker 3): fresh started/runID/stamp for every
	// invocation so per-file runs never reuse output or debug artifact names.
	started := time.Now()
	runID, err := ulpengine.NewRunID()
	if err != nil {
		return failRunResult("%v", err)
	}
	stamp := ulpengine.RunStamp(started, runID)

	// The exact source list wins when set (monitor coalescing); otherwise
	// collect from the input path exactly as one-shot always did. The
	// shared-zst opt-in widens the collector's candidate extensions (.zst
	// beside .txt); the disabled path is byte-identical.
	var inputs []string
	var danglingInputs []string
	if len(cfg.Inputs) > 0 {
		inputs = cfg.Inputs
	} else {
		var cerr error
		inputs, danglingInputs, cerr = ulpengine.CollectInputsExDangling(cfg.Input, cfg.sharedZst)
		if cerr != nil {
			// Exit-code policy (internal/exitcode): "no .txt files found under X"
			// is nothing-discovered, the same class sfl exits 4 for — not a hard
			// runtime error. Message text is unchanged; only the code moved 1 → 4.
			if strings.Contains(cerr.Error(), "no .txt files found under: ") {
				fmt.Fprintf(diagnostic, "sfu: input: %v\n", cerr)
				return runResult{exit: exitcode.NothingUsable}
			}
			return failRunResult("input: %v", cerr)
		}
		// Fail-open (qa-bench item 119 row 3): dangling symlinks are skipped,
		// not fatal; the warn names the actual cause (an input problem, not
		// the config).
		for _, dangled := range danglingInputs {
			// Fail-open (qa-bench item 119 row 3): a dangling symlink is a
			// skip with a warn that names the actual cause — the diagnostic
			// stream already routes to stderr outside the TUI.
			fmt.Fprintf(diagnostic, "sfu: dangling symlink skipped: %s (no such file or directory)\n", dangled)
		}
		if len(inputs) == 0 && len(danglingInputs) > 0 {
			// Every candidate was a dangling symlink: the nothing-discovered
			// class (exit 4), not a hard runtime error — the same policy as
			// the "no .txt files found" arm above.
			fmt.Fprintf(diagnostic, "sfu: input: no usable files (all candidates were dangling symlinks)\n")
			return runResult{exit: exitcode.NothingUsable}
		}
	}
	// Shared .zst candidates verify their ride-along sidecars BEFORE
	// anything opens: a sidecar that disagrees with the archive bytes
	// (torn share, cross-named pairing) refuses the run with no partial
	// library state. Classification: nothing-usable (the same class a
	// garbage .txt lands in) with the refusal line on the diagnostic
	// stream — never a hard exit, and the monitor's deterministic-failure
	// semantics keep applying.
	if cfg.sharedZst {
		if verr := verifySharedZstSidecars(inputs); verr != nil {
			fmt.Fprintf(diagnostic, "sfu: input: %v\n", verr)
			return runResult{exit: exitcode.NothingUsable}
		}
	}
	// The stream truncates its target before any input is read, so a target
	// that is (or lives under) an input would destroy data
	// (`sfu -json clob.txt clob.txt`). Refuse before anything is opened
	// or written.
	// A non-positive -json-every is an invocation error (M-11): validate it
	// here, on the usage path, so the later newJSONOut sites can treat every
	// remaining error as environmental (runtime exit 1).
	if cfg.jsonTarget != "" && cfg.jsonEvery <= 0 {
		return usageRunResult("invalid -json-every %v: must be positive", cfg.jsonEvery)
	}
	if err := rejectJSONOutInputCollision(cfg.jsonTarget, cfg.jsonLiteral, cfg.Input, inputs, cfg.parseRules); err != nil {
		return usageRunResult("%v", err)
	}
	// -badge must not overwrite an input: the badge write truncates its
	// target at end of run. Validate the RESOLVED write path (dir-hint)
	// before anything opens.
	if strings.TrimSpace(cfg.badge) != "" {
		// Same stamp the write below resolves with: guard and write must
		// name the identical file (CheckNoCollision validated path = the
		// file badge.Write writes).
		bp := badge.ResolveWriteTarget(cfg.badge, "sfu", stamp)
		// A coalesced monitor run leaves Input empty (the exact list is
		// Inputs); an empty entry must not join the protected set.
		protectedInputs := inputs
		if cfg.Input != "" {
			protectedInputs = append([]string{cfg.Input}, inputs...)
		}
		if err := badge.CheckNoCollision(bp, sfuBadgeProtected(&cfg, protectedInputs...)); err != nil {
			return usageRunResult("%v", err)
		}
	}
	// The stream also truncates its target before the history store opens,
	// so a target naming the effective history database or its WAL/SHM
	// sidecars would destroy the shared DB underneath the run. Resolve the
	// endpoints exactly as the store will and refuse before anything is
	// opened (the directory -history-path spelling resolves only at open).
	if cfg.historyOn {
		if hit := history.JSONOutHistoryCollision(cfg.jsonTarget, cfg.historyPath); hit != "" {
			return usageRunResult("invalid -json target %q: overlaps history database %q", cfg.jsonTarget, hit)
		}
	}

	// -o, -od, -odr mutually exclusive. -od does incremental dedup vs past
	// sfu archives and implies -zst (sidecar/regen only reads .zst).
	// -odr is -od's dry-run twin: same pipeline + stats, no library writes.
	// flag.Visit only iterates user-set flags, so explicit `-od ""` /
	// `-odr ""` show up while a missing flag doesnt
	mode, err := resolveOutputMode(cfg.out, cfg.outDedup, cfg.outDryRun, cfg.odPassed, cfg.odrPassed, cfg.odrCfg)
	if err != nil {
		return usageRunResult("%v", err)
	}
	destDedup := mode.destDedup
	dryRun := mode.dryRun
	outArg := mode.outArg
	outFlagName := mode.outFlagName
	zst := cfg.zst
	if destDedup && !zst {
		zst = true
	}
	// Shared-zst nesting guard (RR-6.6 class, resurrected by .zst
	// candidates): with the feature enabled, a .zst-output directory nested
	// inside the scanned input tree would rediscover the run's own
	// sfu_*.txt.zst output as a candidate. Dry-run is exempt (nothing is
	// written or re-ingested); resolution errors fall through to the
	// mode gate below.
	if nestDir := sharedZstNestingOutputDir(&cfg, cfg.Input); nestDir != "" {
		return usageRunResult("%v", rejectSharedZstOutputInInputTree(nestDir, cfg.Input))
	}

	// Validate custom parser configuration before history can take the all-hit
	// early return. Parser options are invocation errors regardless of whether
	// any source still needs processing.
	var (
		parser       ulpengine.LineParser
		parserDesc   string // TUI badge text, e.g. "delims '|'" or "rules (12)"
		looseIgnored bool
	)
	if cfg.parseDelims != "" && cfg.parseRules != "" {
		return usageRunResult("-parse-delims and -parse-rules are mutually exclusive")
	}
	if cfg.parseDelims != "" {
		p, err := ulpengine.NewDelimParser(cfg.parseDelims)
		if err != nil {
			return usageRunResult("parse delimiters: %v", err)
		}
		parser = p
		parserDesc = fmt.Sprintf("delims %q", cfg.parseDelims)
	} else if cfg.parseRules != "" {
		p, n, err := ulpengine.NewRegexRulesParser(cfg.parseRules)
		if err != nil {
			return usageRunResult("parse rules: %v", err)
		}
		parser = p
		parserDesc = fmt.Sprintf("rules (%d)", n)
	}
	if parser != nil && cfg.loose {
		// custom mode replaces the built-in parser wholesale; -loose has no
		// effect. Discreet notice (TUI badge + one stderr line), not an error.
		looseIgnored = true
		fmt.Fprintf(diagnostic, "warning: -loose ignored (custom parser: %s)\n", parserDesc)
	}

	// Signal handling: one-shot mode owns the signal context as before
	// (installed before history hashing so a large preflight read is
	// cancellable just like the parser pipeline); monitor mode derives a
	// per-run child from the session context the loop owns (§II.5), so one
	// Ctrl+C stops the whole session and a second one is the termctl force
	// exit.
	var (
		ctx      context.Context
		cancel   context.CancelFunc
		signaled func() bool
	)
	if cfg.sessionCtx != nil {
		ctx, cancel = context.WithCancel(cfg.sessionCtx)
		signaled = cfg.sessionSignaled
	} else {
		ctx, cancel, signaled = reg.SignalContext()
	}
	defer cancel()

	// Track open file handles so a graceful Ctrl-C can unstick reads blocked on
	// slow storage; WatchInterrupt force-exits if cleanup overruns the grace.
	files := &fileabort.Registry{}
	ctx = fileabort.WithContext(ctx, files)
	go reg.WatchInterrupt(ctx, files, signaled)

	var (
		historyStore     history.Store
		preparedHistory  *historyPreparation
		historyProgWrite io.Writer
	)

	// TUI monitor wiring. The monitor starts after Resolve and the preflight
	// prompt, right before the run: the sampled history check renders on the
	// inline pre-pass bar instead, so the alt-screen session only ever spans
	// the run itself.
	tuiEng := cfg.engineSink
	if tuiEng == nil {
		tuiEng = &tuiEngine{}
	}
	doneCh := make(chan struct{})
	// -no-tui hides the live screen only. -json hides it only when the
	// stream target is stdout and stdout is a terminal. The end summary still
	// prints on stderr. The config merge has already run, so this covers
	// json_out in the file too. -monitor always suppresses the per-run
	// alt-screen: the session table owns the display instead (§II.5).
	// A literal file:- target is a FILE for display gating too, never the
	// stdout sentinel.
	jsonDisplayTarget := cfg.jsonTarget
	if cfg.jsonLiteral {
		jsonDisplayTarget = ""
	}
	tuiOff := cfg.monitor || !tuistat.ShowLiveDisplay(
		cfg.noTUI,
		jsonDisplayTarget,
		stderrIsCharDevice(),
		stdoutIsCharDevice(),
		cfg.vtOK,
	)
	var monitorWG sync.WaitGroup
	monitorRunning := false
	startMonitor := func() {
		if tuiOff || monitorRunning {
			return
		}
		monitorRunning = true
		monitorWG.Add(1)
		go monitor(doneCh, started, tuiEng, signaled, &monitorWG)
	}
	stopMonitor := func() {
		if !monitorRunning {
			return
		}
		monitorRunning = false
		close(doneCh)
		monitorWG.Wait()
		doneCh = make(chan struct{})
	}
	tuiStop = stopMonitor
	// Resolve and validate the output flag BEFORE the history prehash: the
	// all-skip short-circuit below returns early, and a bad -o (no dir hint,
	// no trailing separator, not an existing directory) must be a usage error
	// even when every source is already completed — same validate-first order
	// as sfl. ResolveDir is read-only; EnsureReady stays after the skip so
	// skipped runs still create no output directory.
	outDir, autoMkdir, err := outdir.ResolveDir(outFlagName, outArg)
	if err != nil {
		return usageRunResult("%v", err)
	}
	outDirAbs, err := filepath.Abs(outDir)
	if err != nil {
		return failRunResult("resolve output dir: %v", err)
	}
	// Nesting guard: output resolved by either -o or -od into the scanned
	// input tree would be rediscovered as a source on the next run (the
	// recursive-ingest class the -del guard rejects below). The refusal is
	// scoped to the risk class (qa-bench item 119 row 2): the default
	// uncompressed sfu_*.txt output IS a .txt candidate, so it refuses; a
	// compressed (-zst) output is not a .txt candidate and stays allowed
	// while -shared-zst is off (the landed RR-6.6 design — the
	// sharedZstNestingOutputDir guard covers the .zst-candidate case when
	// the feature is on). Dry-run (-odr) writes nothing and stays exempt.
	// Usage-class refusal, before the history open or anything is created;
	// covers the -monitor session start too (same main path).
	if !dryRun && !(cfg.zst && !cfg.sharedZst) {
		under, uerr := outdir.UnderInputTree(outDirAbs, cfg.Input)
		if uerr != nil {
			return usageRunResult("%s cannot nest the output directory inside the input tree: %v; place the output outside the input tree.", outFlagName, uerr)
		}
		if under {
			return usageRunResult("%s cannot nest the output directory inside the input tree: %s is the same as or inside %s; a rerun would rediscover its own output as a source. Place the output outside the input tree.", outFlagName, outDirAbs, cfg.Input)
		}
	}
	if cfg.historyOn {
		historyStore, err = openSFUHistory(cfg.historyPath, dryRun)
		if disabled, isDisabled := history.IsDisabled(historyStore); isDisabled {
			// Fail open (owner contract): the run proceeds for its whole
			// lifetime without history — no dedup, no record. The database
			// file itself is never modified or deleted.
			fmt.Fprintf(os.Stderr, "history disabled: %v — dedup against history skipped, this run will not be recorded\n", disabled.Err)
		}
		if historyStore != nil {
			defer historyStore.Close()
		}
		// The interactive pre-pass surface draws only when the TUI would
		// draw: stderr is a terminal and the run is neither -no-tui,
		// -json, nor a legacy console. Pipes, logs, and JSON-stream
		// runs print nothing at all — no \r junk. The checking pass renders
		// on the inline pre-pass bar below; historyProgWrite also carries
		// the validating pass after the run.
		if !tuiOff {
			historyProgWrite = os.Stderr
		}
		// One emitter for the whole run, opened before the fingerprinting so
		// the stream starts in the checking-history phase with live byte
		// progress. joutRef arms main's panic hook for the history phase too.
		jout, err = cfg.openRunJSONOut(reg)
		if err != nil {
			// Target collisions and the interval were already refused above
			// with the usage code; whatever remains here (the stream file
			// cannot be opened) is environmental — runtime exit 1.
			return failRunResult("%v", err)
		}
		hist := &historyCounters{}
		jout.hc = hist
		jout.setEnvelope(stamp, inputs)
		jout.start()
		joutStarted = jout
		joutRef = jout
		// The sampled prehash is sub-second, so it renders on the inline
		// pre-pass bar (like validating) while stderr is still free; the
		// alt-screen monitor starts after Resolve, once extraction is
		// imminent.
		checkBar := newHistoryBar(historyProgWrite, "checking")
		stopBar := make(chan struct{})
		var barWG sync.WaitGroup
		if checkBar != nil {
			barWG.Add(1)
			go func() {
				defer barWG.Done()
				ticker := time.NewTicker(100 * time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-stopBar:
						return
					case <-ticker.C:
						checkBar.Update(int(hist.checked.Load()), int(hist.filesTotal.Load()), hist.bytesDone.Load(), hist.bytesTotal.Load())
					}
				}
			}()
		}
		prepared, err := prepareHistory(ctx, historyStore, inputs, hist)
		if checkBar != nil {
			close(stopBar)
			barWG.Wait()
			checkBar.Finish()
		}
		if err != nil {
			// ctx.Err at prehash = user Ctrl-C'd. exit 130 not "prepare history: ..."
			if ctx.Err() != nil {
				if !cfg.quietRecap {
					fmt.Fprintln(os.Stderr, "\ninterrupted")
				}
				jout.stop(tuistat.EventInterrupted, "")
				return runResult{exit: termctl.InterruptExitCode(), signaled: true}
			}
			res := failRunResult("prepare history: %v", err)
			res.failure = monitorHistoryError
			return res
		}
		preparedHistory = &prepared
		if len(prepared.PendingPaths) == 0 {
			// History-only early return: every source is already completed.
			// The stream opened with the run, so it closes here with the
			// full start → updates → done → summary sequence; the summary's
			// history block carries the checked/skipped tallies.
			//
			// The live frame comes down before any prose so the all-hit line
			// lands on the restored screen, never under the alt-screen.
			stopMonitor()
			// Mirror the full-run -del flow: deletion here is irreversible,
			// so both success and failure must report exactly which sources
			// were removed and which remain. Under -monitor the one-shot
			// history-only deletion never fires — the monitor loop owns
			// first-sight skip delete; runOnce still returns Hits so the
			// late-hit arm can stage-delete.
			deleteInputs := cfg.delSrc && !cfg.monitor
			var intended []string
			if deleteInputs && !dryRun {
				// rec 1 fail-safe gate (2026-11-30 owner): only entries
				// recorded from a successful run (processed-OK bit) delete
				// here. runHistoryOnly deletes through prepared.Candidates,
				// so the gate narrows the set before both the plan and the
				// staged delete; a gate failure drops everything (file kept).
				prepared.Candidates = processedOKAuthorized(historyStore, prepared.Candidates)
				_, roots, planErr := eligibleDeleteCandidates(prepared.Candidates, nil)
				if planErr != nil {
					// The formatted message (with the "history: plan deletion"
					// context) is what rides the JSON terminal.
					return failRunResult("history: plan deletion: %v", planErr)
				}
				intended = roots
			}
			histOut := io.Writer(os.Stderr)
			if cfg.quietRecap {
				histOut = nil
			}
			deleted, runErr := runHistoryOnly(ctx, prepared, dryRun, deleteInputs, histOut)
			if runErr != nil {
				// Ctrl-C during staged deletion: record deleted-so-far before
				// exiting 130. Surviving sources stay in their quarantine
				// containers and are recovered by the stale-container sweeper.
				if ctx.Err() != nil {
					if !cfg.quietRecap {
						renderInterruptedDeletionOutcome(os.Stderr, intended, deleted, runErr)
						fmt.Fprintln(os.Stderr, "\ninterrupted")
					}
					jout.stop(tuistat.EventInterrupted, "")
					return runResult{exit: termctl.InterruptExitCode(), signaled: true}
				}
				// A partial deletion cannot be rolled back: report exactly
				// which sources are gone and which remain, like the full-run
				// -del path.
				outcome := summarizeDeletion(intended, deleted)
				for _, ln := range renderDeletionOutcome(outcome, runErr) {
					fmt.Fprintln(os.Stderr, ln)
				}
				jout.stopWithCode(tuistat.EventError, deletionJSONMessage(outcome, runErr), exitcode.Error)
				return runResult{exit: exitcode.Error}
			}
			reported := dedupeSorted(deleted)
			if len(reported) > 0 && !cfg.quietRecap {
				fmt.Fprintf(os.Stderr, "history: deleted %d source(s):\n", len(reported))
				for _, path := range reported {
					fmt.Fprintln(os.Stderr, "    "+path)
				}
			}
			jout.stop(tuistat.EventDone, "")
			// Mirror sfl: history-all-skip still finished a run, so -bell
			// rings. -silent is stdout-quiet only — it never gates the bell.
			// Monitor sessions ring per finished BATCH (monitor.go 2026-11-30
			// owner pick: exactly when the batch's U/D/R stats commit; not
			// per unit, not on FAILED batches, not for pure history-skip
			// batches).
			if cfg.bell && !cfg.monitor {
				bell.Ring()
			}
			// The monitor counts this as a skip, not an ingest.
			// historyCandidates let the monitor loop delete under -del.
			return runResult{exit: 0, skipped: true, historyCandidates: prepared.Hits}
		}
	}

	// RR-6.6: uncompressed output inside the scanned input tree is
	// rediscovered by the next -del run's CollectInputs and then deleted as a
	// "source". Reject the nesting up front — before any directory, output,
	// or temp file is created — instead of silently excluding sfu_*.txt files
	// (a user-owned input can legitimately carry that name).
	if cfg.delSrc && !dryRun && !zst {
		info, statErr := os.Stat(cfg.Input)
		if statErr == nil && info.IsDir() {
			if err := rejectDelOutputInInputTree(outDirAbs, cfg.Input); err != nil {
				return usageRunResult("%v", err)
			}
		}
	}
	base := ulpengine.DefaultBasename(stamp)

	// output path = dir + basename + optional .zst. 1 vs N parts decided
	// later by chunkedZstdSink. multi-part rename only fires when _part2
	// actually opens, so single-archive runs never carry _part suffix
	absOut, err := filepath.Abs(filepath.Join(outDirAbs, ulpengine.WithZstExt(base, zst)))
	if err != nil {
		return failRunResult("resolve output: %v", err)
	}

	if autoMkdir {
		if err := outdir.EnsureReady(outFlagName, outDirAbs, !dryRun); err != nil {
			return failRunResult("%v", err)
		}
	}

	effectiveInputs := inputs
	if preparedHistory != nil {
		effectiveInputs = preparedHistory.PendingPaths
	}
	effectiveTempDir := cfg.tempDir
	if dryRun && strings.TrimSpace(effectiveTempDir) == "" {
		dryRunTempDir, err := os.MkdirTemp("", "sfu-odr-")
		if err != nil {
			return failRunResult("create dry-run temp dir: %v", err)
		}
		defer os.RemoveAll(dryRunTempDir)
		effectiveTempDir = dryRunTempDir
	}
	ecfg := ulpengine.Config{
		Inputs:          effectiveInputs,
		Output:          absOut,
		TempDir:         effectiveTempDir,
		Workers:         cfg.workers,
		DedupWorkers:    cfg.dedupW,
		Buckets:         cfg.buckets,
		FastPathOff:     cfg.noFastPath,
		Compress:        zst,
		ZstChunkLines:   cfg.splitZst,
		RunStarted:      started,
		RunStamp:        stamp,
		DeleteInputs:    cfg.delSrc,
		NoURI:           cfg.noURI,
		Loose:           cfg.loose,
		Parser:          parser,
		NoEncodingSniff: cfg.noEncodingSniff,
		BestEffort:      true, // silent fallback lanes; custom parsers short-circuit in lineParser
		DestDedup:       destDedup,
		DestDedupDir:    outDirAbs,
		DryRun:          dryRun,
	}
	r, err := ulpengine.Resolve(ecfg)
	if err != nil {
		// "inputs:" names the actual class: a stat failure here is an input
		// problem (a source that vanished between discovery and resolve), not
		// a config-file error (qa-bench item 119 row 3 wording fix).
		return failRunResult("inputs: %v", err)
	}
	ulpengine.EnsureDestDedupMetrics(r)
	if preparedHistory != nil {
		r.HistoryChecked = len(preparedHistory.Candidates)
		r.HistorySkipped = len(preparedHistory.Hits)
	}
	// custom-parser metadata for the TUI header badges.
	r.ParserDesc = parserDesc
	r.LooseIgnored = looseIgnored

	var dbg *ulpengine.DebugLog
	var rr *ulpengine.RejectRecorder
	var debugLogPath string
	if cfg.debug {
		f, p, err := ulpengine.CreateArtifactFile(cwd, "sfu-debug-"+stamp, ".log", 0o600)
		if err != nil {
			return failRunResult("debug log: %v", err)
		}
		debugLogPath = p
		genArtifacts = append(genArtifacts, p)
		dbg = ulpengine.NewDebugLogFile(f)
		r.Cfg.Debug = dbg
	}
	if cfg.debugReject {
		f, p, err := ulpengine.CreateArtifactFile(cwd, "sfu-rejected-"+stamp, ".txt", 0o644)
		if err != nil {
			return failRunResult("debug-reject: %v", err)
		}
		genArtifacts = append(genArtifacts, p)
		rr = ulpengine.NewRejectRecorderFile(f)
		r.Cfg.Reject = rr
	}
	closeDebugArtifacts := func() {
		if dbg != nil {
			_ = dbg.Close()
		}
		if rr != nil {
			_ = rr.Close()
		}
	}
	defer closeDebugArtifacts()
	// ExitWithCode (fatal, usage, and every interrupt/abort seam) and
	// ForceExit (second Ctrl-C, cleanup timeout) end in os.Exit, which skips
	// the deferred closeDebugArtifacts. Arm the registry's pre-exit flush so
	// buffered -debug / -debug-reject lines reach the files on every abnormal
	// exit — the reject recorder in particular is never flushed mid-run, so
	// an interrupt or late fatal would otherwise lose everything it recorded.
	// The flush is silent and best-effort by contract. (In the extracted
	// unit the abnormal paths return instead, so the defers above have
	// already closed and flushed; the hook stays armed for the one-shot
	// exit seam in main and costs nothing.)
	reg.SetExitFlush(func() {
		if dbg != nil {
			dbg.Flush()
		}
		if rr != nil {
			rr.Flush()
		}
	})

	binName := filepath.Base(os.Args[0])
	if dbg != nil {
		dbg.WriteHeader(binName, started, os.Args, inputs, r)
		dbg.LogResolutionRationale(r)
		// Success-report prose (external review M9): the confirmation line
		// suppresses under -silent and under -monitor's table/-no-tui recap
		// modes exactly like the other recap surfaces.
		if cfg.debug && !cfg.silent && !cfg.quietRecap {
			fmt.Fprintf(os.Stderr, "debug log: %s\n", debugLogPath)
		}
	}
	// -split-zst-without-zst warning unconditional so non-debug users see it too
	if cfg.splitZstPassed && !zst {
		fmt.Fprintf(diagnostic, "warning: -split-zst %d ignored without -zst\n", cfg.splitZst)
		if dbg != nil {
			dbg.Event("warn: -split-zst %d ignored without -zst", cfg.splitZst)
		}
	}

	// sweep orphan shard subdirs from crashed runs. best-effort,
	// failures silent in sweepStaleTempDirs
	if err := os.MkdirAll(r.TempDir, 0o755); err == nil {
		if n := ulpengine.SweepStaleWorkDirs(r.TempDir, ""); n > 0 {
			dbg.Event("swept %d orphan temp dir(s) under %s", n, r.TempDir)
		}
	}

	// Signal handling was installed before history hashing; it also covers the
	// preflight prompt so Ctrl-C exits 130 instead of being swallowed.
	ok, err := preflightCheck(ctx, r, preflightInteractive(cfg.monitor, isStdinTTY(os.Stdin)), os.Stdin, diagnostic)
	if err != nil {
		// ctx.Err at the prompt = user Ctrl-C'd. exit 130 not "preflight: ..."
		if ctx.Err() != nil {
			// the prompt is plain stderr prose (the monitor is not up yet)
			if !cfg.quietRecap {
				fmt.Fprintln(os.Stderr, "\ninterrupted")
			}
			if jout != nil {
				jout.stop(tuistat.EventInterrupted, "")
			}
			return runResult{exit: termctl.InterruptExitCode(), signaled: true}
		}
		return failRunResult("preflight: %v", err)
	}
	if !ok {
		// The prompt's verdict is plain stderr prose (the monitor is not up
		// yet).
		fmt.Fprintln(os.Stderr, "aborted by user")
		if jout != nil {
			jout.stopWithCode(tuistat.EventError, "aborted by user", exitcode.Usage)
		}
		return runResult{exit: exitcode.Usage}
	}

	m := &ulpengine.Metrics{TotalInputBytes: r.TotalInputs}

	if jout == nil {
		// No history phase: the stream opens here, exactly where it did
		// before the checking-history coverage was added. The engine is
		// handed over before start: start builds the first snapshot
		// synchronously, and with the engine unresolved it would mislabel
		// a history-less run's first line as checking-history.
		jout, err = cfg.openRunJSONOut(reg)
		if err != nil {
			// See the history-phase site: only environmental failures remain
			// here — runtime exit 1.
			return failRunResult("%v", err)
		}
		jout.setEnvelope(stamp, inputs)
		jout.setEngine(m, r)
		jout.start()
	} else {
		// The stream opened before the engine existed (history phase); hand
		// it over so the next tick renders the engine phases.
		jout.setEngine(m, r)
	}
	joutStarted = jout
	joutRef = jout
	// Normal completion ends the stream in "done"; the exit paths below that
	// call reg.ExitWithCode (os.Exit, which skips defers) stop it explicitly.

	// Hand the monitor the engine objects and start it: with -history the
	// check already rendered on the inline pre-pass bar, so the alt-screen
	// session begins here and spans only the run.
	tuiEng.setEngine(m, r)
	startMonitor()

	runErr := ulpengine.Run(ctx, r, m)

	close(doneCh)

	// wait for monitor's deferred frame.close to leave alt-screen
	// cleanly before printing summary. replaces a race-y 50ms sleep
	if monitorRunning {
		monitorWG.Wait()
	}

	if runErr != nil {
		// user Ctrl-C = exit 130 + terse msg, not "context canceled"
		sig := signaled()
		if dbg != nil {
			dbg.LogTermination(runErr, sig, time.Since(started))
		}
		if sig {
			// reassure a confused user who Ctrl+C'd mid-migration: the dest
			// library is only ever touched via atomic sidecar renames + a
			// discarded-on-failure output, so nothing is half-written.
			if !cfg.quietRecap {
				if r.Cfg.DestDedup {
					fmt.Fprintln(os.Stderr, "\ninterrupted — existing library left intact (no archives modified); safe to re-run.")
				} else {
					fmt.Fprintln(os.Stderr, "\ninterrupted")
				}
				ulpengine.PrintManualCleanupHint(os.Stderr)
			}
			jout.stop(tuistat.EventInterrupted, "")
			return runResult{exit: termctl.InterruptExitCode(), signaled: true}
		}
		// A shared-.zst refusal (corrupt reader, truncated stream, foreign
		// zero-parse archive, empty archive) is NOT a hard error: the run
		// produced nothing usable — the same class a garbage .txt lands in
		// (exit 4, files kept, no library write). The parse counters fold
		// into the result by refusal class (below): the decoded-completion
		// class keeps them so the -monitor's park predicate (reads lines,
		// accepts none) can retire the deterministically-refused batch,
		// the never-fully-read classes zero them so a torn share stays in
		// the retry class.
		if ulpengine.IsZstRefusal(runErr) {
			fmt.Fprintf(diagnostic, "sfu: input: %v\n", runErr)
			// Counter fold by refusal class: a decode that COMPLETED (the
			// foreign zero-parse gate) keeps its counters — the parse read K
			// lines and deterministically accepted none, so the park predicate
			// is correct. A refusal from a never-fully-read archive (corrupt
			// zstd reader, mid-stream truncated read) zeroes them: the K lines
			// decoded before the torn read are phantom, and carrying K/0 would
			// park a torn share with the misleading "not ULP format" row
			// instead of retrying it — the completed re-download is a new
			// identity (size+sha) and still ingests.
			linesRead, linesAccepted := foldZstRefusalCounters(ulpengine.ZstRefusalDecoded(runErr), m.LinesRead.Load(), m.LinesAccepted.Load())
			return runResult{
				exit:          exitcode.NothingUsable,
				linesRead:     linesRead,
				linesAccepted: linesAccepted,
				outputs:       append(append([]string(nil), r.OutputPaths...), genArtifacts...),
			}
		}
		jout.stopWithCode(tuistat.EventError, runErr.Error(), exitcode.Error)
		fmt.Fprintf(diagnostic, "\nerror: %v\n", runErr)
		// The engine may have minted (partial) outputs and did mint the
		// debug/reject artifacts before failing; they ride the result so the
		// -monitor loop excludes them (external review H6). A library-load
		// failure rides the result for the badge latch (item 64 a).
		return runResult{exit: exitcode.Error, odFailed: r.OdFailed, outputs: append(append([]string(nil), r.OutputPaths...), genArtifacts...)}
	}
	// nothingParsed must be classified BEFORE history commit or deletion:
	// an all-reject run produced nothing usable (exit 4 below), so recording
	// the sources as completed or deleting them would destroy the only
	// evidence while the command reports failure. The counters are final
	// once Run returned.
	nothingParsed := m.AllRejected()

	// M01 per-source split (2026-11-30 owner decision, middle path): a run
	// WITH accepted output records its all-rejected sources as rejected-seen
	// (never completed) instead of granting them the batch's destructive
	// approval. A whole-batch all-reject run records nothing on the ONE-SHOT
	// path (the pinned exit-4 contract: no record at all, files kept); under
	// -monitor the park decision (2026-12-03 owner) records its members
	// rejected-seen instead — they stay Pending (a rejected-seen identity is
	// never a history hit), so a later one-shot of the same bytes still
	// re-runs and exits 4, while the monitor's poll precheck parks them.
	var rejectedPending []history.Candidate
	if preparedHistory != nil && (!nothingParsed || cfg.monitor) {
		rejectedPending = allRejectedCandidates(m, preparedHistory.Pending)
		if nothingParsed && cfg.monitor && !dryRun && len(rejectedPending) > 0 {
			// Park (2026-12-03 owner decision): a deterministic format
			// rejection (every read line rejected) must not retry forever.
			// Record the members rejected-seen so later polls AND later
			// monitor sessions skip them with retention; fail-open — a
			// failed park write costs a repeated final row next poll
			// (classification is stateless), never a wrong disposition.
			if err := commitHistory(ctx, historyStore, *preparedHistory, rejectedPending, dryRun, historyProgWrite); err != nil {
				dbg.Event("park: rejected-seen record failed (fail-open, members retry): %v", err)
				rejectedPending = nil
			}
		}
	}

	// Fold this run's counters into the outcome for the -monitor table
	// (§II.11) and hand the loop the run's actual output paths so it can
	// exclude exactly those artifacts from later polls (v6 blocker 4).
	// The debug/reject artifacts join them (external review H3): every
	// generated artifact of the run is excluded, clean or failed.
	// delOK is set ONLY on the final clean return (M03): the exit-4 and
	// exit-1 returns below must never carry deletion approval.
	result := runResult{exit: 0}
	result.u, result.d, result.r = lineStats(m, destDedup)
	result.linesRead = m.LinesRead.Load()
	result.linesAccepted = m.LinesAccepted.Load()
	result.outputs = append(append([]string(nil), r.OutputPaths...), genArtifacts...)
	result.libraryTotal = libraryLineCountTotal(r, m)
	result.odLibrary = r.OdResult != nil && r.OdResult.ArchivesTotal > 0
	// The od scan completed (even on an all-reject exit-4 run — the scan
	// proves the library loaded); feeds the badge latch (item 64 a).
	result.odScanOK = r.OdResult != nil
	result.outputPaths = append([]string(nil), r.OutputPaths...)
	// The -monitor loop's per-unit -del reuses the staged-deletion helpers,
	// which need this run's history candidates (the parsed inputs). The
	// clean return (below) is the only outcome that reaches it: exit != 0
	// already excludes a failed history commit (exit 1) and nothing-parsed
	// (exit 4).
	if cfg.monitor && preparedHistory != nil {
		if cfg.delSrc {
			result.historyCandidates = preparedHistory.Candidates
		}
		result.lateHits = preparedHistory.Hits
	}
	// The rejected sources ride the result (canonical path keys — the same
	// scheme the monitor applies to lateHits) so the loop can retain exactly
	// those members: no -del, no deleteMonitorUnit, seen-marked. Set only
	// when a history preparation exists — under -monitor that is ALWAYS
	// (-monitor forces history on), so the park arm can rely on it; a
	// hypothetical history-off monitor would leave it empty and fall to the
	// legacy retry arm.
	for _, candidate := range rejectedPending {
		for _, p := range candidate.Paths {
			result.rejectedPaths = append(result.rejectedPaths, monitorPathKey(p))
		}
	}
	result.rejectedStats = rejectedLineStats(m, rejectedPending)

	var historyCommitErr error
	if preparedHistory != nil && !nothingParsed {
		if err := commitHistory(ctx, historyStore, *preparedHistory, rejectedPending, dryRun, historyProgWrite, r.OutputPaths...); err != nil {
			// Ctrl-C during the validating-before-record pass: exit 130 like
			// every other signal path, inputs were not deleted.
			if ctx.Err() != nil {
				jout.stop(tuistat.EventInterrupted, "")
				if !cfg.quietRecap {
					fmt.Fprintln(os.Stderr, "\ninterrupted")
				}
				return runResult{exit: termctl.InterruptExitCode(), signaled: true}
			}
			// Same recoverable state as sfl's history seams: the output is
			// committed and the inputs were not deleted, so the run still ends
			// with its summary — the failed history write is surfaced inside
			// and after it instead of replacing it.
			historyCommitErr = err
			dbg.Event("history: commit failed: %v", err)
		}
	}

	// -del deletion. Under -monitor the per-unit deletion moves OUT of the
	// run into the monitor loop (monitor iteration 2): the run's outcome is
	// not final here — a later failure must retry the file, and retry with
	// the input already deleted is impossible. The loop deletes a unit only
	// on a clean, recorded outcome.
	if !nothingParsed && historyCommitErr == nil && cfg.delSrc && !dryRun && !cfg.monitor {
		// delete BEFORE logCompletion so outcome lands in same block
		var intended, deleted []string
		if preparedHistory != nil {
			// M01 middle path: the -del set excludes all-rejected sources —
			// they were recorded rejected-seen above, never completed, and
			// their removal is not approved. The rec 1 fail-safe gate then
			// drops every candidate whose history entry lacks the
			// processed-OK bit (gate failure drops all: file kept).
			eligible, roots, planErr := eligibleDeleteCandidates(processedOKAuthorized(historyStore, excludeZstDeleteCandidates(excludeRejectedCandidates(preparedHistory.Candidates, rejectedPending))), r.OutputPaths)
			if planErr != nil {
				// The formatted message (with the "history: plan deletion"
				// context) is what rides the JSON terminal.
				return failRunResult("history: plan deletion: %v", planErr)
			}
			intended = roots
			deleted, err = history.DeleteStaged(ctx, roots, eligible, afterHistoryDeleteStage)
		} else {
			// M01 middle path (history-off arm): -del takes only sources with
			// actual accepted output. An all-rejected source of a mixed run has
			// no destructive approval — it is retained, exactly like the monitor
			// retains it. (A whole-batch all-reject run never reaches this arm:
			// nothingParsed exits 4 above.)
			deletable := make([]string, 0, len(inputs))
			for _, in := range inputs {
				// -del stays .txt-scoped: a shared .zst candidate is never
				// deleted after ingest (it stays for its owner).
				if isZstCandidatePath(in) {
					continue
				}
				if !sourceAllRejected(m, in) {
					deletable = append(deletable, in)
				}
			}
			intended, err = intendedDeletionRoots(deletable, r.OutputPaths)
			if err != nil {
				// The formatted message (with the "delete inputs" context)
				// is what rides the JSON terminal.
				return failRunResult("delete inputs: %v", err)
			}
			deleted, err = ulpengine.DeleteParsedInputs(deletable, r.OutputPaths, nil)
		}
		if err != nil {
			// Ctrl-C during staged deletion: report deleted-so-far before
			// exiting 130. Surviving sources stay in their quarantine
			// containers and are recovered by the stale-container sweeper.
			// The JSON terminal stays EventInterrupted exactly once — the
			// prose report must not alter the JSON contract.
			if ctx.Err() != nil {
				if !cfg.quietRecap {
					renderInterruptedDeletionOutcome(os.Stderr, intended, deleted, err)
					fmt.Fprintln(os.Stderr, "\ninterrupted")
				}
				jout.stop(tuistat.EventInterrupted, "")
				return runResult{exit: termctl.InterruptExitCode(), signaled: true}
			}
			// A partial deletion is irreversible: report exactly which
			// sources are gone and which remain — on stderr and in the JSON
			// error terminal — never claiming a rollback.
			outcome := summarizeDeletion(intended, deleted)
			jout.stopWithCode(tuistat.EventError, deletionJSONMessage(outcome, err), exitcode.Error)
			dbg.Event("del: FAILED after removing %d/%d input(s) err=%v", len(deleted), len(intended), err)
			for _, ln := range renderDeletionOutcome(outcome, err) {
				fmt.Fprintln(os.Stderr, ln)
			}
			return runResult{exit: exitcode.Error}
		}
		r.DeletedInputPaths = deleted
		dbg.Event("del: removed %d input file(s)", len(deleted))
	}

	if dbg != nil {
		dbg.LogCompletion(m, time.Since(started), r, nothingParsed)
	}

	// DONE block to stderr, alt-screen already left. stderr keeps stdout
	// clean for `sfu in -o ./out/ | grep ...` pipelines. lipgloss strips
	// styling automatically on non-TTY stderr
	// Exit-code policy (internal/exitcode): sfu has no per-source failure
	// model — line-level rejects are normal noise while some lines parse. A
	// run that read lines but parsed none is a total failure (exit 4), so the
	// stream ends in error and the process exits 4 after the summary.
	// nothingParsed was classified above, before history commit or deletion.
	if nothingParsed {
		jout.stopWithCode(tuistat.EventError, "no line parsed: every read line was rejected", exitcode.NothingUsable)
	} else if historyCommitErr != nil {
		// The failed history write rides the JSON terminal as the error event;
		// the human summary below still renders.
		jout.stopWithCode(tuistat.EventError, fmt.Sprintf("output committed, but history commit failed; inputs were not deleted: %v", historyCommitErr), exitcode.Error)
	} else {
		jout.stop(tuistat.EventDone, "")
	}
	tw := termWidth()
	// NoticeForSummary returns nil when the check is disabled, so no extra guard.
	// The per-run recap surfaces are quiet under -silent and under -monitor's
	// table mode (§II.6): the table owns the display instead.
	// -badge fires outside the recap gate so silent/monitor runs get badges
	// too. OK mirrors the exit path: nothingParsed → 4, history commit
	// failure → 1, anything else → 0. The write lands before the summary so
	// the recap can carry the badge output path as an output row.
	badgePath, shinyPath := "", ""
	if strings.TrimSpace(cfg.badge) != "" && !cfg.monitor {
		badgePath, shinyPath = writeRunBadge(diagnostic, cfg.badge, stamp, !nothingParsed && historyCommitErr == nil, m, r)
	}
	if !cfg.quietRecap {
		updateNotice := cfg.updateChecker.NoticeForSummary()
		for _, ln := range renderFinalStdoutSummary(time.Since(started), m, r, tw, updateNotice, badgePath, shinyPath) {
			fmt.Fprintln(os.Stderr, ln)
		}
	}
	// Monitor rings once per finished batch at its UDR row (monitor.go); this
	// one-shot arm rings once per run. -monitor sessions never reach here.
	if bellEnabled && !cfg.monitor {
		bell.Ring()
	}
	if nothingParsed {
		if cfg.quietRecap {
			// -monitor table/-silent mode (external review M9): the recap —
			// which names the failure — is suppressed with the other recap
			// surfaces, so this one line carries the FAILED row's reason to
			// stderr. Diagnostics print under -silent too (§II.6): scripts
			// need failure reasons. One-shot keeps its full recap (the
			// NOTHING PARSED summary) byte-identical.
			fmt.Fprintln(diagnostic, "sfu: no line parsed: every read line was rejected")
		}
		// ExitWithCode os.Exits and skips the deferred artifact close, so
		// flush the -debug / -debug-reject buffers here: an all-rejects run
		// is exactly the case -debug-reject exists to diagnose, and skipping
		// the flush leaves the reject file empty. (In the extracted unit the
		// defers run after the return; the explicit close is kept so the files
		// are shut before the outcome leaves, exactly like the inline flow.)
		closeDebugArtifacts()
		result.exit = exitcode.NothingUsable
		return result
	}
	if historyCommitErr != nil {
		// The recoverable state must reach the user: one warn line inside the
		// tail of the summary, then the full prose (same message the JSON
		// error terminal carries). sfu has no partial exit class, so the
		// history-write I/O failure stays a runtime error (1).
		if !cfg.quietRecap {
			fmt.Fprintln(os.Stderr, warnStyle.Render("⚠ History not recorded")+
				mutedStyle.Render(" — output committed, inputs were not deleted"))
		}
		// The plain reason line prints in EVERY mode (sfl's shape, external
		// review M9): under -monitor's table mode and under -silent the recap
		// above is suppressed, so this line is what carries the failure
		// reason to scripts — diagnostics print under -silent too.
		fmt.Fprintf(diagnostic, "\nsfu: output committed, but history commit failed; inputs were not deleted: %v\n", historyCommitErr)
		result.failure = monitorHistoryError
		closeDebugArtifacts()
		result.exit = exitcode.Error
		return result
	}
	// M03 (2026-11-30): delOK carries deletion approval only past the last
	// gate — the exit-4 (nothing parsed) and exit-1 (history commit failed)
	// returns above leave it false, so a result that slips into the monitor
	// loop can never delete.
	result.delOK = !dryRun
	return result
}

// failRunResult0 prints the fatal prose and JSON error terminal exactly like
// fatalf, but returns the outcome instead of exiting (§II.8). joutStop is the
// run's stream (nil until Start returned) — the guard mirrors fatalf's
// joutRef check.
func failRunResult0(joutStop *jsonOut, diagnostic io.Writer, format string, args ...any) runResult {
	if joutStop != nil {
		joutStop.stopWithCode(tuistat.EventError, fmt.Sprintf(format, args...), exitcode.Error)
	}
	fmt.Fprintf(diagnostic, "sfu: "+format+"\n", args...)
	return runResult{exit: exitcode.Error}
}

// usageRunResult0 prints the usage prose (plus the short flag.Usage footer)
// and JSON usage terminal exactly like usagef, but returns the outcome
// instead of exiting (§II.8).
func usageRunResult0(joutStop *jsonOut, diagnostic io.Writer, format string, args ...any) runResult {
	if joutStop != nil {
		joutStop.stopWithCode(tuistat.EventError, fmt.Sprintf(format, args...), exitcode.Usage)
	}
	fmt.Fprintf(diagnostic, "sfu: "+format+"\n", args...)
	if diagnostic == os.Stderr {
		flag.Usage()
	}
	return runResult{exit: exitcode.Usage}
}

func fatalf(format string, args ...any) {
	// Tear the live frame down first so the prose lands on the restored
	// screen; a no-op until the monitor can be running.
	if tuiStop != nil {
		tuiStop()
	}
	// ExitWithCode is os.Exit: defers never run, so every fatal exit after
	// the stream opened (joutRef is set once start returned) must close it
	// with an error terminal first. Before that point joutRef is nil and
	// this is a no-op — the stream has no lines to close. This funnel is
	// the single stop for fatal paths: callers must not stop the stream
	// beforehand, or the formatted message here is silently dropped by the
	// emitter's once-guard and the raw error rides the wire instead.
	if joutRef != nil {
		joutRef.stopWithCode(tuistat.EventError, fmt.Sprintf(format, args...), exitcode.Error)
	}
	fmt.Fprintf(os.Stderr, "sfu: "+format+"\n", args...)
	reg.ExitWithCode(1)
}

// rejectJSONOutInputCollision refuses a -json target that is, or lives
// under, an input: the stream truncates its target before any input is read,
// so `sfu -json clob.txt clob.txt` (or the =FILE form, or a config input)
// would destroy the input. No filesystem writes; runs before the stream and
// every input open. inputArg is checked in addition to the collected inputs
// so a target inside an input directory is refused even when no collected
// file equals it. parseRules is the -parse-rules file: the stream would
// truncate it right after the parser read it. literal marks the file:- escape
// (a target literally named "-" is a file, not the stdout sentinel, so it is
// checked like any other path). A target whose final component
// is a (possibly dangling) symlink is compared through its referent chain —
// the stream's create follows the link onto whatever it points at.
func rejectJSONOutInputCollision(target string, literal bool, inputArg string, inputs []string, parseRules string) error {
	if target == "" || (target == "-" && !literal) {
		return nil
	}
	tgt, err := pathident.CanonicalProspective(target)
	if err != nil {
		return fmt.Errorf("invalid -json target %q: %w", target, err)
	}
	for _, p := range append([]string{inputArg}, inputs...) {
		if inC, err := pathident.CanonicalProspective(p); err == nil && pathident.Equal(inC, tgt) {
			return fmt.Errorf("invalid -json target %q: overlaps input %q", target, p)
		}
		if same, err := pathident.SameFile(tgt, p); err == nil && same {
			return fmt.Errorf("invalid -json target %q: overlaps input %q", target, p)
		}
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			if dir, err := pathident.CanonicalProspective(p); err == nil && pathident.WithinDir(tgt, dir) {
				return fmt.Errorf("invalid -json target %q: overlaps input directory %q", target, p)
			}
		}
		// A symlink target dodges the compares above when it dangles: follow
		// the referent chain against the input (and, for directories, check
		// whether the referent lands inside the scanned tree).
		if pathident.LinkRefersTo(target, p) {
			return fmt.Errorf("invalid -json target %q: overlaps input %q", target, p)
		}
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			if dir, derr := pathident.CanonicalProspective(p); derr == nil {
				if refs, lerr := pathident.LinkResolution(target); lerr == nil {
					for _, r := range refs {
						if pathident.WithinDir(r, dir) {
							return fmt.Errorf("invalid -json target %q: overlaps input directory %q", target, p)
						}
					}
				}
			}
		}
	}
	// The -parse-rules file is an input too: the stream opens after the
	// parser has read the rules, so a colliding target would truncate them
	// under the run.
	if parseRules != "" {
		if inC, err := pathident.CanonicalProspective(parseRules); err == nil && pathident.Equal(inC, tgt) {
			return fmt.Errorf("invalid -json target %q: overlaps parse rules file %q", target, parseRules)
		}
		if same, err := pathident.SameFile(tgt, parseRules); err == nil && same {
			return fmt.Errorf("invalid -json target %q: overlaps parse rules file %q", target, parseRules)
		}
		if pathident.LinkRefersTo(target, parseRules) {
			return fmt.Errorf("invalid -json target %q: overlaps parse rules file %q", target, parseRules)
		}
	}
	return nil
}

// argv-shape error, exit 2 (distinct from runtime 1)
func usagef(format string, args ...any) {
	if tuiStop != nil {
		tuiStop()
	}
	if joutRef != nil {
		joutRef.stopWithCode(tuistat.EventError, fmt.Sprintf(format, args...), exitcode.Usage)
	}
	fmt.Fprintf(os.Stderr, "sfu: "+format+"\n", args...)
	flag.Usage()
	reg.ExitWithCode(2)
}

// tuiEngine carries the TUI monitor's data sources: the engine
// metrics/resolved pair main hands over after Resolve, before the monitor
// starts.
type tuiEngine struct {
	mPtr atomic.Pointer[ulpengine.Metrics]
	rPtr atomic.Pointer[ulpengine.Resolved]
}

// setEngine hands the monitor the resolved engine objects; the monitor is
// started right after, so every tick renders the normal phase frames.
func (t *tuiEngine) setEngine(m *ulpengine.Metrics, r *ulpengine.Resolved) {
	t.mPtr.Store(m)
	t.rPtr.Store(r)
}

// live status loop. samples metrics every ~300ms, computes per-tick
// rates, draws an 80-col block. signaled=true swaps to INTERRUPTED
// frame. wg.Done fires after frame.close so callers sync on clean exit.
// the monitor starts after Resolve (the history check renders on the
// inline pre-pass bar), so every tick renders the normal phase frames
func monitor(done <-chan struct{}, started time.Time, eng *tuiEngine, signaled func() bool, wg *sync.WaitGroup) {
	if wg != nil {
		defer wg.Done()
	}
	frame := tuiFrame{tty: stderrIsCharDevice()}
	// Route teardown through the frame's mutex-guarded close so the force-exit
	// goroutine never races the monitor's draw on stderr.
	reg.Set(frame.close)
	defer reg.Clear()
	defer frame.close()

	winch := make(chan os.Signal, 1)
	notifyTerminalResize(winch)
	defer signal.Stop(winch)

	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()

	var prevCPU time.Duration
	var prevTime time.Time

	var prevAt time.Time
	var prevNormPhase int32 = -2 // sentinel, no prior sample
	var prevRead, prevShard, prevWritten int64
	// separate prev-state for OD regen bytes so the OD frame's
	// rate row ticks every redraw regardless of main frame state
	var prevRegenAt time.Time
	var prevRegenBytes int64

	draw := func() {
		now := time.Now()
		elapsed := now.Sub(started)
		w := termWidth()

		// interrupt overrides phase layout for the rest of process
		// lifetime. prev* not updated, rates meaningless in shutdown
		if signaled != nil && signaled() {
			m, r := eng.mPtr.Load(), eng.rPtr.Load()
			frame.draw(renderInterruptLines(elapsed, now, m, r, w, ulpengine.SnapshotCleanupLog()))
			return
		}

		m, r := eng.mPtr.Load(), eng.rPtr.Load()
		if m == nil || r == nil {
			// No engine yet: the monitor only starts after setEngine, so
			// this is a stray early tick — draw nothing.
			return
		}

		phase := m.Phase.Load()
		// phaseInit + phaseShard render the same PARSING panel, treat
		// as one phase for delta math. phasePhase0 keeps own bucket
		// (OD-specific rates shouldnt bleed into shard panel)
		normPhase := phase
		if phase == ulpengine.PhaseInit {
			normPhase = ulpengine.PhaseShard
		}

		read := m.BytesRead.Load()
		sh := m.BytesShard.Load()
		wr := m.BytesWritten.Load()

		var readBPS, shardBPS, writeBPS float64
		if !prevAt.IsZero() && normPhase == prevNormPhase {
			dt := now.Sub(prevAt).Seconds()
			if dt >= 0.05 {
				readBPS = float64(read-prevRead) / dt
				shardBPS = float64(sh-prevShard) / dt
				writeBPS = float64(wr-prevWritten) / dt
			}
		}

		// OD-frame throughput. computed unconditionally so phase 1/2
		// see a 0-rate snapshot of the (frozen) phase-0 counter
		var regenBPS float64
		if r.OdMetrics != nil {
			cur := r.OdMetrics.RegenBytesRead.Load()
			if !prevRegenAt.IsZero() {
				dt := now.Sub(prevRegenAt).Seconds()
				if dt >= 0.05 {
					regenBPS = float64(cur-prevRegenBytes) / dt
				}
			}
			prevRegenAt = now
			prevRegenBytes = cur
		}

		ramMB := float64(currentRSSBytes()) / (1024 * 1024)
		cpuPct := cpuPercent(&prevCPU, &prevTime)

		var lines []string
		switch phase {
		case ulpengine.PhasePhase0:
			// phase 0 has all shard counters at zero. surface just
			// the OD frame as primary so user sees discovery/regen
			// progress instead of a frozen 0% bar
			lines = renderPhase0Lines(elapsed, m, r, ramMB, cpuPct, regenBPS, w)
		case ulpengine.PhaseInit, ulpengine.PhaseShard:
			lines = renderShardLines(now, elapsed, m, r, ramMB, cpuPct, readBPS, shardBPS, regenBPS, w)
		case ulpengine.PhaseDedup:
			lines = renderDedupLines(now, elapsed, m, r, ramMB, cpuPct, writeBPS, regenBPS, w)
		case ulpengine.PhaseDone:
			// DONE is drawn to regular screen in main after alt-screen
			// leave so it sticks in scrollback. drawing here would
			// cause a brief flash on exit. return early lets deferred
			// frame.close run w/ dedup-100% frame showing
			return
		}
		frame.draw(lines)

		prevAt = now
		prevRead = read
		prevShard = sh
		prevWritten = wr
		prevNormPhase = normPhase
	}

	for {
		select {
		case <-done:
			draw()
			return
		case <-winch:
			frame.redrawOnResize()
		case <-ticker.C:
			draw()
		}
	}
}

// process CPU% between samples. 100% = one fully-used core.
// per-platform CPU time sourcing in procstats_{unix,windows}.go
func cpuPercent(prevCPU *time.Duration, prevTime *time.Time) float64 {
	now := time.Now()
	procCPU := processCPUTime()
	if prevTime.IsZero() {
		*prevCPU = procCPU
		*prevTime = now
		return 0
	}
	dCPU := procCPU - *prevCPU
	dTime := now.Sub(*prevTime)
	*prevCPU = procCPU
	*prevTime = now
	if dTime <= 0 {
		return 0
	}
	return 100 * float64(dCPU) / float64(dTime)
}
