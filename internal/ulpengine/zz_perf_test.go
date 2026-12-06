package ulpengine

// parse-perf lane scratch benchmarks (restored into the lane; skip without corpora).

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
)

const corpusDir = "/tmp/parse-perf/corpus/"

var (
	loadOnce  sync.Map
	lineCache sync.Map
)

func corpusBytes(b testing.TB, name string) []byte {
	if v, ok := loadOnce.Load(name); ok {
		return v.([]byte)
	}
	data, err := os.ReadFile(corpusDir + name)
	if err != nil {
		b.Skip(err)
	}
	loadOnce.Store(name, data)
	return data
}

// first max non-empty lines, \r\n stripped (what the hot loops pass to Parse)
func corpusLines(b testing.TB, name string, max int) []string {
	key := name + string(rune(max))
	if v, ok := lineCache.Load(key); ok {
		return v.([]string)
	}
	data := corpusBytes(b, name)
	out := make([]string, 0, max)
	for len(data) > 0 && len(out) < max {
		i := bytes.IndexByte(data, '\n')
		var l []byte
		if i < 0 {
			l, data = data, nil
		} else {
			l, data = data[:i], data[i+1:]
		}
		s := strings.TrimRight(string(l), "\r\n")
		if s != "" {
			out = append(out, s)
		}
	}
	lineCache.Store(key, out)
	return out
}

// ---------- 1. framing ----------

func benchFrame(b *testing.B, read func(*bufio.Reader, int) (string, int64, bool, error)) {
	data := corpusBytes(b, "clean.txt")
	br := bufio.NewReaderSize(bytes.NewReader(data), defaultReadBufBytes)
	sum := 0
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		line, _, _, err := read(br, maxInputLineBytes)
		sum += len(line)
		if err == io.EOF {
			br.Reset(bytes.NewReader(data))
		}
	}
	_ = sum
}

func BenchmarkFrame_ReadBoundedLine(b *testing.B) { benchFrame(b, readBoundedLine) }

// zero-copy variant: a line that fits the bufio buffer in one ReadSlice is
// returned as an unsafe view (valid until the next read); only straddling /
// ErrBufferFull lines take the copying path.
func readBoundedLineZC(br *bufio.Reader, maxLen int) (string, int64, bool, error) {
	frag, rerr := br.ReadSlice('\n')
	if rerr == nil || (rerr == io.EOF && len(frag) > 0) {
		if len(frag) > maxLen {
			return "", int64(len(frag)), true, nil
		}
		return unsafe.String(unsafe.SliceData(frag), len(frag)), int64(len(frag)), false, nil
	}
	if rerr == io.EOF {
		return "", 0, false, io.EOF
	}
	if rerr != bufio.ErrBufferFull {
		return "", int64(len(frag)), false, rerr
	}
	// slow path: straddles buffer — copy and continue like readBoundedLine
	out := append([]byte(nil), frag...)
	consumed := int64(len(frag))
	tooLong := len(out) > maxLen
	for {
		frag, rerr = br.ReadSlice('\n')
		consumed += int64(len(frag))
		if !tooLong {
			if len(out)+len(frag) > maxLen {
				tooLong, out = true, nil
			} else {
				out = append(out, frag...)
			}
		}
		switch rerr {
		case bufio.ErrBufferFull:
			continue
		case nil, io.EOF:
			if tooLong {
				return "", consumed, true, nil
			}
			return string(out), consumed, false, nil
		default:
			return "", consumed, tooLong, rerr
		}
	}
}

func BenchmarkFrame_ZeroCopy(b *testing.B) { benchFrame(b, readBoundedLineZC) }

// ---------- 2. grammar ----------

func benchParse(b *testing.B, corpus string, f func(string) bool) {
	lines := corpusLines(b, corpus, 1_000_000)
	b.ReportAllocs()
	b.ResetTimer()
	acc := 0
	for i := 0; i < b.N; i++ {
		if f(lines[i%len(lines)]) {
			acc++
		}
	}
	b.ReportMetric(float64(acc)/float64(b.N), "accept/op")
}

func ok5(_, _, _, _ string, ok bool) bool { return ok }

