//go:build windows

package pathident

import "strings"

// Equal reports whether two path spellings identify the same prospective
// path. On Windows NTFS this is case-insensitive EqualFold.
func Equal(a, b string) bool { return strings.EqualFold(a, b) }
