//go:build unix

package sflog

import (
	"os"
	"syscall"
)

// newSourceID captures a path's on-disk identity at call time (zero on any
// failure). Lstat so a symlink's identity is the link's own — a replaced
// referent never matches the scan-time anchor.
func newSourceID(path string) SourceID {
	fi, err := os.Lstat(path)
	if err != nil {
		return SourceID{}
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return SourceID{Dev: uint64(st.Dev), Ino: uint64(st.Ino)}
	}
	return SourceID{}
}
