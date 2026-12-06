//go:build windows

package ulpengine

import "golang.org/x/sys/windows"

// FileInstance identifies one on-disk file instance on Windows: the volume
// serial number plus the NTFS file index (the dev+ino analog).
type FileInstance struct {
	Dev uint64 // volume serial number
	Ino uint64 // file index
}

// FileInstanceID opens path by handle and reads its instance identity. A
// same-size/same-mtime replacement produces a new file index, so this closes
// the gap where an ordinary Windows stat snapshot (size + mtime only) lets a
// replacement pass an unchanged-file veto. ok is false when the file cannot
// be opened or identified — callers must refuse to delete, never treat the
// capture as a match.
func FileInstanceID(path string) (FileInstance, bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return FileInstance{}, false
	}
	h, err := windows.CreateFile(
		p,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return FileInstance{}, false
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return FileInstance{}, false
	}
	return FileInstance{
		Dev: uint64(info.VolumeSerialNumber),
		Ino: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow),
	}, true
}
