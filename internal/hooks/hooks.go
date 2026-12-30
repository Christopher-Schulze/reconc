// Package hooks generates, installs, and inspects platform-specific hook
// artifacts that wire reconc into git and supported agent runtimes.
//
// Generators are pure functions (return a string + metadata).
// Installers are the only entry points that touch the filesystem and
// they refuse to clobber existing hooks unless Force=true.
//
// Generated commands use reconc-specific paths and command names.
package hooks

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/atomicfile"
	rerrors "reconc.dev/reconc/internal/errors"
)

// Hook artifact paths.
const (
	GitPreCommitPath          = ".git/hooks/pre-commit"
	GitPreCommitScaffoldPath  = ".githooks/pre-commit"
	ClaudeCodeSettingsPath    = ".claude/settings.json"
	CodexHooksPath            = ".codex/hooks.json"
	GitHubCopilotHooksPath    = ".github/hooks/reconc.json"
	CursorHooksPath           = ".cursor/hooks.json"
	OpenCodePluginPath        = ".opencode/plugins/reconc.js"
	DevinHooksPath            = ".devin/hooks.v1.json"
	AntigravityHooksPath      = ".agents/hooks.json"
	KiloPluginPath            = ".kilo/plugin/reconc.js"
	GrokHooksPath             = ".grok/hooks/reconc.json"
	OMPExtensionPath          = ".omp/extensions/reconc.ts"
	DSHExtensionPath          = ".dsh/reconc.mjs"
	DSHPatchPath              = ".dsh/reconc.patch.yml"
	PiExtensionPath           = ".pi/extensions/reconc.ts"
	ZCodeConfigPath           = ".zcode/config.json"
	KimiCodeConfigDisplayPath = "~/.kimi-code/config.toml"
)

// Supported hook kinds.
const (
	KindGitPreCommit  = "git-pre-commit"
	KindClaudeCode    = "claude-code"
	KindCodex         = "codex"
	KindGitHubCopilot = "github-copilot"
	KindCursor        = "cursor"
	KindOpenCode      = "opencode"
	KindDevinCLI      = "devin-cli"
	KindAntigravity   = "antigravity"
	KindKilo          = "kilo"
	KindGrok          = "grok"
	KindOMP           = "omp"
	KindDSH           = "dsh"
	KindPi            = "pi"
	KindZCode         = "zcode"
	KindKimiCode      = "kimi-code"
)

// SupportedKinds returns every kind reconc hook generate can produce.
func SupportedKinds() []string {
	return platformKinds(false)
}

// InstallableKinds returns the kinds that reconc hook install can write
// directly. JSON configs are merged non-destructively; an unchanged managed
// git hook is reused without another filesystem write.
func InstallableKinds() []string {
	return platformKinds(false)
}

// Artifact is one generated hook script + enough context to render it.
type Artifact struct {
	Kind       string `json:"kind"`
	TargetPath string `json:"target_path"`
	Executable bool   `json:"executable"`
	Content    string `json:"content"`
}

// InstallReport is the deterministic outcome of an install call.
type InstallReport struct {
	Kind       string `json:"kind"`
	RepoRoot   string `json:"repo_root"`
	TargetPath string `json:"target_path"`
	Action     string `json:"action"` // "created" | "updated" | "unchanged"
	Executable bool   `json:"executable"`
	NextAction string `json:"next_action"`
	// DroppedUserEdits lists any hooks-entry strings classified as
	// user-modified reconc entries that were replaced during a JSON
	// merge install. Callers typically surface these as stderr
	// warnings so users know their edits were overwritten.
	DroppedUserEdits []string `json:"dropped_user_edits,omitempty"`
	// BackupPath is set when --force replaced a malformed existing
	// config; the original bytes are preserved at this absolute path
	// instead of being discarded.
	BackupPath string `json:"backup_path,omitempty"`
	// WrapperAction reports whether a wrapper-dependent platform created,
	// updated, or reused the shared repository-local launcher.
	WrapperPath   string `json:"wrapper_path,omitempty"`
	WrapperAction string `json:"wrapper_action,omitempty"`
	// WrapperTargetPath and WrapperTargetAction report publication of the
	// optional direct-target receipt used by the shared wrapper.
	WrapperTargetPath   string `json:"wrapper_target_path,omitempty"`
	WrapperTargetAction string `json:"wrapper_target_action,omitempty"`
	// ActivationPath and ActivationAction report explicit host-discovery
	// configuration managed alongside the hook artifact.
	ActivationPath   string `json:"activation_path,omitempty"`
	ActivationAction string `json:"activation_action,omitempty"`
	// Partial is true when a reported install artifact is ready but a later
	// wrapper-setup, platform-target, or activation step failed.
	Partial bool `json:"partial,omitempty"`
}

