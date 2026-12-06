package sflog

// parse-perf lane scratch benchmarks (restored into the lane; skip without corpora).

import (
	"bytes"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/snowx-dev/SnowFastULP/internal/textenc"
	"github.com/snowx-dev/SnowFastULP/internal/ulpengine"
)

const corpusDir = "/tmp/parse-perf/corpus/"
const spillDir = "/tmp/parse-perf/tmp"

var corpusCache sync.Map

func headLines(b testing.TB, name string, n int) []byte {
	key := name + "#" + string(rune(n))
	if v, ok := corpusCache.Load(key); ok {
		return v.([]byte)
	}
	data, err := os.ReadFile(corpusDir + name)
	if err != nil {
		b.Skip(err)
	}
	end, cnt := 0, 0
	for end < len(data) && cnt < n {
		i := bytes.IndexByte(data[end:], '\n')
		if i < 0 {
			end = len(data)
			break
		}
		end += i + 1
		cnt++
	}
	out := data[:end]
	corpusCache.Store(key, out)
	return out
}

func benchStream(b *testing.B, corpus string, lines int) {
	member := headLines(b, corpus, lines)
	n := 0
	b.SetBytes(int64(len(member)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := ParseCredentialsStreamWithMode(bytes.NewReader(member), "m", spillDir, false, func(Credential) error { n++; return nil })
		if err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*lines), "ns/line")
}

// small member: stays in the 8 KiB in-memory sink head
func BenchmarkStream_Clean60(b *testing.B)   { benchStream(b, "clean1m.txt", 60) }
func BenchmarkStream_Clean100k(b *testing.B) { benchStream(b, "clean1m.txt", 100_000) }
func BenchmarkStream_Mixed100k(b *testing.B) { benchStream(b, "mixed1m.txt", 100_000) }

func BenchmarkStream_UTF16(b *testing.B) {
	data, err := os.ReadFile(corpusDir + "utf16.txt")
	if err != nil {
		b.Skip(err)
	}
	data = data[:6_400_000] // ~100k lines, even byte count
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := ParseCredentialsStreamWithMode(bytes.NewReader(data), "m", spillDir, false, func(Credential) error { return nil }); err != nil {
			b.Fatal(err)
		}
	}
}

// raw decode cost of textenc for UTF-8 passthrough vs UTF-16
func BenchmarkTextenc_UTF8Passthrough(b *testing.B) {
	data := headLines(b, "clean1m.txt", 100_000)
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		_, _ = io.Copy(io.Discard, textenc.WrapReader(bytes.NewReader(data)))
	}
}

func BenchmarkTextenc_UTF16Decode(b *testing.B) {
	data, err := os.ReadFile(corpusDir + "utf16.txt")
	if err != nil {
		b.Skip(err)
	}
	data = data[:6_400_000]
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		_, _ = io.Copy(io.Discard, textenc.WrapReader(bytes.NewReader(data)))
	}
}

// isolated labeled-scan key classification on colon lines
func BenchmarkPiece_ClassifyField(b *testing.B) {
	keys := []string{"https", "http", "accounts.google.com", "android", "url", "password"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = classifyField(keys[i%len(keys)])
	}
}

func classifyFieldFast(key string) string {
	for i := 0; i < len(key); i++ {
		if c := key[i]; c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r' || c >= 0x80 {
			key = strings.Join(strings.Fields(key), " ")
			break
		}
	}
	switch {
	case urlAlias[key]:
		return "url"
	case userAlias[key]:
		return "username"
	case passAlias[key]:
		return "password"
	default:
		return ""
	}
}

func BenchmarkPiece_ClassifyFieldFast(b *testing.B) {
	keys := []string{"https", "http", "accounts.google.com", "android", "url", "password"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = classifyFieldFast(keys[i%len(keys)])
	}
}

func TestZZ_ClassifyFastEquivalent(t *testing.T) {
	data := headLines(t, "mixed1m.txt", 1_000_000)
	n := 0
	for _, l := range strings.Split(string(data), "\n") {
		if k, _, ok := splitField(strings.TrimRight(l, "\r")); ok {
			if classifyField(k) != classifyFieldFast(k) {
				t.Fatalf("diverge %q", k)
			}
			n++
		}
	}
	for _, k := range []string{"user  name", "user\tname", "user\u00a0name", "user\u2003name", "pass word", "url"} {
		if classifyField(k) != classifyFieldFast(k) {
			t.Fatalf("diverge %q", k)
		}
	}
	t.Logf("%d keys equivalent", n)
}

