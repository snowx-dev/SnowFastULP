package sflog

// Item 92 (cookie calibration) parser pins: the Netscape column projection
// (path=cols[2], secure=cols[3] normalized), the #HttpOnly_ prefix →
// httpOnly=true + verbatim name, host_only best-effort, and the secure
// "anything else passes verbatim + counted" rule. RED at base as
// compile-RED (the projected fields did not exist).

import "testing"

func TestCookieItem92_parserProjection(t *testing.T) {
	body := ".claude.ai\tTRUE\t/profile\tTRUE\t0\t__session\tsessAAA\n" +
		"claude.ai\tTRUE\t/archive\tMAYBE\t30275997381\tforever\tlong\n" +
		"#HttpOnly_.google.com\tTRUE\t/accounts\tTRUE\t1900000000\tHSID\thsid1\n" +
		"#HttpOnly_bad\tTRUE\t/\tTRUE\t0\tbroken\n" +
		".discord.com\tTRUE\t\tTRUE\t1800000000\tnopath\tpv\n"
	rows, malformed, secureRaw := parseCookieTSV([]byte(body))
	if len(rows) != 4 {
		t.Fatalf("rows = %d, want 4 (malformed prefixed row dropped): %+v", len(rows), rows)
	}
	if malformed != 1 {
		t.Fatalf("malformed = %d, want 1 (the 6-col prefixed HttpOnly row counts)", malformed)
	}
	if secureRaw != 1 {
		t.Fatalf("secureRaw = %d, want 1 (only the MAYBE value is verbatim)", secureRaw)
	}
	if rows[0].Path != "/profile" || rows[0].Secure != "true" || rows[0].HTTPOnly || rows[0].HostOnly {
		t.Errorf("row0 = %+v", rows[0])
	}
	if rows[1].Secure != "MAYBE" {
		t.Errorf("verbatim secure lost: %+v", rows[1])
	}
	if !rows[1].HostOnly {
		t.Errorf("bare domain must project hostOnly=true: %+v", rows[1])
	}
	if !rows[2].HTTPOnly || rows[2].Name != "HSID" {
		t.Errorf("HttpOnly prefix must set the flag and keep the name verbatim: %+v", rows[2])
	}
	if rows[3].Path != "" {
		t.Errorf("empty path must stay empty, got %q", rows[4].Path)
	}
}

func TestCookieItem92_normalizeSecureVariants(t *testing.T) {
	cases := map[string]string{
		"TRUE": "true", "true": "true", "1": "true",
		"FALSE": "false", "false": "false", "0": "false", "": "false",
		"MAYBE": "MAYBE", "True ": "true",
	}
	for in, want := range cases {
		if got := normalizeSecure(in); got != want {
			t.Errorf("normalizeSecure(%q) = %q, want %q", in, got, want)
		}
	}
}