// ScaffoldSyncReport is the deterministic result of syncing generated
// hook artifacts into a repo-root scaffold folder. Unlike Install,
// this writes only source-controlled scaffold artifacts and never
// touches a live .git/hooks directory.
type ScaffoldSyncReport struct {
	ScaffoldRoot string                   `json:"scaffold_root"`
	Artifacts    []ScaffoldArtifactReport `json:"artifacts"`
}

// ScaffoldArtifactReport describes one generated scaffold artifact.
type ScaffoldArtifactReport struct {
	Kind       string `json:"kind"`
	TargetPath string `json:"target_path"`
	Action     string `json:"action"` // "created" | "updated" | "unchanged"
	Executable bool   `json:"executable"`
}

// Generate dispatches through the platform registry.
func Generate(kind string) (*Artifact, error) {
	definition, ok := lookupPlatformDefinition(kind)
	if !ok {
		return nil, &rerrors.PolicySourceError{
			Message: fmt.Sprintf("unknown hook kind: %q (supported: %v)", kind, SupportedKinds()),
		}
	}
	if err := validatePlatform(definition.Platform); err != nil {
		return nil, err
	}
	switch definition.generator {
	case generatorGitPreCommit:
		return generateGitPreCommit(), nil
	case generatorClaudeCode:
		return generateClaudeCode()
	case generatorCodex:
		return generateCodex()
	case generatorGitHubCopilot:
		return generateGitHubCopilot()
	case generatorCursor:
		return generateCursor()
	case generatorOpenCode:
		return generateOpenCodeThin()
	case generatorDevinCLI:
		return generateDevinCLI()
	case generatorAntigravity:
		return generateAntigravity()
	case generatorKilo:
		return generateKilo()
	case generatorGrok:
		return generateGrok()
	case generatorOMP:
		return generateOMP()
	case generatorDSH:
		return generateDSH()
	case generatorPi:
		return generatePi()
	case generatorZCode:
		return generateZCode()
	case generatorKimiCode:
		return generateKimiCode()
	}
	return nil, &rerrors.PolicySourceError{Message: fmt.Sprintf("hook kind %q has no generator", kind)}
}

// Install writes an installable hook into the repo. Refuses to
// overwrite an existing hook unless force is true.
//
// Supported kinds are installable:
//   - git-pre-commit: creates .git/hooks/pre-commit, reuses an identical
//     managed hook, and refuses to clobber different content unless --force
//   - claude-code: merges reconc hook entries into .claude/settings.json
//     non-destructively. Idempotent: reconc-owned hook entries are
//     identified by their repo-local wrapper/runtime signature and replaced
//     wholesale on each install; non-reconc keys are preserved.
//   - codex: same merge strategy for .codex/hooks.json.
//   - cursor: same merge strategy for .cursor/hooks.json.
//   - opencode: writes .opencode/plugins/reconc.js as a project-local
//     plugin, refusing to clobber non-reconc plugin content unless
//     --force is set.
//   - JSON platforms merge reconc-owned entries without replacing unrelated
//     hooks; plugin platforms replace only reconc-managed plugin files.
func Install(kind, repoRoot string, force bool) (*InstallReport, error) {
	return installWithWrapper(kind, repoRoot, force, ensureWrapper)
}

type wrapperInstallOutcome struct {
	wrapperAction string
	targetAction  string
}

type ensureWrapperFunc func(string, bool) (wrapperInstallOutcome, error)

