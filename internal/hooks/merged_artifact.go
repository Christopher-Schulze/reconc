package hooks

import (
	"fmt"
	"os"
	"path"
	"path/filepath"

	"reconc.dev/reconc/internal/boundedio"
)

// MergedArtifact returns the settings file that Install would write over
// existing. It reports false for a kind without a shared settings file and for
// content that Install would refuse or whose edited Reconc entries it would
// drop. It runs the installer itself in a private directory, so the preview
// cannot differ from the installation.
func MergedArtifact(kind string, existing []byte) (content string, merged bool, err error) {
	definition, ok := lookupPlatformDefinition(kind)
	if !ok {
		return "", false, fmt.Errorf("unknown hook kind %q", kind)
	}
	switch definition.InstallMode {
	case InstallNestedJSON, InstallNestedEventsJSON, InstallFlatJSON, InstallOwnedJSON:
	default:
		return "", false, nil
	}
	directory, err := os.MkdirTemp("", "reconc-hook-merge-")
	if err != nil {
		return "", false, fmt.Errorf("create hook merge directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(directory); removeErr != nil && err == nil {
			content, merged, err = "", false, fmt.Errorf("remove hook merge directory: %w", removeErr)
		}
	}()
	target := filepath.Join(directory, filepath.FromSlash(definition.TargetPath))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", false, fmt.Errorf("create hook merge target: %w", err)
	}
	if err := os.WriteFile(target, existing, 0o600); err != nil {
		return "", false, fmt.Errorf("write hook merge target: %w", err)
	}
	report, installErr := installPlatform(definition, directory, false)
	if installErr != nil || len(report.DroppedUserEdits) != 0 {
		return "", false, nil
	}
	body, err := boundedio.ReadRegularFile(target, maxManagedArtifactBytes)
	if err != nil {
		return "", false, fmt.Errorf("read merged hook settings: %w", err)
	}
	return string(body), true, nil
}

// ManagedArtifact reports whether data is a hook file that Reconc generated.
func ManagedArtifact(kind string, data []byte) bool { return managedPlatformArtifact(kind, data) }

// GitPreCommitTarget reports whether init can install the managed pre-commit
// hook at its standard path. When another tool runs the Git hooks, it names
// that tool's hook file or directory. A linked worktree has no hook of its own.
func GitPreCommitTarget(root string) (installable bool, other string, err error) {
	target, display, err := activeGitPreCommitPath(root)
	if err != nil {
		return false, "", fmt.Errorf("resolve active Git hooks path: %w", err)
	}
	snapshot, err := readManagedArtifactSnapshot(target)
	if err != nil {
		return false, "", fmt.Errorf("read %s: %w", display, err)
	}
	managed := snapshot.exists && managedPlatformArtifact(KindGitPreCommit, snapshot.body)
	if filepath.Clean(target) == filepath.Join(root, filepath.FromSlash(GitPreCommitPath)) {
		if snapshot.exists && !managed {
			return false, display, nil
		}
		return true, "", nil
	}
	owned, err := gitHookTargetIsRepositoryOwned(root, target)
	if err != nil {
		return false, "", fmt.Errorf("resolve the Git hooks of the repository: %w", err)
	}
	if managed || owned && !snapshot.exists && !insideRoot(root, target) {
		// A linked worktree shares the hooks of its repository.
		return false, "", nil
	}
	return false, path.Dir(filepath.ToSlash(display)), nil
}

func insideRoot(root, target string) bool {
	relative, err := filepath.Rel(root, target)
	return err == nil && filepath.IsLocal(relative)
}
