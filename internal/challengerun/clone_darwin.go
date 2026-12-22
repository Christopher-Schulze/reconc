//go:build darwin

package challengerun

import "golang.org/x/sys/unix"

// cloneDirectory copies a directory tree with one call that shares all blocks.
func cloneDirectory(source, target string) error {
	return unix.Clonefile(source, target, unix.CLONE_NOFOLLOW)
}

func cloneFile(source, target string) error {
	return unix.Clonefile(source, target, unix.CLONE_NOFOLLOW)
}