func installWithWrapper(kind, repoRoot string, force bool, ensure ensureWrapperFunc) (*InstallReport, error) {
	definition, ok := lookupPlatformDefinition(kind)
	if !ok {
		return nil, &rerrors.PolicySourceError{
			Message: fmt.Sprintf("unknown installable hook kind: %q (installable: %v)", kind, InstallableKinds()),
		}
	}
	if definition.Kind == KindKimiCode {
		return installKimiCode(force)
	}
	root, err := existingRepoRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	if settings := UserSettings(kind, root); settings != "" {
		return nil, fmt.Errorf("%s reads %s for every project, because it is part of your own settings, and this hook would only work here; run the command in the repository of a project",
			definition.DisplayName, filepath.Join(root, filepath.FromSlash(settings)))
	}
	var activationPlan *codexActivationPlan
	var dshPatchSnapshot managedArtifactSnapshot
	if definition.Kind == KindCodex {
		activationPlan, err = planCodexActivation(root, force)
		if err != nil {
			return nil, err
		}
	}
	if definition.Kind == KindDSH {
		dshPatchSnapshot, err = preflightDSHPatch(root)
		if err != nil {
			return nil, err
		}
	}
	wrapperOutcome := wrapperInstallOutcome{}
	if definition.Activation.RequiresWrapper {
		wrapperOutcome, err = ensure(root, force)
		if err != nil {
			if wrapperOutcome.wrapperAction != "" || wrapperOutcome.targetAction != "" {
				return &InstallReport{
					Kind: kind, RepoRoot: root, TargetPath: definition.TargetPath, Action: "not-installed",
					WrapperPath: WrapperPath, WrapperAction: wrapperOutcome.wrapperAction,
					WrapperTargetPath: wrapperTargetReportPath(wrapperOutcome.targetAction), WrapperTargetAction: wrapperOutcome.targetAction,
					Partial:    true,
					NextAction: "Resolve the wrapper setup error, then rerun `reconc hook install " + kind + " " + root + "`.",
				}, err
			}
			return nil, err
		}
	}
	report, installErr := installPlatform(definition, root, force)
	if installErr != nil {
		if definition.Activation.RequiresWrapper {
			return &InstallReport{
				Kind: kind, RepoRoot: root, TargetPath: definition.TargetPath, Action: "not-installed",
				WrapperPath: WrapperPath, WrapperAction: wrapperOutcome.wrapperAction,
				WrapperTargetPath: wrapperTargetReportPath(wrapperOutcome.targetAction), WrapperTargetAction: wrapperOutcome.targetAction,
				Partial:    true,
				NextAction: "Resolve the target error, then rerun `reconc hook install " + kind + " " + root + "`.",
			}, installErr
		}
		return nil, installErr
	}
	if definition.Activation.RequiresWrapper {
		report.WrapperPath = WrapperPath
		report.WrapperAction = wrapperOutcome.wrapperAction
		report.WrapperTargetPath = wrapperTargetReportPath(wrapperOutcome.targetAction)
		report.WrapperTargetAction = wrapperOutcome.targetAction
	}
	if activationPlan != nil {
		report.ActivationPath = codexActivationPath
		report.ActivationAction, err = applyCodexActivation(activationPlan)
		if err != nil {
			report.Partial = true
			report.NextAction = "Resolve the activation error, then rerun `reconc hook install " + kind + " " + root + "`."
			return report, err
		}
	}
	if definition.Kind == KindDSH {
		report.ActivationPath = DSHPatchPath
		report.ActivationAction, err = installDSHPatch(root, dshPatchSnapshot)
		if err != nil {
			report.Partial = true
			report.NextAction = "Resolve the DSH patch error, then rerun `reconc hook install dsh " + root + "`."
			return report, err
		}
	}
	return report, nil
}

func wrapperTargetReportPath(action string) string {
	if action == "" {
		return ""
	}
	return WrapperTargetPath
}

func installPlatform(definition platformDefinition, repoRoot string, force bool) (*InstallReport, error) {
	switch definition.InstallMode {
	case InstallExecutable:
		return installGitPreCommit(repoRoot, force)
	case InstallNestedJSON:
		return installJSONHooks(definition.Kind, definition.TargetPath, repoRoot, force)
	case InstallNestedEventsJSON:
		return installJSONHooks(definition.Kind, definition.TargetPath, repoRoot, force)
	case InstallFlatJSON:
		return installDevinCLI(repoRoot, force)
	case InstallOwnedJSON:
		return installAntigravity(repoRoot, force)
	case InstallPlugin:
		switch definition.Kind {
		case KindOpenCode:
			return installOpenCode(repoRoot, force)
		case KindOMP:
			return installOMP(repoRoot, force)
		case KindDSH:
			return installDSH(repoRoot, force)
		case KindPi:
			return installPi(repoRoot, force)
		}
		return installKilo(repoRoot, force)
	case InstallManagedJSON:
		switch definition.Kind {
		case KindGitHubCopilot:
			return installGitHubCopilot(repoRoot, force)
		case KindGrok:
			return installGrok(repoRoot, force)
		}
	}
	return nil, &rerrors.PolicySourceError{Message: fmt.Sprintf("hook kind %q has no installer", definition.Kind)}
}