func BenchmarkGrammar_StrictClean(b *testing.B) {
	benchParse(b, "clean.txt", func(s string) bool { return ok5(parse(s)) })
}
func BenchmarkGrammar_LooseClean(b *testing.B) {
	benchParse(b, "clean.txt", func(s string) bool { return ok5(parseLoose(s)) })
}
func BenchmarkGrammar_BestEffortClean(b *testing.B) {
	p := bestEffortParser{}
	benchParse(b, "clean.txt", func(s string) bool { return ok5(p.Parse(s)) })
}
func BenchmarkGrammar_StrictMixed(b *testing.B) {
	benchParse(b, "mixed.txt", func(s string) bool { return ok5(parse(s)) })
}
func BenchmarkGrammar_LooseMixed(b *testing.B) {
	benchParse(b, "mixed.txt", func(s string) bool { return ok5(parseLoose(s)) })
}
func BenchmarkGrammar_BestEffortMixed(b *testing.B) {
	p := bestEffortParser{}
	benchParse(b, "mixed.txt", func(s string) bool { return ok5(p.Parse(s)) })
}

// reject path also pays rejectTag (re-parse) in both ingest loops
func BenchmarkGrammar_BestEffortMixedPlusRejectTag(b *testing.B) {
	p := bestEffortParser{}
	benchParse(b, "mixed.txt", func(s string) bool {
		if ok5(p.Parse(s)) {
			return true
		}
		_ = rejectTag(s)
		return false
	})
}

// isolated pieces of the accept path
func BenchmarkPiece_ParseStrictULPOnly(b *testing.B) {
	benchParse(b, "clean.txt", func(s string) bool { _, _, _, ok := parseStrictULP(s); return ok })
}

func BenchmarkPiece_CanonicalHost(b *testing.B) {
	hosts := []string{"accounts.google.com", "www.facebook.com", "github.com", "pldkj5voj0s.com:55047", "ACCOUNTS.GOOGLE.COM"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = canonicalHost(hosts[i%len(hosts)])
	}
}

func canonicalHostGuarded(host string) string {
	if strings.IndexByte(host, ':') < 0 { // SplitHostPort would fail "missing port"
		return asciiLowerHost(host)
	}
	if h, port, err := net.SplitHostPort(host); err == nil && h != "" {
		return asciiLowerHost(h) + ":" + port
	}
	return asciiLowerHost(host)
}

func BenchmarkPiece_CanonicalHostGuarded(b *testing.B) {
	hosts := []string{"accounts.google.com", "www.facebook.com", "github.com", "pldkj5voj0s.com:55047", "ACCOUNTS.GOOGLE.COM"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = canonicalHostGuarded(hosts[i%len(hosts)])
	}
}

// equivalence battery: guarded == current over every parsed host in both corpora
func TestZZ_CanonicalHostGuardedEquivalent(t *testing.T) {
	n := 0
	for _, c := range []string{"clean.txt", "mixed.txt"} {
		for _, s := range corpusLines(t, c, 1_000_000) {
			for _, h := range []string{s, strings.SplitN(s, ":", 2)[0]} {
				if canonicalHost(h) != canonicalHostGuarded(h) {
					t.Fatalf("diverge on %q", h)
				}
				n++
			}
		}
	}
	for _, h := range []string{"", ":", "a:", ":80", "[::1]:80", "[::1]", "x.com:80:90", "X.COM:", "ex.com/:80"} {
		if canonicalHost(h) != canonicalHostGuarded(h) {
			t.Fatalf("diverge on %q", h)
		}
	}
	t.Logf("%d hosts equivalent", n)
}

// ---------- 3. emit side: format + round-trip + key ----------

type tuple struct{ host, url, login, password string }

func acceptedTuples(b testing.TB, corpus string) []tuple {
	var out []tuple
	for _, s := range corpusLines(b, corpus, 1_000_000) {
		if h, u, l, p, ok := parse(s); ok {
			out = append(out, tuple{h, u, l, p})
		}
	}
	return out
}

func BenchmarkEmit_FormatStableLine(b *testing.B) {
	ts := acceptedTuples(b, "clean.txt")
	lf := newLineFormatter()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t := ts[i%len(ts)]
		_, _ = lf.FormatRecordStableLine(t.host, t.url, t.login, t.password, false)
	}
}

