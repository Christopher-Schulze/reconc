package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
)

// MergedArtifact returns the settings file that Install would write over
// existing. It reports false for a kind without a shared settings file and for
// content that Install would refuse or whose edited Reconc entries it would
// drop. It runs the installer itself in a private directory, so the preview
// cannot differ from the installation.
func MergedArtifact(kind string, existing []byte) (content string, merged bool, err error) {
	content, refusal, err := mergeArtifact(kind, existing)
	return content, err == nil && refusal == nil, err
}

// MergeProblem says why Install would not add its entries to a settings file, or "".
func MergeProblem(kind string, existing []byte) string {
	var document any
	err := decodeHostJSON(existing, &document)
	var syntax *json.SyntaxError
	switch {
	case bytes.HasPrefix(existing, []byte("\xef\xbb\xbf")):
		return "starts with a byte order mark, which JSON does not allow; save it as UTF-8 without one"
	case errors.As(err, &syntax):
		line := 1 + bytes.Count(existing[:min(int(syntax.Offset), len(existing))], []byte("\n"))
		return fmt.Sprintf("is no valid JSON, which allows neither comments nor a comma before a closing bracket (line %d: %v)", line, err)
	case err != nil:
		return "is no valid JSON: " + err.Error()
	}
	if _, object := document.(map[string]any); !object {
		return "holds no JSON object"
	}
	_, refusal, err := mergeArtifact(kind, existing)
	if err != nil || refusal == nil || errors.Is(refusal, errNotMergeable) {
		return ""
	}
	// The installer ran in a private directory and names it.
	_, values, found := strings.Cut(refusal.Error(), incompatibleHookValues)
	if !found {
		return "cannot take the Reconc entries: " + refusal.Error()
	}
	values, _, _ = strings.Cut(values, "; pass --force")
	return "holds hooks in a form that the host does not read: " + values
}

const incompatibleHookValues = " has incompatible hook values: "

var errNotMergeable = errors.New("the host has no shared settings file")

// mergeArtifact returns the merged settings, or the reason why Install would refuse.
func mergeArtifact(kind string, existing []byte) (content string, refusal, err error) {
	definition, ok := lookupPlatformDefinition(kind)
	if !ok {
		return "", nil, fmt.Errorf("unknown hook kind %q", kind)
	}
	switch definition.InstallMode {
	case InstallNestedJSON, InstallNestedEventsJSON, InstallFlatJSON, InstallOwnedJSON:
	default:
		return "", errNotMergeable, nil
	}
	directory, err := os.MkdirTemp("", "reconc-hook-merge-")
	if err != nil {
		return "", nil, fmt.Errorf("create hook merge directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(directory); removeErr != nil && err == nil {
			content, refusal, err = "", nil, fmt.Errorf("remove hook merge directory: %w", removeErr)
		}
	}()
	target := filepath.Join(directory, filepath.FromSlash(definition.TargetPath))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", nil, fmt.Errorf("create hook merge target: %w", err)
	}
	if err := os.WriteFile(target, existing, 0o600); err != nil {
		return "", nil, fmt.Errorf("write hook merge target: %w", err)
	}
	report, installErr := installPlatform(definition, directory, false)
	if installErr != nil {
		return "", installErr, nil
	}
	if len(report.DroppedUserEdits) != 0 {
		return "", errors.New("somebody changed the Reconc entries in it"), nil
	}
	body, err := boundedio.ReadRegularFile(target, maxManagedArtifactBytes)
	if err != nil {
		return "", nil, fmt.Errorf("read merged hook settings: %w", err)
	}
	return string(body), nil, nil
}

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
