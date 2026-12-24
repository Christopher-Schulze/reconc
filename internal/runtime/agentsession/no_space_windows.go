package agentsession

import "golang.org/x/sys/windows"

// noSpaceErrors tell that a disk takes no more data.
var noSpaceErrors = []error{windows.ERROR_DISK_FULL, windows.ERROR_HANDLE_DISK_FULL, windows.ERROR_DISK_QUOTA_EXCEEDED, windows.ERROR_WRITE_PROTECT}