func ensureWrapper(root string, force bool) (wrapperInstallOutcome, error) {
	return ensureWrapperWithTarget(root, force, ensureWrapperTarget)
}

type ensureWrapperTargetFunc func(string, bool) (string, error)

func ensureWrapperWithTarget(root string, force bool, ensureTarget ensureWrapperTargetFunc) (wrapperInstallOutcome, error) {
	artifact := GenerateWrapper()
	target := filepath.Join(root, filepath.FromSlash(artifact.TargetPath))
	if err := requireManagedTargetWithin(root, target); err != nil {
		return wrapperInstallOutcome{}, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return wrapperInstallOutcome{}, &rerrors.PolicySourceError{Message: "create wrapper parent directory", Cause: err}
	}
	snapshot, err := readManagedArtifactSnapshot(target)
	if err != nil {
		return wrapperInstallOutcome{}, &rerrors.PolicySourceError{Message: "read " + WrapperPath, Cause: err}
	}
	if snapshot.exists {
		managed := wrapperManagedArtifact(snapshot.body)
		if string(snapshot.body) != artifact.Content && !managed && !force {
			return wrapperInstallOutcome{}, &rerrors.PolicySourceError{Message: WrapperPath + " exists and is not reconc-managed; pass --force to overwrite"}
		}
	}
	action, err := writeGeneratedArtifact(target, artifact.Content, true, snapshot)
	outcome := wrapperInstallOutcome{wrapperAction: action}
	if err != nil {
		return outcome, err
	}
	attributes := GenerateWrapperAttributes()
	attributesPath := filepath.Join(root, filepath.FromSlash(attributes.TargetPath))
	if _, err := os.Lstat(attributesPath); errors.Is(err, os.ErrNotExist) {
		if _, err := atomicfile.WriteNew(attributesPath, []byte(attributes.Content), 0o644); err != nil {
			return outcome, &rerrors.PolicySourceError{Message: "write " + attributes.TargetPath, Cause: err}
		}
	}
	targetAction, err := ensureTarget(root, force)
	outcome.targetAction = targetAction
	if err != nil {
		return outcome, err
	}
	return outcome, nil
}

// ScaffoldKinds returns every generated hook artifact that belongs in
// repo-root-scaffold. Git pre-commit is mapped to .githooks/pre-commit
// because .git/hooks is clone-local and cannot be source-controlled.
func ScaffoldKinds() []string {
	return BootstrapKinds()
}

// GenerateScaffoldArtifact returns the generated artifact at its
// source-controlled scaffold path.
func GenerateScaffoldArtifact(kind string) (*Artifact, error) {
	artifact, err := Generate(kind)
	if err != nil {
		return nil, err
	}
	if kind == KindGitPreCommit {
		copy := *artifact
		copy.TargetPath = GitPreCommitScaffoldPath
		return &copy, nil
	}
	return artifact, nil
}

