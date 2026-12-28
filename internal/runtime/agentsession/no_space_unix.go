//go:build !windows

package agentsession

import "syscall"

// noSpaceErrors tell that a disk takes no more data, or none from this user.
var noSpaceErrors = []error{syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS, syscall.EACCES, syscall.EPERM}
