//go:build windows

package sflog

import "golang.org/x/sys/windows"

// newSourceID captures a path's on-disk identity at call time (zero on any
// failure): volume serial + file index, the NTFS identity os.SameFile
// compares. FILE_FLAG_BACKUP_SEMANTICS admits directories.
func newSourceID(path string) SourceID {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return SourceID{}
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return SourceID{}
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return SourceID{}
	}
	return SourceID{
		Dev: uint64(info.VolumeSerialNumber),
		Ino: uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow),
	}
}
