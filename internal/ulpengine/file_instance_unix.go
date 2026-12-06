//go:build !windows

package ulpengine

import "os"

// FileInstance identifies one on-disk file instance: (device, inode) on Unix.
type FileInstance struct {
	Dev uint64
	Ino uint64
}

// FileInstanceID captures path's instance identity at one moment. A
// content-preserving replacement (rename of a new file over the pathname)
// yields a different (dev, ino) even when size and mtime are restored, so an
// approval-time capture cannot be forged by restoring the stat snapshot.
// ok is false when the stat payload is unavailable (degrades to "cannot
// re-prove"; callers refuse to delete, never to a false match).
func FileInstanceID(path string) (FileInstance, bool) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return FileInstance{}, false
	}
	dev, ino, ok := archiveInstanceDevIno(fi)
	return FileInstance{Dev: dev, Ino: ino}, ok
}
