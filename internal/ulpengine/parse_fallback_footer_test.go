package ulpengine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Debug footer pins (§3.4): tmStrip/anchor beside rejectReasons whenever the
// builtin parser ran (0/0 = lanes active, nothing recovered); the
// custom-parser marker replaces it when -parse-rules/-parse-delims
// short-circuited the lanes.
func TestBestEffortDebugFooter(t *testing.T) {
	d := t.TempDir()
	in := filepath.Join(d, "in.txt")
	writeFile(t, in, glueLine+"\n"+g04Line+"\n")
	debugPath := filepath.Join(d, "debug.log")
	dbg, err := NewDebugLog(debugPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbg.Close()

	r, err := Resolve(Config{
		Inputs:     []string{in},
		Output:     filepath.Join(d, "out.txt"),
		TempDir:    filepath.Join(d, "shards"),
		Workers:    2,
		Buckets:    4,
		BestEffort: true,
		Debug:      dbg,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := &Metrics{}
	if err := Run(context.Background(), r, m); err != nil {
		t.Fatal(err)
	}
	dbg.LogCompletion(m, time.Second, r, false)
	raw, err := os.ReadFile(debugPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, "tmStrip=1 anchor=1") {
		t.Fatalf("footer missing tmStrip=1 anchor=1:\n%s", s)
	}
}

func TestBestEffortDebugFooterCustomParser(t *testing.T) {
	d := t.TempDir()
	in := filepath.Join(d, "in.txt")
	writeFile(t, in, glueLine+"\n"+g04Line+"\n")
	debugPath := filepath.Join(d, "debug.log")
	dbg, err := NewDebugLog(debugPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dbg.Close()

	dp, err := NewDelimParser("|")
	if err != nil {
		t.Fatal(err)
	}
	r, err := Resolve(Config{
		Inputs:     []string{in},
		Output:     filepath.Join(d, "out.txt"),
		TempDir:    filepath.Join(d, "shards"),
		Workers:    2,
		Buckets:    4,
		BestEffort: true,
		Parser:     dp,
		Debug:      dbg,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.ParserDesc = "delims \"|\"" // cmd/sfu sets the badge text
	m := &Metrics{}
	dbg.LogCompletion(m, time.Second, r, false)
	raw, err := os.ReadFile(debugPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `custom-parser delims "|" (best-effort lanes disabled)`) {
		t.Fatalf("footer missing custom-parser marker:\n%s", s)
	}
	if strings.Contains(s, "tmStrip=") {
		t.Fatalf("footer printed fallback counters with a custom parser:\n%s", s)
	}
}
