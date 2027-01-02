//go:build unix

package testtemp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	rootPrefix = "reconc-go-test-"
	// maxRoots bounds the test runs of one package at the same time.
	maxRoots = 64
)

// claimRoot creates the same root in every run of a package. The go command compiles a
// package for its directory, so a project of a test that is written again in the same place
// costs no second compilation. A lock keeps two runs apart and ends with the process. Its
// file holds the process number, which tells scripts/tests/go-test-all.sh whose root it is.
// System calls keep the lock out of the record that go test makes of a test's inputs.
func claimRoot(parent, name string) (root string, release func() error, err error) {
	for slot := range maxRoots {
		root := filepath.Join(parent, rootPrefix+name+"-"+strconv.Itoa(slot))
		lock, err := syscall.Open(root+".lock", syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			continue
		}
		closeLock := func() error { return syscall.Close(lock) }
		if syscall.Flock(lock, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			if err := closeLock(); err != nil {
				return "", nil, err
			}
			continue
		}
		if err := errors.Join(removeAll(root), os.Mkdir(root, 0o700)); err != nil {
			// Somebody else owns what is there.
			if err := closeLock(); err != nil {
				return "", nil, err
			}
			continue
		}
		owner := []byte(strconv.Itoa(os.Getpid()) + "\n")
		_, writeErr := syscall.Pwrite(lock, owner, 0)
		if err := errors.Join(syscall.Ftruncate(lock, int64(len(owner))), writeErr); err != nil {
			return "", nil, errors.Join(fmt.Errorf("name the owner of %s: %w", root, err), os.RemoveAll(root), closeLock())
		}
		return root, func() error { return errors.Join(removeAll(root), closeLock()) }, nil
	}
	return "", nil, fmt.Errorf("no free root below %s for the tests of %s", parent, name)
}

// removeAll also removes directories that a test left without write permission.
func removeAll(root string) error {
	err := os.RemoveAll(root)
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if entry != nil && entry.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(root)
}

// packageName is the directory of the package under test, short and without separators.
func packageName() (string, error) {
	directory, err := os.Getwd()
	if err != nil {
		return "", err
	}
	name := filepath.Base(filepath.Dir(directory)) + "-" + filepath.Base(directory)
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '_'
	}, name), nil
}
