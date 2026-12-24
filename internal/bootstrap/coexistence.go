package bootstrap

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/repositoryignore"
)

const maxHookSettingsBytes = 4 << 20

// withoutForeignGitHook leaves the Git pre-commit hook of another tool alone. An
// explicit request for the hook is refused before anything is written.
func withoutForeignGitHook(report *InitReport, kinds []string, explicit bool) ([]string, error) {
	if !containsString(kinds, hooks.KindGitPreCommit) {
		return kinds, nil
	}
	installable, other, err := hooks.GitPreCommitTarget(report.RepoRoot)
	if err != nil {
		return nil, err
	}
	if installable {
		return kinds, nil
	}
	if explicit && other != "" {
		return nil, fmt.Errorf("%s Then rerun without --hook %s", foreignGitHookAdvice(other), hooks.KindGitPreCommit)
	}
	switch {
	case other != "":
		report.Notes = append(report.Notes, foreignGitHookAdvice(other))
	case belongsToMainCheckout(report.RepoRoot, hooks.GitPreCommitPath):
		report.Notes = append(report.Notes, "Git hooks: this linked worktree uses those of its repository. `reconc hook install git-pre-commit .` adds the commit check there for every worktree.")
	}
	return slices.DeleteFunc(slices.Clone(kinds), func(kind string) bool { return kind == hooks.KindGitPreCommit }), nil
}

func foreignGitHookAdvice(other string) string {
	if other == ".husky/_" {
		// Husky writes that directory again on every install.
		return "Git hooks: Husky runs them; add `reconc ci . --staged` to .husky/pre-commit to check commits too."
	}
	return "Git hooks: " + other + " belongs to another tool and is unchanged; add `reconc ci . --staged` there to check commits too."
}

// linkedDocuments returns the managed documents that are symlinks. Their
// target may serve other tools, so init leaves them alone.
func linkedDocuments(report *InitReport, profile Profile) ([]string, error) {
	linked := []string{}
	for _, document := range []struct {
		path     string
		selected bool
	}{{"AGENTS.md", profile.AgentDoc}, {repositoryignore.RelativePath, profile.Ignores}} {
		if !document.selected {
			continue
		}
		info, err := os.Lstat(filepath.Join(report.RepoRoot, document.path))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", document.path, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if document.path == "AGENTS.md" && !ingest.EntryDocumentAlias(report.RepoRoot, document.path) {
				return nil, fmt.Errorf("AGENTS.md is a symlink to a file Reconc does not read; link it to CLAUDE.md or make it a regular file, then rerun `reconc init .`")
			}
			linked = append(linked, document.path)
		}
	}
	if len(linked) > 0 {
		report.Notes = append(report.Notes, "Unchanged because they are symlinks: "+strings.Join(linked, ", ")+".")
	}
	return linked, nil
}

// sharedHookSettings returns the kinds whose settings file holds more than the
// generated hooks and can take them without losing anything.
func sharedHookSettings(root string, kinds []string) ([]string, error) {
	shared := []string{}
	for _, kind := range kinds {
		artifact, err := hooks.Generate(kind)
		if err != nil {
			return nil, err
		}
		content, merged, err := mergedHookSettings(root, kind, artifact.TargetPath)
		if err != nil {
			return nil, err
		}
		if merged && content != artifact.Content {
			shared = append(shared, kind)
		}
	}
	return shared, nil
}

func mergedHookSettings(root, kind, relative string) (string, bool, error) {
	target := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Lstat(target)
	if os.IsNotExist(err) || err == nil && !info.Mode().IsRegular() {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("inspect %s: %w", relative, err)
	}
	existing, err := boundedio.ReadRegularFile(target, maxHookSettingsBytes)
	if err != nil {
		return "", false, fmt.Errorf("read %s: %w", relative, err)
	}
	return hooks.MergedArtifact(kind, existing)
}

// onlyAdditions reports whether every conflict of the plan keeps all existing
// content: one appended managed block, or hook entries merged into settings.
func onlyAdditions(plan *Plan) (bool, error) {
	for _, action := range plan.Actions {
		if action.State != ActionConflict {
			continue
		}
		if action.ExistingKind != "file" {
			return false, nil
		}
		if mergesHookSettings(plan.Selection, action.Component) {
			continue
		}
		start, end := managedMarkersForAction(action)
		if start == "" {
			return false, nil
		}
		current, err := boundedio.ReadRegularFile(filepath.Join(plan.RepoRoot, filepath.FromSlash(action.Path)), maxManagedBootstrapTextBytes)
		if err != nil {
			return false, fmt.Errorf("inspect managed document %s: %w", action.Path, err)
		}
		if strings.Contains(string(current), start) || strings.Contains(string(current), end) {
			return false, nil
		}
	}
	return true, nil
}

func mergesHookSettings(selection Selection, component string) bool {
	kind, isHook := strings.CutPrefix(component, "hook:")
	return isHook && containsString(selection.MergeHooks, kind)
}

// bootstrapArtifacts are the desired artifacts of a bootstrap plan. Repository
// sync has fixed modes in its published format and does not use them.
func bootstrapArtifacts(root string, selection Selection, productVersion string) ([]desiredArtifact, error) {
	artifacts, err := buildDesiredArtifacts(root, selection, productVersion)
	if err != nil {
		return nil, err
	}
	if err := keepOwnerModes(root, selection, artifacts); err != nil {
		return nil, err
	}
	return artifacts, nil
}

// keepOwnerModes plans a file that holds user content with the mode it has. A
// umask of 002 or a private settings file is no drift. A file that everyone can
// write keeps the planned mode and stays a conflict.
func keepOwnerModes(root string, selection Selection, artifacts []desiredArtifact) error {
	for index := range artifacts {
		artifact := &artifacts[index]
		start, _ := managedMarkersForComponent(artifact.component, artifact.path)
		if start == "" && !mergesHookSettings(selection, artifact.component) {
			continue
		}
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(artifact.path)))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect %s: %w", artifact.path, err)
		}
		if mode := uint32(info.Mode().Perm()); info.Mode().IsRegular() && keepsOwnerMode(mode) {
			artifact.mode = mode
		}
	}
	return nil
}

func keepsOwnerMode(mode uint32) bool {
	return mode <= 0o777 && mode&0o600 == 0o600 && mode&0o002 == 0
}