// SyncRepoRootScaffold writes all generated hook artifacts into a
// repo-root-scaffold directory. It is intentionally generator-driven:
// no root repo or source-specific harness is used as a source of truth.
func SyncRepoRootScaffold(scaffoldRoot string) (*ScaffoldSyncReport, error) {
	root, err := filepath.Abs(scaffoldRoot)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "resolve scaffold path", Cause: err}
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "scaffold path does not exist: " + root, Cause: err}
	}
	if !info.IsDir() {
		return nil, &rerrors.PolicySourceError{Message: "scaffold path is not a directory: " + root}
	}

	type plannedScaffoldArtifact struct {
		artifact *Artifact
		target   string
		snapshot managedArtifactSnapshot
	}
	planned := make([]plannedScaffoldArtifact, 0, len(ScaffoldKinds())+1)
	for _, kind := range ScaffoldKinds() {
		artifact, err := GenerateScaffoldArtifact(kind)
		if err != nil {
			return nil, err
		}
		target := filepath.Join(root, filepath.FromSlash(artifact.TargetPath))
		if err := requireManagedTargetWithin(root, target); err != nil {
			return nil, err
		}
		snapshot, err := readManagedArtifactSnapshot(target)
		if err != nil {
			return nil, &rerrors.PolicySourceError{Message: "read " + target, Cause: err}
		}
		planned = append(planned, plannedScaffoldArtifact{artifact: artifact, target: target, snapshot: snapshot})
		if kind == KindDSH {
			patch := GenerateDSHPatch()
			patchSnapshot, patchErr := preflightDSHPatch(root)
			if patchErr != nil {
				return nil, patchErr
			}
			planned = append(planned, plannedScaffoldArtifact{
				artifact: patch,
				target:   filepath.Join(root, filepath.FromSlash(patch.TargetPath)),
				snapshot: patchSnapshot,
			})
		}
	}
	report := &ScaffoldSyncReport{
		ScaffoldRoot: root,
		Artifacts:    make([]ScaffoldArtifactReport, 0, len(planned)),
	}
	for _, item := range planned {
		artifact := item.artifact
		target := item.target
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, &rerrors.PolicySourceError{Message: "create parent dir of " + target, Cause: err}
		}
		action, err := writeGeneratedArtifact(target, artifact.Content, artifact.Executable, item.snapshot)
		if err != nil {
			return nil, err
		}
		report.Artifacts = append(report.Artifacts, ScaffoldArtifactReport{
			Kind:       artifact.Kind,
			TargetPath: artifact.TargetPath,
			Action:     action,
			Executable: artifact.Executable,
		})
	}
	return report, nil
}

func installGitPreCommit(repoRoot string, force bool) (*InstallReport, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "resolve repo path", Cause: err}
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "repo path does not exist: " + root, Cause: err}
	}
	if !info.IsDir() {
		return nil, &rerrors.PolicySourceError{Message: "repo path is not a directory: " + root}
	}

	target, displayPath, err := activeGitPreCommitPath(root)
	if err != nil {
		return nil, &rerrors.PolicySourceError{
			Message: "cannot resolve the active Git hooks path; run `git init` before installing the pre-commit hook",
			Cause:   err,
		}
	}
	owned, err := gitHookTargetIsRepositoryOwned(root, target)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "validate active Git hooks path", Cause: err}
	}
	if !owned {
		return nil, &rerrors.PolicySourceError{Message: "active Git hooks path is outside the repository and its Git common directory: " + target + "; refusing to modify a shared hooks directory"}
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, &rerrors.PolicySourceError{Message: "create active Git hooks directory", Cause: err}
	}

	artifact := generateGitPreCommit()
	action, former := "created", ""
	snapshot, err := readManagedArtifactSnapshot(target)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "read " + displayPath, Cause: err}
	}
	if snapshot.exists {
		if snapshot.info.Size() > 1<<20 {
			return nil, &rerrors.PolicySourceError{Message: displayPath + " exceeds the 1 MiB managed-hook limit"}
		}
		managed := managedPlatformArtifact(KindGitPreCommit, snapshot.body)
		if !force && !managed && string(snapshot.body) != artifact.Content {
			return nil, &rerrors.PolicySourceError{
				Message: displayPath + " already contains a foreign hook; `reconc init` names the line that checks commits there, or pass --force to replace it and keep a copy",
			}
		}
		if !managed && string(snapshot.body) != artifact.Content {
			if err := keepFormerHook(target, snapshot); err != nil {
				return nil, &rerrors.PolicySourceError{Message: "replace " + displayPath, Cause: err}
			}
			former = displayPath + formerHookSuffix
		}
		action = "updated"
	}
	if writeAction, writeErr := writeGeneratedArtifact(target, artifact.Content, true, snapshot); writeErr != nil {
		return nil, writeErr
	} else if writeAction == "unchanged" {
		action = "unchanged"
	} else if action == "created" {
		action = writeAction
	}

	next := "Stage a change and run `git commit` to verify the hook fires; use `git commit --no-verify` to bypass it for a single commit."
	if former != "" {
		next = "Your former hook no longer runs. It is kept as " + former + ", and `reconc hook uninstall git-pre-commit` puts it back."
	}
	return &InstallReport{
		Kind:       KindGitPreCommit,
		RepoRoot:   root,
		TargetPath: displayPath,
		Action:     action,
		Executable: true,
		NextAction: next,
	}, nil
}

