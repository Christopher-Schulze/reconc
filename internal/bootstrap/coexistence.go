package bootstrap

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"gopkg.in/yaml.v3"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/presets"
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
		return nil, fmt.Errorf("%s Then rerun without --hook %s", foreignGitHookAdvice(report.RepoRoot, other), hooks.KindGitPreCommit)
	}
	switch {
	case other != "" && hooks.ForeignGitHookCaller(report.RepoRoot, other) != "":
		// The user followed the advice.
	case other != "":
		report.Notes = append(report.Notes, foreignGitHookAdvice(report.RepoRoot, other))
	case hooks.GitPreCommitInstalled(report.RepoRoot):
		// The main checkout has it already, and it checks every worktree.
	case belongsToMainCheckout(report.RepoRoot, hooks.GitPreCommitPath):
		report.Notes = append(report.Notes, "Git hooks: this linked worktree uses those of its repository. `reconc hook install git-pre-commit .` adds the commit check there for every worktree.")
	}
	return slices.DeleteFunc(slices.Clone(kinds), func(kind string) bool { return kind == hooks.KindGitPreCommit }), nil
}

// withoutUserSettings leaves out the hosts whose settings in this repository are the
// user's own ones, as in a dotfiles repository.
func withoutUserSettings(report *InitReport, kinds []string) []string {
	return slices.DeleteFunc(slices.Clone(kinds), func(kind string) bool {
		settings := hooks.UserSettings(kind, report.RepoRoot)
		if settings != "" {
			report.Notes = append(report.Notes, fmt.Sprintf("Not connected: %s. %s is part of your own settings, which count in every project, and its hook would only work here.", kind, settings))
		}
		return settings != ""
	})
}

// testsBeforeFirstCommit returns the test command that the commit hook will ask for,
// because a file of the setup itself counts as a source.
func testsBeforeFirstCommit(plan *Plan) string {
	if !containsString(plan.Selection.Hooks, hooks.KindGitPreCommit) {
		return ""
	}
	for _, rule := range plan.Selection.TestRules {
		for _, action := range plan.Actions {
			if action.State == ActionCreate && slices.ContainsFunc(rule.WhenPaths, func(pattern string) bool {
				matched, err := doublestar.Match(pattern, action.Path)
				return err == nil && matched
			}) {
				return rule.Commands[0]
			}
		}
	}
	return ""
}

// foreignGitHookAdvice names the file of the user that keeps the added command.
// Husky, Lefthook and pre-commit write their Git hooks again on every install.
// The command does nothing for somebody who does not have Reconc.
func foreignGitHookAdvice(root, other string) string {
	const check = "if command -v reconc >/dev/null; then reconc ci . --staged || exit 1; fi"
	if other == ".husky/_" {
		return "Git hooks: Husky runs them; add `" + check + "` to .husky/pre-commit to check commits too."
	}
	tools := []struct{ file, name, entry string }{
		{".pre-commit-config.yaml", "pre-commit", "a hook of a `repo: local` with `entry: sh -c '" + check + "'`, `language: system`, `always_run: true` and `pass_filenames: false`"},
	}
	for _, name := range []string{"lefthook", ".lefthook", ".config/lefthook"} {
		for _, extension := range []string{".yml", ".yaml", ".toml", ".json"} {
			tools = append(tools, struct{ file, name, entry string }{name + extension, "Lefthook", "a pre-commit command with `run: " + check + "`"})
		}
	}
	for _, tool := range tools {
		if info, err := os.Lstat(filepath.Join(root, tool.file)); err == nil && info.Mode().IsRegular() {
			return "Git hooks: " + tool.name + " runs them; add " + tool.entry + " to " + tool.file + " to check commits too."
		}
	}
	return "Git hooks: " + other + " belongs to another tool and is unchanged; add `" + check + "` there to check commits too."
}

const maxTrackedOutputBytes = 4 << 20

