package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/hooks"
)

// ReleaseUninstalledHook takes a hook that was uninstalled out of the portable
// receipt, so a later sync does not bring it back. A file that stays because it
// also holds settings of the user belongs to the user from then on. The wrapper goes
// with the last hook that calls it, and wrapperRemoved tells that.
func ReleaseUninstalledHook(repoRoot, kind string) (wrapperRemoved bool, err error) {
	receipt, err := LoadRepositoryReceipt(repoRoot)
	if errors.Is(err, os.ErrNotExist) || err == nil && !containsString(receipt.Hooks, kind) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = WithRepositoryTransaction(repoRoot, func(root string) error {
		if err := ensureNoPendingRepositorySync(root); err != nil {
			return err
		}
		current, err := LoadRepositoryReceipt(root)
		if err != nil {
			return err
		}
		next := copyRepositoryReceipt(current)
		wrapperUsed, err := wrapperInUse(root)
		if err != nil {
			return err
		}
		var wrapper []ManagedFile
		owns := func(component string) bool {
			return component == "hook:"+kind || component == "hook-activation:"+kind
		}
		var paths []string
		next.ManagedFiles = next.ManagedFiles[:0]
		for _, file := range current.ManagedFiles {
			if owns(file.Component) {
				paths = append(paths, file.Path)
				if err := removeEmptySettings(root, file.Path); err != nil {
					return err
				}
				continue
			}
			if !wrapperUsed && strings.HasPrefix(file.Component, "hook-wrapper") {
				paths, wrapper = append(paths, file.Path), append(wrapper, file)
				continue
			}
			next.ManagedFiles = append(next.ManagedFiles, file)
		}
		next.ManagedBlocks = next.ManagedBlocks[:0]
		for _, block := range current.ManagedBlocks {
			if owns(block.Component) {
				paths = append(paths, block.Path)
				continue
			}
			next.ManagedBlocks = append(next.ManagedBlocks, block)
		}
		for _, file := range wrapper {
			removed, err := removeUnchangedFile(root, file)
			if err != nil {
				return err
			}
			wrapperRemoved = wrapperRemoved || removed
		}
		next.Hooks = removeString(next.Hooks, kind)
		for _, path := range paths {
			// In a linked worktree .git is a file, and the hooks belong to the main checkout.
			if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path))); err == nil {
				next.UserOwnedPaths = append(next.UserOwnedPaths, path)
			} else if !errors.Is(err, os.ErrNotExist) && !belongsToMainCheckout(root, path) {
				return fmt.Errorf("inspect %s: %w", path, err)
			}
		}
		next.Generation++
		normalizeRepositoryReceipt(next)
		next.ReceiptDigest = ""
		if next.ReceiptDigest, err = computeRepositoryReceiptDigest(next); err != nil {
			return err
		}
		body, err := encodeRepositoryReceipt(next)
		if err != nil {
			return err
		}
		target, err := safeRepositorySyncPath(root, RepositoryReceiptRelativePath)
		if err != nil {
			return err
		}
		_, err = atomicfile.WriteIfChanged(target, body, 0o644)
		return err
	})
	return wrapperRemoved, err
}

// wrapperInUse reports whether an installed hook calls the wrapper, also one that the
// receipt does not list.
func wrapperInUse(root string) (bool, error) {
	statuses, err := hooks.InspectPlatforms(root)
	if err != nil {
		return false, fmt.Errorf("inspect the remaining hooks: %w", err)
	}
	return slices.ContainsFunc(statuses, func(status hooks.PlatformStatus) bool {
		platform, known := hooks.PlatformForKind(status.Kind)
		return known && platform.Activation.RequiresWrapper && status.State != hooks.StateAbsent
	}), nil
}

// removeEmptySettings removes a settings file that the setup created and that says nothing
// without its hooks.
func removeEmptySettings(root, relative string) error {
	body, err := readRepositoryRegularFile(root, relative)
	if errors.Is(err, os.ErrNotExist) || err == nil && !hooks.SaysNothing(body) {
		return nil
	}
	if belongsToMainCheckout(root, relative) {
		return nil
	}
	if err != nil {
		return err
	}
	target, err := safeBootstrapTarget(root, relative)
	if err != nil {
		return err
	}
	if err := os.Remove(target); err != nil {
		return fmt.Errorf("remove %s: %w", relative, err)
	}
	removeEmptyParents(root, relative)
	return nil
}

// removeUnchangedFile removes a file that still has the recorded content.
func removeUnchangedFile(root string, file ManagedFile) (bool, error) {
	body, err := readRepositoryRegularFile(root, file.Path)
	if errors.Is(err, os.ErrNotExist) || err == nil && contentIdentity(file.Component, body) != file.SHA256 {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	target, err := safeBootstrapTarget(root, file.Path)
	if err != nil {
		return false, err
	}
	if err := os.Remove(target); err != nil {
		return false, fmt.Errorf("remove %s: %w", file.Path, err)
	}
	removeEmptyParents(root, file.Path)
	return true, nil
}

// removeEmptyParents removes the directories above a removed file that hold nothing else.
func removeEmptyParents(root, relative string) {
	for directory := path.Dir(relative); directory != "."; directory = path.Dir(directory) {
		if os.Remove(filepath.Join(root, filepath.FromSlash(directory))) != nil {
			return
		}
	}
}