func writeGeneratedArtifact(target, content string, executable bool, snapshot managedArtifactSnapshot) (string, error) {
	var currentMode os.FileMode
	if snapshot.exists {
		currentMode = snapshot.info.Mode()
	}
	perm := managedArtifactPublicationMode(currentMode, snapshot.exists, executable)
	action, err := publishManagedArtifact(target, []byte(content), perm, snapshot)
	if err != nil {
		return action, &rerrors.PolicySourceError{Message: "write " + target, Cause: err}
	}
	return action, nil
}

// requireManagedTargetWithin prevents a repository-controlled symlinked
// parent (for example .claude -> ~/.claude) from redirecting an install or
// scaffold sync outside the caller-owned root.
func requireManagedTargetWithin(root, target string) error {
	owned, err := resolvedPathWithinDirectory(root, target)
	if err != nil {
		return &rerrors.PolicySourceError{Message: "validate managed artifact target " + target, Cause: err}
	}
	if !owned {
		return &rerrors.PolicySourceError{Message: "managed artifact target resolves outside its root: " + target}
	}
	return nil
}

// installJSONHooks merges reconc's hook entries into a nested JSON settings
// file. Preserves any non-reconc keys the user
// has set. Idempotent: reconc-owned entries (identified by a repo-local
// wrapper/runtime signature) are replaced on each run, so running
// `reconc hook install claude-code` twice produces identical output.
//
// Behaviour:
//   - Target missing       -> write the generated artefact verbatim.
//   - Target empty or "{}" -> treat as missing.
//   - Target has content   -> parse, merge, write.
//   - Non-reconc keys at any depth are preserved.
//   - Malformed JSON       -> error unless --force (then overwrite).
func installJSONHooks(kind, relPath, repoRoot string, force bool) (*InstallReport, error) {
	var mergeDiff MergeDiff
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "resolve repo path", Cause: err}
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, &rerrors.PolicySourceError{Message: "repo path is not a directory: " + root, Cause: err}
	}

	target := filepath.Join(root, relPath)
	if err := requireManagedTargetWithin(root, target); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, &rerrors.PolicySourceError{Message: "create parent dir of " + target, Cause: err}
	}

	artifact, err := Generate(kind)
	if err != nil {
		return nil, err
	}
	var reconcPart map[string]interface{}
	if err := decodeHostJSON([]byte(artifact.Content), &reconcPart); err != nil {
		return nil, &rerrors.PolicySourceError{Message: "internal: generated artifact is not valid JSON", Cause: err}
	}

	action := "created"
	snapshot, err := readManagedArtifactSnapshot(target)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "read " + target, Cause: err}
	}
	if snapshot.exists {
		action = "updated"
	}
	existing := snapshot.body

	var merged map[string]interface{}
	backupPath := ""
	if emptyJSONConfig(existing) {
		merged = reconcPart
	} else {
		if err := decodeHostJSON(existing, &merged); err != nil {
			if !force {
				return nil, &rerrors.PolicySourceError{
					Message: target + " is not valid JSON; pass --force to overwrite with a fresh reconc config",
					Cause:   err,
				}
			}
			backupPath, err = backupMalformedConfig(target, existing)
			if err != nil {
				return nil, err
			}
			merged = reconcPart
		} else {
			if kind == KindZCode {
				if shapeErr := validateZCodeHookMergeShape(merged); shapeErr != nil {
					if !force {
						return nil, &rerrors.PolicySourceError{
							Message: target + " has an incompatible ZCode hook shape: " + shapeErr.Error() + "; pass --force to preserve a backup and repair the hook subtree",
						}
					}
					backupPath, err = backupMalformedConfig(target, existing)
					if err != nil {
						return nil, err
					}
					repairZCodeHookMergeShape(merged)
				}
			}
			// Collect dropped user-modified reconc entries so the caller
			// can warn. KeepUserEdits is false by default to preserve
			// reinstall semantics. Stored in the InstallReport.
			if kind == KindZCode {
				mergeDiff = mergeReconcNestedEventHooks(merged, reconcPart, MergeOptions{Force: force, Kind: kind})
			} else {
				mergeDiff = mergeReconcHooks(merged, reconcPart, MergeOptions{Force: force, Kind: kind})
			}
			if len(mergeDiff.Blocked) != 0 {
				return nil, &rerrors.PolicySourceError{
					Message: target + incompatibleHookValues + strings.Join(mergeDiff.Blocked, "; ") + "; pass --force to replace only those values",
				}
			}
		}
	}

	out, err := renderHostJSON(merged, existing)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "marshal merged config", Cause: err}
	}
	if writeAction, err := writeGeneratedArtifact(target, string(out), false, snapshot); err != nil {
		return nil, err
	} else if writeAction == "unchanged" {
		action = writeAction
	}

	nextAction := "Restart your agent session so it picks up the new hooks."
	switch {
	case kind == KindZCode:
		nextAction = "Restart ZCode in this repository so it snapshots .zcode/config.json."
	case kind == KindCodex && action != "unchanged":
		// Codex marks new or changed hook definitions for review and skips
		// them until the user trusts them.
		nextAction = "Restart Codex in this repository, open /hooks, and trust the new or changed Reconc hooks; Codex skips them until they are trusted."
	}
	return &InstallReport{
		Kind:             kind,
		RepoRoot:         root,
		TargetPath:       relPath,
		Action:           action,
		Executable:       false,
		NextAction:       nextAction,
		DroppedUserEdits: mergeDiff.Removed,
		BackupPath:       backupPath,
	}, nil
}

