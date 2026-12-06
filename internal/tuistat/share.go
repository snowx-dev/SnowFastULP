package tuistat

import "fmt"

// ShareParen formats n as a share of of for final-summary partitions.
// Returns "" when of <= 0, n < 0, n > of, n == of, or when the one-decimal
// display would round to 100.0% / 0.0% (near-whole and near-zero noise).
func ShareParen(n, of int64) string {
	if of <= 0 || n < 0 || n > of || n == of {
		return ""
	}
	pct := 100 * float64(n) / float64(of)
	shown := fmt.Sprintf("%.1f", pct)
	if shown == "100.0" || shown == "0.0" {
		return ""
	}
	return " (" + shown + "%)"
}

// ShareApprox is the badge surfaces' always-show variant (user decision
// 2026-11-28): exact walls display plainly, near-walls carry a "~" instead of
// ShareParen's suppression. Same sanity guards (of <= 0, n < 0, n > of → ""),
// same one-decimal rounding partition — the non-degenerate output is
// byte-identical to ShareParen's.
func ShareApprox(n, of int64) string {
	if of <= 0 || n < 0 || n > of {
		return ""
	}
	if n == of {
		return " (100.0%)"
	}
	pct := 100 * float64(n) / float64(of)
	shown := fmt.Sprintf("%.1f", pct)
	switch {
	case shown == "100.0":
		return " (~100%)"
	case n == 0:
		return " (0.0%)"
	case shown == "0.0":
		return " (~0%)"
	}
	return " (" + shown + "%)"
}
