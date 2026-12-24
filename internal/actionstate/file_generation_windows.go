//go:build windows

package actionstate

import (
	"encoding/hex"
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

type generationWindowsFileBasicInfo struct {
	CreationTime, LastAccessTime, LastWriteTime, ChangeTime int64
	Attributes                                              uint32
	_                                                       uint32
}

type generationWindowsFileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

// FileGeneration identifies the content state of one file by operating-system
// facts that cannot be set back: its object identity and its change time.
func FileGeneration(path string) (generation string, resultErr error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, windows.CloseHandle(handle)) }()
	var basic generationWindowsFileBasicInfo
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))); err != nil {
		return "", err
	}
	var identity generationWindowsFileIDInfo
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileIdInfo,
		(*byte)(unsafe.Pointer(&identity)), uint32(unsafe.Sizeof(identity))); err != nil {
		return "", err
	}
	return fmt.Sprintf("volume=%d;file=%s;change=%d;write=%d;attributes=%d",
		identity.VolumeSerialNumber, hex.EncodeToString(identity.FileID[:]), basic.ChangeTime,
		basic.LastWriteTime, basic.Attributes), nil
}
