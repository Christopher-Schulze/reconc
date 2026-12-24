//go:build !windows

package privatefs

import (
	"fmt"
	"os"
	"syscall"
)

func validatePrivateFile(file *os.File, info os.FileInfo) error {
	if err := validatePrivateFileAllowLinks(file, info); err != nil {
		return err
	}
	return validatePrivateLinkCount(file, info)
}

func validatePrivateFileAllowLinks(file *os.File, info os.FileInfo) error {
	if file == nil || info == nil || !info.Mode().IsRegular() || info.Mode().Perm() != PrivateFileMode.Perm() {
		return fmt.Errorf("private file must be a regular file with mode 0600")
	}
	if err := validateCurrentUserOwner(info); err != nil {
		return err
	}
	return validatePrivateFileACL(file)
}

func validatePrivateLinkCount(_ *os.File, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat == nil || stat.Nlink != 1 {
		return fmt.Errorf("private file must have exactly one directory link")
	}
	return nil
}

func validateDirectorySecurity(file *os.File, info os.FileInfo) error {
	if info == nil || info.Mode().Perm() != PrivateDirectoryMode.Perm() {
		return fmt.Errorf("private directory must be a non-symlink directory with mode 0700")
	}
	if err := validateCurrentUserOwner(info); err != nil {
		return err
	}
	return validatePrivateDirectoryACL(file)
}

// ValidateDirectoryPath applies the private-directory contract to a path
// without opening it, for callers that repeat the check before every access.
func ValidateDirectoryPath(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != PrivateDirectoryMode.Perm() {
		return fmt.Errorf("private directory must be a non-symlink directory with mode 0700")
	}
	if err := validateCurrentUserOwner(info); err != nil {
		return err
	}
	return validatePrivatePathACL(path)
}

func secureDirectoryDescriptor(*os.File) error { return nil }
func secureFileDescriptor(*os.File) error      { return nil }

func openDirectoryDescriptor(path string) (*os.File, error) {
	return os.Open(path)
}

func validateCurrentUserOwner(info os.FileInfo) error {
	if !OwnedByCurrentUser(info) {
		return fmt.Errorf("private filesystem object must be owned by the current user")
	}
	return nil
}

// OwnedByCurrentUser reports whether the file belongs to the effective user.
func OwnedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat != nil && uint64(stat.Uid) == uint64(os.Geteuid())
}