// backupMalformedConfig preserves the original bytes of a malformed
// config that --force is about to replace. New backups use the complete
// SHA-256 identity and create-only publication. A matching legacy short-name
// backup is reused, while a colliding legacy file is preserved and bypassed.
func backupMalformedConfig(target string, existing []byte) (string, error) {
	sum := sha256.Sum256(existing)
	legacy, backup := malformedConfigBackupPaths(target, sum)
	if matched, err := atomicfile.SecureExistingIfMatches(legacy, existing, 0o600); err == nil && matched {
		return legacy, nil
	}
	_, writeErr := atomicfile.WriteNew(backup, existing, 0o600)
	if writeErr == nil {
		return backup, nil
	}
	matched, verifyErr := atomicfile.SecureExistingIfMatches(backup, existing, 0o600)
	if verifyErr != nil {
		return "", &rerrors.PolicySourceError{Message: "verify existing malformed-config backup " + backup, Cause: verifyErr}
	}
	if !matched {
		if _, statErr := os.Lstat(backup); os.IsNotExist(statErr) {
			return "", &rerrors.PolicySourceError{Message: "back up malformed config to " + backup, Cause: writeErr}
		}
		return "", &rerrors.PolicySourceError{Message: "existing malformed-config backup does not match the source: " + backup, Cause: writeErr}
	}
	return backup, nil
}

func malformedConfigBackupPaths(target string, sum [sha256.Size]byte) (string, string) {
	digest := hex.EncodeToString(sum[:])
	prefix := target + ".reconc-backup-"
	return prefix + digest[:8], prefix + digest
}

func installOpenCode(repoRoot string, force bool) (*InstallReport, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "resolve repo path", Cause: err}
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, &rerrors.PolicySourceError{Message: "repo path is not a directory: " + root, Cause: err}
	}
	target := filepath.Join(root, OpenCodePluginPath)
	if err := requireManagedTargetWithin(root, target); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, &rerrors.PolicySourceError{Message: "create parent dir of " + target, Cause: err}
	}
	artifact, err := Generate(KindOpenCode)
	if err != nil {
		return nil, err
	}
	action := "created"
	snapshot, err := readManagedArtifactSnapshot(target)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "read " + target, Cause: err}
	}
	if snapshot.exists {
		action = "updated"
		if !force && !managedPlatformArtifact(KindOpenCode, snapshot.body) {
			return nil, &rerrors.PolicySourceError{
				Message: OpenCodePluginPath + " already exists and is not reconc-managed; pass --force to overwrite",
			}
		}
	}
	if writeAction, err := writeGeneratedArtifact(target, artifact.Content, false, snapshot); err != nil {
		return nil, err
	} else if writeAction == "unchanged" {
		action = writeAction
	}
	return &InstallReport{
		Kind:       KindOpenCode,
		RepoRoot:   root,
		TargetPath: OpenCodePluginPath,
		Action:     action,
		Executable: false,
		NextAction: "Restart OpenCode in this repository so it loads .opencode/plugins/reconc.js.",
	}, nil
}

