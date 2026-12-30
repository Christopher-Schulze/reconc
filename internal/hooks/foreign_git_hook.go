package hooks

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/boundedio"
)

// formerHookSuffix marks the copy of a foreign Git hook that --force replaced. Git runs no
// file of that name, and it tracks no hook, so the copy is the only one.
const formerHookSuffix = ".before-reconc"

// keepFormerHook copies a foreign hook beside the target before it is replaced.
func keepFormerHook(target string, snapshot managedArtifactSnapshot) error {
	if _, err := os.Lstat(target + formerHookSuffix); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(fmt.Errorf("%s keeps an earlier hook; move it away first", target+formerHookSuffix), err)
	}
	if _, err := atomicfile.WriteNew(target+formerHookSuffix, snapshot.body, snapshot.info.Mode().Perm()); err != nil {
		return fmt.Errorf("keep the former hook: %w", err)
	}
	return nil
}

// restoreFormerHook puts the copy back once the hook of Reconc is gone.
func restoreFormerHook(root string) (bool, error) {
	target, _, err := activeGitPreCommitPath(root)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	err = os.Rename(target+formerHookSuffix, target)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("restore the former hook: %w", err)
	}
	return true, nil
}

// GitPreCommitInstalled reports whether Git runs the hook of Reconc in this checkout.
func GitPreCommitInstalled(root string) bool {
	status, err := InspectPlatform(root, KindGitPreCommit)
	return err == nil && status.State == StateConfigured
}

// foreignGitHookDetail describes a Git hook that another tool or the user wrote. It is no
// fault, and it checks commits too if one of its files calls Reconc.
func foreignGitHookDetail(root, display string) string {
	if file := ForeignGitHookCaller(root, display); file != "" {
		return "another tool runs the Git hooks and calls `reconc ci` in " + file
	}
	return display + " belongs to another tool; `reconc init` names the line that checks commits there"
}

// ForeignGitHookCaller returns the file through which the Git hook of another tool runs
// `reconc ci`, or "".
func ForeignGitHookCaller(root, display string) string {
	files := []string{display, ".husky/pre-commit", ".pre-commit-config.yaml"}
	for _, name := range []string{"lefthook", ".lefthook", ".config/lefthook"} {
		for _, extension := range []string{".yml", ".yaml", ".toml", ".json"} {
			files = append(files, name+extension)
		}
	}
	for _, file := range files {
		path := file
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, filepath.FromSlash(path))
		}
		if body, err := boundedio.ReadRegularFile(path, maxManagedArtifactBytes); err == nil && bytes.Contains(body, []byte("reconc ci")) {
			return file
		}
	}
	return ""
}
