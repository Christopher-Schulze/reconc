//go:build windows

package agentsession

import (
	"encoding/hex"
	"fmt"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileChangeTime is the modification time; the change time needs a handle.
func fileChangeTime(info os.FileInfo) time.Time { return info.ModTime() }

type windowsFileBasicInfo struct {
	CreationTime   int64
	LastAccessTime int64
	LastWriteTime  int64
	ChangeTime     int64
	Attributes     uint32
	_              uint32
}

type windowsFileIDInfo struct {
	VolumeSerialNumber uint64
	FileID             [16]byte
}

// platformGenerationUnchanged compares the generation the path has now for
// both observations, as Windows reads it from the path.
func platformGenerationUnchanged(path string, before, after os.FileInfo) bool {
	beforeGeneration, beforeOK := platformFileGeneration(path, before)
	afterGeneration, afterOK := platformFileGeneration(path, after)
	return beforeOK == afterOK && (!beforeOK || beforeGeneration == afterGeneration)
}

func platformFileGeneration(path string, _ os.FileInfo) (generation string, reliable bool) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", false
	}
	handle, err := windows.CreateFile(
		name,
		windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT,
		0,
	)
	if err != nil {
		return "", false
	}
	defer func() {
		if windows.CloseHandle(handle) != nil {
			reliable = false
		}
	}()
	var basic windowsFileBasicInfo
	if err := windows.GetFileInformationByHandleEx(
		handle,
		windows.FileBasicInfo,
		(*byte)(unsafe.Pointer(&basic)),
		uint32(unsafe.Sizeof(basic)),
	); err != nil {
		return "", false
	}
	var identity windowsFileIDInfo
	if err := windows.GetFileInformationByHandleEx(
		handle,
		windows.FileIdInfo,
		(*byte)(unsafe.Pointer(&identity)),
		uint32(unsafe.Sizeof(identity)),
	); err != nil {
		return "", false
	}
	return fmt.Sprintf(
		"volume=%d;file=%s;change=%d;write=%d;attributes=%d",
		identity.VolumeSerialNumber,
		hex.EncodeToString(identity.FileID[:]),
		basic.ChangeTime,
		basic.LastWriteTime,
		basic.Attributes,
	), true
}