func installAntigravity(repoRoot string, force bool) (*InstallReport, error) {
	root, err := filepath.Abs(repoRoot)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "resolve repo path", Cause: err}
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return nil, &rerrors.PolicySourceError{Message: "repo path is not a directory: " + root, Cause: err}
	}
	target := filepath.Join(root, AntigravityHooksPath)
	if err := requireManagedTargetWithin(root, target); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, &rerrors.PolicySourceError{Message: "create parent dir of " + target, Cause: err}
	}
	artifact, err := generateAntigravity()
	if err != nil {
		return nil, err
	}
	var reconcPart map[string]interface{}
	if err := decodeHostJSON([]byte(artifact.Content), &reconcPart); err != nil {
		return nil, &rerrors.PolicySourceError{Message: "internal: generated Antigravity artifact is not valid JSON", Cause: err}
	}

	action := "created"
	snapshot, err := readManagedArtifactSnapshot(target)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "read " + target, Cause: err}
	}
	if snapshot.exists {
		action = "updated"
	}
	existing := snapshot.body

	merged := map[string]interface{}{}
	var mergeDiff MergeDiff
	backupPath := ""
	if emptyJSONConfig(existing) {
		merged = reconcPart
	} else {
		if err := decodeHostJSON(existing, &merged); err != nil {
			if !force {
				return nil, &rerrors.PolicySourceError{
					Message: target + " is not valid JSON; pass --force to overwrite with a fresh reconc config",
					Cause:   err,
				}
			}
			backupPath, err = backupMalformedConfig(target, existing)
			if err != nil {
				return nil, err
			}
			merged = reconcPart
		} else {
			generatedReconc, _ := reconcPart["reconc"].(map[string]interface{})
			existingReconc, configured := merged["reconc"]
			if !configured || legacyGeneratedValue(KindAntigravity, "reconc", existingReconc) {
				// A published release's own value is replaced as an upgrade.
				merged["reconc"] = generatedReconc
			} else if existingMap, ok := existingReconc.(map[string]interface{}); ok {
				mergeDiff = mergeReconcHookMaps(existingMap, generatedReconc, MergeOptions{Force: force, Kind: KindAntigravity})
				if len(mergeDiff.Blocked) != 0 {
					return nil, &rerrors.PolicySourceError{
						Message: AntigravityHooksPath + " has incompatible `reconc` hook values: " + strings.Join(mergeDiff.Blocked, "; ") + "; pass --force to replace only those values",
					}
				}
			} else if !force {
				return nil, &rerrors.PolicySourceError{
					Message: AntigravityHooksPath + " has a non-object top-level `reconc` value; pass --force to replace it",
				}
			} else {
				mergeDiff.Removed = append(mergeDiff.Removed, "reconc: (non-object "+describeJSONType(existingReconc)+" overwritten)")
				merged["reconc"] = generatedReconc
			}
		}
	}

	out, err := renderHostJSON(merged, existing)
	if err != nil {
		return nil, &rerrors.PolicySourceError{Message: "marshal merged Antigravity hooks", Cause: err}
	}
	if writeAction, err := writeGeneratedArtifact(target, string(out), false, snapshot); err != nil {
		return nil, err
	} else if writeAction == "unchanged" {
		action = writeAction
	}
	return &InstallReport{
		Kind:             KindAntigravity,
		RepoRoot:         root,
		TargetPath:       AntigravityHooksPath,
		Action:           action,
		Executable:       false,
		NextAction:       "Restart Antigravity CLI in this repository so it reloads .agents/hooks.json.",
		BackupPath:       backupPath,
		DroppedUserEdits: finalizeMergeDiff(mergeDiff).Removed,
	}, nil
}

// emptyJSONConfig reports a host config with no entries. A literal `null`
// decodes into a nil map without error, so it is treated like `{}` instead of
// reaching the merge and writing into that nil map.
func emptyJSONConfig(existing []byte) bool {
	trimmed := strings.TrimSpace(string(existing))
	return trimmed == "" || trimmed == "{}" || trimmed == "null"
}
