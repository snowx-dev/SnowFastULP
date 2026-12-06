//go:build !unix && !windows

package sflog

// newSourceID has no portable identity primitive on this platform: always
// zero, so deletion never refuses on identity (sources keep their candidate
// anchor).
func newSourceID(path string) SourceID { return SourceID{} }