// emit gate per credential (worker side)
func gateCreds(b testing.TB) []Credential {
	var out []Credential
	_, err := ParseCredentialsStreamWithMode(bytes.NewReader(headLines(b, "clean1m.txt", 200_000)), "m", spillDir, false, func(c Credential) error {
		out = append(out, c)
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	return out
}

func BenchmarkGate_FormatCredential(b *testing.B) {
	creds := gateCreds(b)
	e := &Engine{}
	f := ulpengine.NewStableFormatter()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := e.formatCredentialWith(f, creds[i%len(creds)]); err != nil {
			b.Fatal(err)
		}
	}
}

// single fan-in writer: serial ceiling of the sfl run
func formattedLines(b testing.TB) []string {
	creds := gateCreds(b)
	e := &Engine{}
	f := ulpengine.NewStableFormatter()
	out := make([]string, 0, len(creds))
	for _, c := range creds {
		l, err := e.formatCredentialWith(f, c)
		if err == nil {
			out = append(out, l)
		}
	}
	return out
}

func benchWriter(b *testing.B, keyOf func(string) (uint64, [16]byte, bool)) {
	lines := formattedLines(b)
	b.ResetTimer()
	total := 0
	for i := 0; i < b.N; i++ {
		ch := make(chan string, 4096)
		go func() {
			for _, l := range lines {
				ch <- l
			}
			close(ch)
		}()
		if _, err := runWriter(ch, io.Discard, nil, keyOf); err != nil {
			b.Fatal(err)
		}
		total += len(lines)
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(total), "ns/line")
}

func BenchmarkWriter_DedupKeyForLine(b *testing.B) {
	benchWriter(b, func(l string) (uint64, [16]byte, bool) { return ulpengine.DedupKeyStrongForLine(l, false) })
}
func BenchmarkWriter_NoKey(b *testing.B) { benchWriter(b, nil) }

// many producers into one chan string: channel cost under contention
func TestZZ_ChannelFanIn(t *testing.T) {
	lines := formattedLines(t)
	for _, prod := range []int{1, 4, 16} {
		ch := make(chan string, 4096)
		start := time.Now()
		var wg sync.WaitGroup
		for p := 0; p < prod; p++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for _, l := range lines {
					ch <- l
				}
			}()
		}
		go func() { wg.Wait(); close(ch) }()
		n := 0
		for range ch {
			n++
		}
		d := time.Since(start)
		t.Logf("producers=%2d  %.0f ns/line through chan", prod, float64(d.Nanoseconds())/float64(n))
	}
}

// engine/archive shape: the parser's winner sink replays into a SECOND
// credSink (processFile / zip member), which is replayed again later.
func BenchmarkStream_Clean100kDoubleSink(b *testing.B) {
	member := headLines(b, "clean1m.txt", 100_000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		outer := newCredSink(spillDir, "m")
		if _, err := ParseCredentialsStreamWithMode(bytes.NewReader(member), "m", spillDir, false, outer.add); err != nil {
			b.Fatal(err)
		}
		if err := outer.replay(func(Credential) error { return nil }); err != nil {
			b.Fatal(err)
		}
		outer.discard()
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*100_000), "ns/line")
}

func BenchmarkSink_SpillReplay100k(b *testing.B) {
	creds := gateCreds(b)[:100_000]
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := newCredSink(spillDir, "m")
		for _, c := range creds {
			_ = s.add(c)
		}
		_ = s.replay(func(Credential) error { return nil })
		s.discard()
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*100_000), "ns/cred")
}

// labeled-key classify: current splitField+classifyField vs zero-alloc lower
var labeledKeyLines = []string{
	"URL: https://www.facebook.com/signin/v2/identifier",
	"Username: seflz4uf4h@gmail.com",
	"Password: 6Fju#_7leH",
	"Application: Google_[Chrome]_Default",
	"https://www.facebook.com/signin:user@gmail.com:pw",
}

func BenchmarkPiece_SplitClassifyLabeled(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if k, _, ok := splitField(labeledKeyLines[i%len(labeledKeyLines)]); ok {
			_ = classifyField(k)
		}
	}
}

// lowercases the trimmed key into a stack buffer; map lookups with
// m[string(buf)] do not allocate. Falls back to the current path for long
// or whitespace/non-ASCII keys.
func classifyKeyNoAlloc(line string) (string, bool) {
	i := strings.IndexByte(line, ':')
	if i <= 0 {
		return "", false
	}
	key := strings.TrimSpace(line[:i])
	var buf [32]byte
	if len(key) > len(buf) {
		return classifyField(strings.ToLower(key)), true
	}
	for j := 0; j < len(key); j++ {
		c := key[j]
		if c <= ' ' || c >= 0x80 {
			return classifyField(strings.ToLower(key)), true
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		buf[j] = c
	}
	k := buf[:len(key)]
	switch {
	case urlAlias[string(k)]:
		return "url", true
	case userAlias[string(k)]:
		return "username", true
	case passAlias[string(k)]:
		return "password", true
	}
	return "", true
}

func BenchmarkPiece_SplitClassifyLabeledNoAlloc(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _ = classifyKeyNoAlloc(labeledKeyLines[i%len(labeledKeyLines)])
	}
}

func TestZZ_ClassifyNoAllocEquivalent(t *testing.T) {
	data := string(headLines(t, "mixed1m.txt", 1_000_000))
	lines := append(strings.Split(data, "\n"), labeledKeyLines...)
	lines = append(lines, "USER NAME: x", "User\tName: x", "PASS\u00a0WORD: y", "ÜRL: z", "  Url  : q")
	n := 0
	for _, l := range lines {
		k, _, ok := splitField(l)
		got, ok2 := classifyKeyNoAlloc(l)
		if ok != ok2 || (ok && classifyField(k) != got) {
			t.Fatalf("diverge %q", l)
		}
		n++
	}
	t.Logf("%d lines equivalent", n)
}

// bound for a hand-rolled UTF-16LE->UTF-8 ASCII fast path (not a full decoder)
func BenchmarkTextenc_UTF16ASCIIFastBound(b *testing.B) {
	data, err := os.ReadFile(corpusDir + "utf16.txt")
	if err != nil {
		b.Skip(err)
	}
	data = data[2:6_400_002]
	out := make([]byte, len(data)/2)
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		n := 0
		for j := 0; j+1 < len(data); j += 2 {
			if data[j+1] != 0 || data[j] >= 0x80 {
				// non-ASCII unit: real decoder would take the slow path here
				continue
			}
			out[n] = data[j]
			n++
		}
		_ = out[:n]
	}
}
