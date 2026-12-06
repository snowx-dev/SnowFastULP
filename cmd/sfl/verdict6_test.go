package main

// Verdict follow-up item 6 (2026-11-30 owner): the TSV sidecar escaping must
// escape literal backslashes FIRST, then \t \n \r — otherwise a name carrying
// a literal "\t" text and a name carrying a real tab collapse to the same
// escaped field and the sidecar is not invertible. The writer's schema
// integrity stays pinned end-to-end in TestVerdict3_tsv_tab_escaping.

import (
	"strings"
	"testing"
)

// tsvUnescape inverts the writer's documented scheme: \\ → backslash, \t →
// TAB, \n → LF, \r → CR; any other \x pair stays literal.
func tsvUnescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		switch s[i+1] {
		case '\\':
			b.WriteByte('\\')
		case 't':
			b.WriteByte('\t')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		default:
			b.WriteByte(s[i])
			b.WriteByte(s[i+1])
		}
		i++
	}
	return b.String()
}

// TestVerdict6_tsv_backslash_first: a name containing a literal backslash
// followed by a tab round-trips unambiguously, and the escaped forms of a
// literal "\t" text and a real tab stay distinct.
func TestVerdict6_tsv_backslash_first(t *testing.T) {
	in := `v\` + "\t" + `x` // literal backslash, then a real tab
	esc := tsvEsc.Replace(in)
	if got := tsvUnescape(esc); got != in {
		t.Fatalf("backslash+tab round-trip: %q -> %q -> %q", in, esc, got)
	}
	escLiteral := tsvEsc.Replace(`v\tx`) // literal backslash-t text
	escTab := tsvEsc.Replace("v\tx")     // real tab
	if escLiteral == escTab {
		t.Fatalf("a literal \\t name and a real tab escaped to the SAME field %q — not invertible", escLiteral)
	}
}