// committedOutputNote warns that the default pack protects files which Git tracks. Most
// such files are written by a build, and then every build looks like a forbidden edit.
func committedOutputNote(root string, packs []string) (string, error) {
	const pack = "default"
	if !slices.Contains(packs, pack) {
		return "", nil
	}
	source, err := presets.Load(pack)
	if err != nil {
		return "", err
	}
	var document struct {
		Rules []struct {
			Paths []string `yaml:"paths"`
		} `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(source), &document); err != nil {
		return "", fmt.Errorf("read pack %s: %w", pack, err)
	}
	arguments := []string{"ls-files", "-z", "--"}
	for _, rule := range document.Rules {
		for _, pattern := range rule.Paths {
			arguments = append(arguments, ":(glob)"+pattern)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), syncGitCommandTimeout)
	defer cancel()
	output, err := boundedexec.Output(gitexec.CommandContext(ctx, root, nil, arguments...), maxTrackedOutputBytes)
	if err != nil {
		// Nothing is tracked outside of Git.
		return "", nil
	}
	tracked := strings.Split(strings.TrimSuffix(string(output), "\x00"), "\x00")
	if tracked[0] == "" {
		return "", nil
	}
	return fmt.Sprintf("Git tracks %s, which the pack %s protects from edits (files: %d). If your build writes it, delete %s from extends in .reconc.yml, then run `reconc refresh .`.",
		tracked[0], pack, len(tracked), pack), nil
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
				return nil, fmt.Errorf("AGENTS.md is a symlink to a file Reconc does not read; link it to CLAUDE.md or make it a regular file, then rerun `reconc init`")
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
		existing, _, merged, err := mergedHookSettings(root, kind, artifact.TargetPath)
		if err != nil {
			return nil, err
		}
		if !merged {
			continue
		}
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(artifact.TargetPath)))
		if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", artifact.TargetPath, err)
		}
		if existing != artifact.Content || !modeSatisfies(info.Mode(), modeFor(artifact.Executable)) {
			shared = append(shared, kind)
		}
	}
	return shared, nil
}

// mergedHookSettings returns the settings file and the same file with the
// Reconc entries of this build.
func mergedHookSettings(root, kind, relative string) (string, string, bool, error) {
	target := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Lstat(target)
	if os.IsNotExist(err) || err == nil && !info.Mode().IsRegular() {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("inspect %s: %w", relative, err)
	}
	existing, err := boundedio.ReadRegularFile(target, maxHookSettingsBytes)
	if err != nil {
		return "", "", false, fmt.Errorf("read %s: %w", relative, err)
	}
	content, merged, err := hooks.MergedArtifact(kind, existing)
	return string(existing), content, merged, err
}

// syncSelection is the recorded selection with the hook kinds whose settings
// file holds user content today: it was shared from the start, or somebody added
// a setting to the file that Reconc created. Sync renews only the Reconc
// entries of such a file.
func syncSelection(root string, receipt *RepositoryReceipt, productVersion string) (Selection, error) {
	selection, err := selectionFromRepositoryReceipt(receipt, productVersion)
	if err != nil {
		return Selection{}, err
	}
	recorded := map[string]string{}
	for _, file := range receipt.ManagedFiles {
		recorded[file.Path] = file.SHA256
		selection.ownsWrapper = selection.ownsWrapper || file.Component == "hook-wrapper"
	}
	for _, kind := range selection.Hooks {
		platform, ok := hooks.PlatformForKind(kind)
		if !ok || belongsToMainCheckout(root, platform.TargetPath) {
			continue
		}
		existing, _, merged, err := mergedHookSettings(root, kind, platform.TargetPath)
		if err != nil {
			return Selection{}, err
		}
		if !merged || recorded[platform.TargetPath] == contentIdentity("hook:"+kind, []byte(existing)) || !strings.Contains(existing, hooks.WrapperPath) {
			// Without any entry the user took the hook out; a sync never brings
			// it back.
			continue
		}
		selection.MergeHooks = append(selection.MergeHooks, kind)
	}
	return selection, nil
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

const maxGitAnswerBytes = 64 << 10

func ignoredArtifactsNote(plan *Plan) string {
	paths := make([]string, 0, len(plan.Actions))
	for _, action := range plan.Actions {
		paths = append(paths, action.Path)
	}
	return IgnoredFilesNote(plan.RepoRoot, paths...)
}

// IgnoredFilesNote names installed files that belong into a commit but are
// ignored by Git, so that another clone would silently lack them.
func IgnoredFilesNote(repoRoot string, paths ...string) string {
	arguments := []string{"check-ignore", "--"}
	for _, path := range paths {
		if path != "" && !strings.HasPrefix(path, ".git/") && path != hooks.WrapperTargetPath {
			arguments = append(arguments, path)
		}
	}
	if len(arguments) == 2 {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), syncGitCommandTimeout)
	defer cancel()
	// Exit 1 means that nothing is ignored; outside Git the question is moot.
	output, err := boundedexec.Output(gitexec.CommandContext(ctx, repoRoot, nil, arguments...), maxGitAnswerBytes)
	if err != nil || len(output) == 0 {
		return ""
	}
	return "Git ignores " + strings.Join(strings.Fields(string(output)), ", ") + ": other clones do not get it. Commit it with `git add -f` if your team shall use the same setup."
}
