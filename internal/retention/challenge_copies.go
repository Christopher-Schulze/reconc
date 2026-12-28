package retention

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/filelock"
	"reconc.dev/reconc/internal/privatefs"
)

const (
	// ChallengeReceiptsName is the receipt directory of one project.
	ChallengeReceiptsName = "challenge-receipts"

	challengeCopiesName     = "challenge-copies"
	challengeCopyLockSuffix = ".lock"
)

// ChallengeCopy returns the directory for the private copy of one repository
// and the lock that guards it. The path is stable, so build caches that contain
// paths stay useful.
func ChallengeCopy(stateRoot, repoRoot string) (directory, lock string) {
	directory = filepath.Join(stateRoot, challengeCopiesName, filepath.Base(ProjectDir(stateRoot, repoRoot)))
	return directory, directory + challengeCopyLockSuffix
}

// RemoveTree deletes a private copy. Tools such as the Go module cache leave
// read-only directories behind, so a refused removal is retried once with the
// owner's write permission restored.
func RemoveTree(root string) error {
	if err := os.RemoveAll(root); err == nil {
		return nil
	}
	walkErr := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return nil
		}
		return os.Chmod(path, 0o700)
	})
	return errors.Join(walkErr, os.RemoveAll(root))
}

// pruneChallengeCopies removes copies that a killed challenge left behind. A
// running challenge holds the lock of its copy.
func pruneChallengeCopies(options Options, report *Report) ClassReport {
	class := ClassReport{Name: challengeCopiesName}
	root := filepath.Join(options.StateRoot, challengeCopiesName)
	entries, err := boundedio.ReadDirNoSymlink(root, maxRetentionDirectoryEntries)
	for range 20 {
		if !errors.Is(err, boundedio.ErrDirectorySnapshotChanged) {
			break
		}
		// Challenges of other repositories come and go. Every copy is checked
		// by its own lock below.
		time.Sleep(5 * time.Millisecond)
		entries, err = boundedio.ReadDirNoSymlink(root, maxRetentionDirectoryEntries)
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, boundedio.ErrDirectorySnapshotChanged) {
		return class
	}
	if err != nil {
		report.Errors = append(report.Errors, fmt.Sprintf("read challenge copies: %v", err))
		return class
	}
	for _, entry := range entries {
		if !entry.IsDir() || !isProjectKey(entry.Name()) || strings.HasSuffix(entry.Name(), challengeCopyLockSuffix) {
			continue
		}
		removed, err := removeAbandonedCopy(filepath.Join(root, entry.Name()), options.DryRun)
		if err != nil {
			report.Errors = append(report.Errors, fmt.Sprintf("remove challenge copy: %v", err))
		}
		if removed {
			class.FilesDeleted++
		} else {
			class.FilesKept++
		}
	}
	return class
}

func removeAbandonedCopy(directory string, dryRun bool) (removed bool, resultErr error) {
	lock, err := privatefs.OpenLock(directory + challengeCopyLockSuffix)
	if err != nil {
		return false, err
	}
	defer func() { resultErr = errors.Join(resultErr, lock.Close()) }()
	unlock, err := filelock.TryLock(lock)
	if err != nil {
		if filelock.IsContended(err) {
			return false, nil
		}
		return false, err
	}
	defer func() { resultErr = errors.Join(resultErr, unlock()) }()
	if dryRun {
		return true, nil
	}
	err = RemoveTree(directory)
	return err == nil, err
}
