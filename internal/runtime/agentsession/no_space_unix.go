//go:build !windows

package agentsession

import "syscall"

// noSpaceErrors tell that a disk takes no more data.
var noSpaceErrors = []error{syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS}