func BenchmarkEmit_FormatOnly(b *testing.B) {
	ts := acceptedTuples(b, "clean.txt")
	lf := newLineFormatter()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t := ts[i%len(ts)]
		_ = lf.FormatRecord(t.host, t.url, t.login, t.password, false)
	}
}

func BenchmarkEmit_HashKey(b *testing.B) {
	ts := acceptedTuples(b, "clean.txt")
	lf := newLineFormatter()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t := ts[i%len(ts)]
		_ = lf.HashKey(t.host, t.login, t.password)
	}
}

func BenchmarkEmit_HashKeyStrong(b *testing.B) {
	ts := acceptedTuples(b, "clean.txt")
	lf := newLineFormatter()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t := ts[i%len(ts)]
		_, _ = lf.HashKeyStrong(t.host, t.login, t.password)
	}
}

// ---------- 4. end-to-end per-line loops ----------

type nullSink struct{ n int }

func (s *nullSink) writeBatch(buf []byte, lineCount int, m *Metrics) error {
	s.n += len(buf)
	return nil
}
func (s *nullSink) seal() error           { return nil }
func (s *nullSink) commit() error         { return nil }
func (s *nullSink) abort() error          { return nil }
func (s *nullSink) outputPaths() []string { return nil }

// fastPathFile over a corpus file, one op = whole file; reports ns/line
func benchFastPath(b *testing.B, corpus string, p LineParser) {
	path := corpusDir + corpus
	if _, err := os.Stat(path); err != nil {
		b.Skip(err)
	}
	lines := float64(0)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m := &Metrics{}
		seen := make(map[uint64][dedupStrongIDLen]byte, 1<<16)
		collided := map[uint64]map[[dedupStrongIDLen]byte]struct{}{}
		br := bufio.NewReaderSize(nil, defaultReadBufBytes)
		if err := fastPathFile(context.Background(), path, seen, collided, &nullSink{}, br, newLineFormatter(), false, p, false, m, nil); err != nil {
			b.Fatal(err)
		}
		lines += float64(m.LinesRead.Load())
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/lines, "ns/line")
}

func BenchmarkFastPath_Clean1M(b *testing.B) { benchFastPath(b, "clean1m.txt", bestEffortParser{}) }
func BenchmarkFastPath_Mixed1M(b *testing.B) { benchFastPath(b, "mixed1m.txt", bestEffortParser{}) }
func BenchmarkFastPath_UTF16(b *testing.B)   { benchFastPath(b, "utf16.txt", bestEffortParser{}) }
func BenchmarkFastPath_Huge(b *testing.B)    { benchFastPath(b, "huge.txt", bestEffortParser{}) }

// bucketed phase-1 shard scaling: N workers over clean.txt chunk jobs,
// writers discard. withMetrics=false isolates shared-atomic cost.
func runShard(t testing.TB, corpus string, workers, buckets int, withMetrics bool) (time.Duration, int64) {
	jobs, err := buildChunkJobs(context.Background(), []string{corpusDir + corpus}, 16<<20, false)
	if err != nil {
		t.Skip(err)
	}
	writers := make([]*bucketWriter, buckets)
	for i := range writers {
		writers[i] = &bucketWriter{bw: bufio.NewWriterSize(io.Discard, 1<<20)}
	}
	var m *Metrics
	if withMetrics {
		m = &Metrics{}
	}
	ch := make(chan chunkJob, len(jobs))
	for _, j := range jobs {
		ch <- j
	}
	close(ch)
	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runShardWorker(context.Background(), ch, writers, false, bestEffortParser{metrics: m}, nil, m); err != nil {
				panic(err)
			}
		}()
	}
	wg.Wait()
	var lines int64 = 3_000_000
	if m != nil {
		lines = m.LinesRead.Load()
	}
	return time.Since(start), lines
}

