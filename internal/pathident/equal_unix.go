//go:build !windows

package pathident

// Equal reports whether two path spellings identify the same prospective
// path. On Unix this is byte equality.
func Equal(a, b string) bool { return a == b }
