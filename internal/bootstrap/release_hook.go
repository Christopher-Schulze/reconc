package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"reconc.dev/reconc/internal/atomicfile"
)

// ReleaseUninstalledHook takes a hook that was uninstalled out of the portable
// receipt, so a later sync does not bring it back. A file that stays because it
// also holds settings of the user belongs to the user from then on.
func ReleaseUninstalledHook(repoRoot, kind string) error {
	receipt, err := LoadRepositoryReceipt(repoRoot)
	if errors.Is(err, os.ErrNotExist) || err == nil && !containsString(receipt.Hooks, kind) {
		return nil
	}
	if err != nil {
		return err
	}
	return WithRepositoryTransaction(repoRoot, func(root string) error {
		if err := ensureNoPendingRepositorySync(root); err != nil {
			return err
		}
		current, err := LoadRepositoryReceipt(root)
		if err != nil {
			return err
		}
		next := copyRepositoryReceipt(current)
		owns := func(component string) bool {
			return component == "hook:"+kind || component == "hook-activation:"+kind
		}
		var paths []string
		next.ManagedFiles = next.ManagedFiles[:0]
		for _, file := range current.ManagedFiles {
			if owns(file.Component) {
				paths = append(paths, file.Path)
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
		next.Hooks = removeString(next.Hooks, kind)
		for _, path := range paths {
			if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path))); err == nil {
				next.UserOwnedPaths = append(next.UserOwnedPaths, path)
			} else if !errors.Is(err, os.ErrNotExist) {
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
}