func TestZZ_ShardScaling(t *testing.T) {
	if os.Getenv("ZZ_SHARD") == "" {
		t.Skip("set ZZ_SHARD=1")
	}
	for _, w := range []int{1, 8, 16} {
		for _, wm := range []bool{true, false} {
			best := time.Hour
			var lines int64
			for rep := 0; rep < 2; rep++ {
				d, l := runShard(t, "clean3m.txt", w, 256, wm)
				if d < best {
					best, lines = d, l
				}
			}
			t.Logf("workers=%2d metrics=%-5v best=%v  %.0f ns/line wall  %.2f Mlines/s", w, wm, best.Round(time.Millisecond),
				float64(best.Nanoseconds())/float64(lines), float64(lines)/best.Seconds()/1e6)
		}
	}
}

// ---------- 5. extra micro: colon fallback alloc, strict-lane recompute, atomics ----------

var labeledLines = []string{
	"URL: https://www.facebook.com/signin/v2/identifier",
	"Username: seflz4uf4h@gmail.com",
	"Password: 6Fju#_7leH",
	"Application: Google_[Chrome]_Default",
	"Soft: Chrome (Default)",
	"Host: https://login.live.com",
}

func BenchmarkPiece_ParseLineLabeledLines(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _, _, _, _ = ParseLine(labeledLines[i%len(labeledLines)], false)
	}
}

func BenchmarkPiece_ColonFallback(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _, _, _ = parseColonFallback(labeledLines[i%len(labeledLines)])
	}
}

// same decision, but bail before strings.Split when < 3 colons (len(parts) < 4)
func parseColonFallbackGuarded(line string) (url, login, password string, ok bool) {
	if strings.Count(line, ":") < 3 {
		return "", "", "", false
	}
	return parseColonFallback(line)
}

func BenchmarkPiece_ColonFallbackGuarded(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _, _, _ = parseColonFallbackGuarded(labeledLines[i%len(labeledLines)])
	}
}

func TestZZ_ColonFallbackGuardedEquivalent(t *testing.T) {
	n := 0
	for _, c := range []string{"clean1m.txt", "mixed1m.txt"} {
		for _, s := range corpusLines(t, c, 1_000_000) {
			a1, a2, a3, a4 := parseColonFallback(s)
			b1, b2, b3, b4 := parseColonFallbackGuarded(s)
			if a1 != b1 || a2 != b2 || a3 != b3 || a4 != b4 {
				t.Fatalf("diverge %q", s)
			}
			n++
		}
	}
	t.Logf("%d lines equivalent", n)
}

func BenchmarkPiece_StrictLaneAdmitted(b *testing.B) {
	ts := acceptedTuples(b, "clean.txt")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t := ts[i%len(ts)]
		_ = StrictLaneAdmitted(t.url, t.login, t.password)
	}
}

func BenchmarkPiece_ValidateFields(b *testing.B) {
	ts := acceptedTuples(b, "clean.txt")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		t := ts[i%len(ts)]
		_, _, _, _, _ = ValidateFields(t.url, t.login, t.password, false)
	}
}

// shared Metrics vs per-worker Metrics: 16 goroutines x 4 atomic adds/line,
// the shard loop's accept-path counter pattern (BytesRead, LinesRead,
// LinesAccepted, BytesShard)
func TestZZ_MetricsContention(t *testing.T) {
	if os.Getenv("ZZ_SHARD") == "" {
		t.Skip("set ZZ_SHARD=1")
	}
	const workers, perWorker = 16, 2_000_000
	run := func(shared bool) time.Duration {
		sm := &Metrics{}
		start := time.Now()
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				m := sm
				if !shared {
					m = &Metrics{}
				}
				for i := 0; i < perWorker; i++ {
					m.BytesRead.Add(64)
					m.LinesRead.Add(1)
					m.LinesAccepted.Add(1)
					m.BytesShard.Add(76)
				}
			}()
		}
		wg.Wait()
		return time.Since(start)
	}
	for rep := 0; rep < 3; rep++ {
		s, p := run(true), run(false)
		t.Logf("shared=%v (%.0f ns/line/worker)  private=%v (%.0f ns/line/worker)", s.Round(time.Millisecond),
			float64(s.Nanoseconds())/perWorker, p.Round(time.Millisecond), float64(p.Nanoseconds())/perWorker)
	}
}
