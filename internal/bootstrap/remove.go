package bootstrap

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/audit"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/repositoryignore"
)

type removalMutation struct {
	relative        string
	path            string
	before          []byte
	after           []byte
	mode            os.FileMode
	remove          bool
	identity        os.FileInfo
	appliedIdentity os.FileInfo
}

type removalCandidate struct {
	relative string
	content  []byte
	mode     uint32
}

var beforeRemovalMutation = func(removalMutation) error { return nil }
var beforeBoundRemoval = func(removalMutation) error { return nil }

// Remove reverses one applied bootstrap plan using its tamper-evident install
// receipt. It never infers ownership from a filename alone.
func Remove(plan *Plan) (*RemovalReport, error) {
	if err := ValidatePlan(plan); err != nil {
		return newRemovalReport(), err
	}
	var report *RemovalReport
	err := withRepositoryTransactionLock(plan.RepoRoot, func() error {
		if pendingErr := ensureNoPendingRepositorySync(plan.RepoRoot); pendingErr != nil {
			return pendingErr
		}
		portable, portableErr := LoadRepositoryReceipt(plan.RepoRoot)
		switch {
		case portableErr == nil:
			report, portableErr = removePortableReceipt(plan, portable, setupOrigin{})
			return portableErr
		case !errors.Is(portableErr, os.ErrNotExist):
			report = newRemovalReport()
			report.RepoRoot = plan.RepoRoot
			report.PlanDigest = plan.PlanDigest
			report.ReceiptPath = RepositoryReceiptRelativePath
			return portableErr
		default:
			report, portableErr = removeLegacyReceipt(plan)
			return portableErr
		}
	})
	if report == nil {
		report = newRemovalReport()
		report.RepoRoot = plan.RepoRoot
		report.PlanDigest = plan.PlanDigest
	}
	return report, err
}

// RemoveSetup takes the setup that a repository records out of it. The committed receipt
// is enough, so a clone needs no plan of its own.
func RemoveSetup(repoRoot string) (*RemovalReport, error) {
	root, err := canonicalRepoRoot(repoRoot)
	if err != nil {
		return newRemovalReport(), err
	}
	report := newRemovalReport()
	report.RepoRoot = root
	receipt, err := LoadRepositoryReceipt(root)
	if errors.Is(err, os.ErrNotExist) {
		recorded, recordedErr := inspectRecordedInitPlan(root)
		if recordedErr != nil {
			return report, recordedErr
		}
		if recorded.Plan == nil {
			return report, fmt.Errorf("%s has no setup of Reconc", root)
		}
		return Remove(recorded.Plan)
	}
	if err != nil {
		return report, damagedReceipt(err)
	}
	report.PlanDigest = receipt.PlanDigest
	err = withRepositoryTransactionLock(root, func() error {
		if err := ensureNoPendingRepositorySync(root); err != nil {
			return err
		}
		receipt, err := LoadRepositoryReceipt(root)
		if err != nil {
			return err
		}
		report, err = removePortableReceipt(&Plan{RepoRoot: root, PlanDigest: receipt.PlanDigest}, receipt, readSetupOrigin(root, receipt))
		return err
	})
	return report, err
}

func newRemovalReport() *RemovalReport {
	return &RemovalReport{
		FormatVersion: RemovalFormatVersion, Status: RemovalRolledBack,
		Removed: []string{}, Updated: []string{}, Preserved: []string{},
		Candidates: []string{}, RolledBack: []string{},
	}
}

func removeLegacyReceipt(plan *Plan) (*RemovalReport, error) {
	report := &RemovalReport{
		FormatVersion: RemovalFormatVersion, Status: RemovalRolledBack,
		Removed: []string{}, Updated: []string{}, Preserved: []string{},
		Candidates: []string{}, RolledBack: []string{},
	}
	if err := ValidatePlan(plan); err != nil {
		return report, err
	}
	report.RepoRoot = plan.RepoRoot
	report.PlanDigest = plan.PlanDigest
	receipt, receiptRelative, err := loadInstallReceipt(plan)
	report.ReceiptPath = receiptRelative
	if err != nil {
		return report, err
	}

	mutations := []removalMutation{}
	candidates := []removalCandidate{}
	for _, entry := range receipt.Entries {
		mutation, candidate, preserved, inspectErr := planReceiptEntryRemoval(plan.RepoRoot, entry)
		if inspectErr != nil {
			report.Preserved = append(report.Preserved, entry.Path+": "+inspectErr.Error())
			continue
		}
		if preserved != "" {
			report.Preserved = append(report.Preserved, entry.Path+": "+preserved)
		}
		if mutation != nil {
			mutations = append(mutations, *mutation)
		}
		if candidate != nil {
			candidates = append(candidates, *candidate)
		}
	}
	if len(report.Preserved) > 0 || len(candidates) > 0 {
		created, dirs, candidateErr := materializeRemovalCandidates(plan, candidates)
		defer func() { closeCreatedRecords(created) }()
		defer closeCreatedDirectoryIdentities(dirs)
		if candidateErr != nil {
			rolledBack, rollbackErr := rollbackCreated(plan.RepoRoot, created, dirs)
			report.RolledBack = rolledBack
			return report, joinApplyRollbackError(candidateErr, rollbackErr)
		}
		for _, candidate := range candidates {
			report.Candidates = append(report.Candidates, candidate.relative)
		}
		report.Status = RemovalDrift
		report.NextAction = "Review each removal candidate and preserved drift item. Remove or restore each drifted receipt-owned file; for a managed file, remove only the Reconc-marked block or apply the candidate. Then rerun bootstrap remove with the same plan."
		sort.Strings(report.Candidates)
		sort.Strings(report.Preserved)
		return report, nil
	}

	receiptPath, err := safeBootstrapTarget(plan.RepoRoot, receiptRelative)
	if err != nil {
		return report, err
	}
	receiptBody, receiptMode, receiptInfo, err := readRemovalSnapshot(receiptPath, maxInstallReceiptBytes)
	if err != nil {
		return report, fmt.Errorf("read bootstrap install receipt before removal: %w", err)
	}
	mutations = append(mutations, removalMutation{
		relative: receiptRelative, path: receiptPath, before: receiptBody,
		mode: receiptMode, remove: true, identity: receiptInfo,
	})
	removed, updated, rolledBack, err := applyRemovalTransaction(plan.RepoRoot, mutations)
	report.Removed = removed
	report.Updated = updated
	report.RolledBack = rolledBack
	if err != nil {
		return report, err
	}
	// The private receipt is lifecycle state, not a product artifact in the
	// public removal summary.
	report.Removed = removeString(report.Removed, receiptRelative)
	report.Status = RemovalComplete
	report.NextAction = "Bootstrap-owned files and managed blocks were removed. Review the repository diff, then remove any intentionally preserved shared hook wrapper manually only after all hook platforms are gone."
	removeSeparateGitHook(plan.RepoRoot, report)
	sort.Strings(report.Removed)
	sort.Strings(report.Updated)
	return report, nil
}

func removePortableReceipt(plan *Plan, receipt *RepositoryReceipt, origin setupOrigin) (*RemovalReport, error) {
	report := newRemovalReport()
	report.RepoRoot = plan.RepoRoot
	report.PlanDigest = plan.PlanDigest
	report.ReceiptPath = RepositoryReceiptRelativePath
	mutations, wrapper := []removalMutation{}, []removalMutation{}
	candidates := []removalCandidate{}
	paths := append([]string{}, receipt.UserOwnedPaths...)
	for _, file := range receipt.ManagedFiles {
		paths = append(paths, file.Path)
	}
	for _, block := range receipt.ManagedBlocks {
		paths = append(paths, block.Path)
	}
	removeInterrupted(plan.RepoRoot, paths)

	hostFiles := map[string]bool{}
	for _, platform := range hooks.RepositoryAgentPlatforms() {
		hostFiles[platform.TargetPath] = true
	}
	owned := map[string]bool{}
	for _, file := range receipt.ManagedFiles {
		mutation, preserved, err := planPortableFileRemoval(
			plan.RepoRoot, file.Path, file.SHA256, file.Mode, generatedNow(file.Component),
		)
		if err == nil && preserved != "" && hostFiles[file.Path] {
			// The user added settings to the file that the setup created.
			continue
		}
		owned[file.Path] = true
		if strings.HasPrefix(file.Component, "hook-wrapper") {
			// It goes after the hooks that call it, because an agent blocks without it.
			appendPortableRemovalResult(report, &wrapper, file.Path, mutation, preserved, err)
			continue
		}
		appendPortableRemovalResult(report, &mutations, file.Path, mutation, preserved, err)
	}
	for _, artifact := range receipt.GeneratedArtifacts {
		mutation, preserved, err := planPortableFileRemoval(
			plan.RepoRoot, artifact.Path, artifact.SHA256, 0, compiledPolicyLock,
		)
		appendPortableRemovalResult(report, &mutations, artifact.Path, mutation, preserved, err)
	}
	for _, block := range receipt.ManagedBlocks {
		mutation, candidate, preserved, err := planPortableBlockRemoval(plan.RepoRoot, block)
		if mutation != nil && !mutation.remove {
			origin.restore(block, mutation)
		}
		appendPortableRemovalResult(report, &mutations, block.Path, mutation, preserved, err)
		if candidate != nil {
			candidates = append(candidates, *candidate)
		}
	}
	for _, block := range receipt.ManagedBlocks {
		owned[block.Path] = true
	}
	appendHostHookRemovals(owned, plan.RepoRoot, receipt, origin, report, &mutations)
	mutations = append(mutations, wrapper...)
	if len(plan.Actions) > 0 {
		appendPrivateLifecycleRemoval(plan, report, &mutations)
	}

	receiptPath, err := safeBootstrapTarget(plan.RepoRoot, RepositoryReceiptRelativePath)
	if err != nil {
		return report, err
	}
	receiptBody, receiptMode, receiptInfo, err := readRemovalSnapshot(receiptPath, maxRepositoryReceiptBytes)
	if err != nil {
		return report, fmt.Errorf("read portable repository receipt before removal: %w", err)
	}
	mutations = append(mutations, removalMutation{
		relative: RepositoryReceiptRelativePath, path: receiptPath,
		before: receiptBody, mode: receiptMode, remove: true, identity: receiptInfo,
	})

	if len(report.Preserved) > 0 || len(candidates) > 0 {
		created, dirs, candidateErr := materializeRemovalCandidates(plan, candidates)
		defer func() { closeCreatedRecords(created) }()
		defer closeCreatedDirectoryIdentities(dirs)
		if candidateErr != nil {
			rolledBack, rollbackErr := rollbackCreated(plan.RepoRoot, created, dirs)
			report.RolledBack = rolledBack
			return report, joinApplyRollbackError(candidateErr, rollbackErr)
		}
		for _, candidate := range candidates {
			report.Candidates = append(report.Candidates, candidate.relative)
		}
		report.Status = RemovalDrift
		report.NextAction = "Review each preserved drift item and removal candidate. Restore receipt-owned bytes or apply the candidate, then rerun bootstrap remove with the same plan."
		sort.Strings(report.Candidates)
		sort.Strings(report.Preserved)
		return report, nil
	}

	removed, updated, rolledBack, err := applyRemovalTransaction(plan.RepoRoot, mutations)
	report.Removed = removed
	report.Updated = updated
	report.RolledBack = rolledBack
	if err != nil {
		return report, err
	}
	report.Removed = removeString(report.Removed, installReceiptPath(plan.PlanDigest))
	report.Removed = removeString(report.Removed, recordedPlanPath(plan))
	report.Status = RemovalComplete
	report.NextAction = "Portable receipt-owned files and managed blocks were removed. User-owned policy, documentation, TASK, and unrelated repository bytes were preserved."
	removeSeparateGitHook(plan.RepoRoot, report)
	removeSeparateWrapper(plan.RepoRoot, report)
	dropBootstrapReceipts(plan.RepoRoot)
	for _, relative := range report.Removed {
		removeEmptyParents(plan.RepoRoot, relative)
	}
	for _, file := range receipt.ManagedFiles {
		// An interrupted removal may have taken the file and left its directory.
		removeEmptyParents(plan.RepoRoot, file.Path)
	}
	if left := leftoverState(plan.RepoRoot); len(left) > 0 {
		report.NextAction += " Local records stay in .reconc: " + strings.Join(left, ", ") + ". Delete the directory if you do not need them."
	}
	sort.Strings(report.Removed)
	sort.Strings(report.Updated)
	return report, nil
}

// generatedNow recognizes what this build writes for a component. `reconc hook install`
// renews a file without a new receipt.
func generatedNow(component string) func([]byte) bool {
	artifact := hooks.GenerateWrapper()
	if kind, isHook := strings.CutPrefix(component, "hook:"); isHook {
		generated, err := hooks.Generate(kind)
		if err != nil {
			return nil
		}
		artifact = generated
	} else if component != "hook-wrapper" {
		return nil
	}
	return func(body []byte) bool { return string(body) == artifact.Content }
}

// leftoverState removes the locks of a setup that is gone and lists what else is in its
// record directory.
func leftoverState(root string) []string {
	directory := filepath.Join(root, ".reconc")
	_ = os.Remove(filepath.Join(root, filepath.FromSlash(compiler.CompileLockRelativePath)))
	if _, err := os.Lstat(filepath.Join(root, audit.AuditFileRelative)); errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(filepath.Join(root, audit.AuditFileRelative+".lock"))
	}
	if os.Remove(directory) == nil {
		return nil
	}
	entries, err := boundedio.ReadDirNoSymlink(directory, maxBootstrapReceiptDirectoryEntries)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// planPortableFileRemoval plans to remove a file that has the recorded content or one that
// ownContent recognizes.
func planPortableFileRemoval(root, relative, expectedSHA string, expectedMode uint32, ownContent func([]byte) bool) (*removalMutation, string, error) {
	target, err := safeBootstrapTarget(root, relative)
	if err != nil {
		return nil, "", err
	}
	body, mode, info, err := readRemovalSnapshot(target, maxBinaryBytes)
	if os.IsNotExist(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if bytesSHA256(body) != expectedSHA && contentIdentity("", body) != expectedSHA && (ownContent == nil || !ownContent(body)) {
		return nil, "content drifted; portable ownership is no longer exact", nil
	}
	if expectedMode != 0 && !modeSatisfies(mode, expectedMode) {
		return nil, "mode drifted; portable ownership is no longer exact", nil
	}
	return &removalMutation{
		relative: relative, path: target, before: body, mode: mode, remove: true, identity: info,
	}, "", nil
}

func planPortableBlockRemoval(root string, block ManagedBlock) (*removalMutation, *removalCandidate, string, error) {
	target, err := safeBootstrapTarget(root, block.Path)
	if err != nil {
		return nil, nil, "", err
	}
	body, mode, info, err := readRemovalSnapshot(target, maxBinaryBytes)
	if os.IsNotExist(err) {
		return nil, nil, "", nil
	}
	if err != nil {
		return nil, nil, "", err
	}
	managed, managedErr := extractManagedBlock(body, block.BlockStart, block.BlockEnd)
	if managedErr != nil {
		if !bytes.Contains(body, []byte(block.BlockStart)) && !bytes.Contains(body, []byte(block.BlockEnd)) {
			return nil, nil, "", nil
		}
		return nil, nil, "", managedErr
	}
	stripped, found, err := stripReceiptManagedBlock(string(body), block.BlockStart, block.BlockEnd)
	if err != nil {
		return nil, nil, "", err
	}
	if !found {
		return nil, nil, "", nil
	}
	if contentIdentity(block.Component, managed) == block.ManagedSHA256 {
		mutation := &removalMutation{relative: block.Path, path: target, before: body, mode: mode, identity: info}
		if stripped == "" && strings.HasPrefix(block.Component, "hook-activation:") && strings.ReplaceAll(string(body), "\r\n", "\n") == hooks.NewCodexActivation() {
			// The host configuration was only there for the hook.
			mutation.remove = true
		} else {
			mutation.after = []byte(stripped)
		}
		return mutation, nil, "", nil
	}
	candidateBody := []byte(stripped)
	candidatePath := block.Path + ".reconc-remove-candidate-" + bytesSHA256(candidateBody)[:12]
	return nil, &removalCandidate{
		relative: candidatePath, content: candidateBody, mode: uint32(mode.Perm()),
	}, "managed bytes drifted; file was preserved", nil
}

func appendPortableRemovalResult(
	report *RemovalReport,
	mutations *[]removalMutation,
	relative string,
	mutation *removalMutation,
	preserved string,
	err error,
) {
	if err != nil {
		report.Preserved = append(report.Preserved, relative+": "+err.Error())
		return
	}
	if preserved != "" {
		report.Preserved = append(report.Preserved, relative+": "+preserved)
	}
	if mutation != nil {
		*mutations = append(*mutations, *mutation)
	}
}

// appendHostHookRemovals takes Reconc out of the host files that the receipt does
// not own: settings that belong to the user, and hooks installed after the setup.
// Left behind, they call the removed wrapper, and a host that blocks on a failed
// hook refuses every tool.
func appendHostHookRemovals(owned map[string]bool, root string, receipt *RepositoryReceipt, origin setupOrigin, report *RemovalReport, mutations *[]removalMutation) {
	for _, platform := range hooks.RepositoryAgentPlatforms() {
		changes, err := hooks.PlanArtifactRemoval(platform.Kind, root)
		if err != nil && !owned[platform.TargetPath] {
			if !callsWrapper(root, platform.TargetPath) {
				continue
			}
			appendPortableRemovalResult(report, mutations, platform.TargetPath, nil, "", err)
			continue
		}
		if platform.Kind == hooks.KindCodex {
			activation, err := hooks.PlanCodexActivationRemoval(root)
			if err != nil && !owned[codexConfigPath] {
				appendPortableRemovalResult(report, mutations, codexConfigPath, nil, "", err)
			}
			if activation != nil {
				changes = append(changes, *activation)
			}
		}
		for _, change := range changes {
			if owned[change.Path] {
				continue
			}
			target, err := safeBootstrapTarget(root, change.Path)
			if err != nil {
				appendPortableRemovalResult(report, mutations, change.Path, nil, "", err)
				continue
			}
			body, mode, info, err := readRemovalSnapshot(target, maxHookSettingsBytes)
			if err != nil {
				appendPortableRemovalResult(report, mutations, change.Path, nil, "", err)
				continue
			}
			mutation := &removalMutation{
				relative: change.Path, path: target, before: body, after: change.After, mode: mode, remove: change.Remove, identity: info,
			}
			if change.Path == codexConfigPath && !change.Remove {
				origin.restore(ManagedBlock{
					Component: codexActivationComponent, Path: change.Path, BlockStart: hooks.CodexActivationBlockStart,
				}, mutation)
				if origin.separated && len(mutation.after) == 0 && strings.HasPrefix(string(body), hooks.CodexFeaturesHeader) {
					// An earlier release wrote these bytes alone. Its records do not name the file.
					mutation.remove = true
				}
			} else if hooks.SaysNothing(change.After) && hooks.WrittenByReconc(platform.Kind, body) && !containsString(receipt.UserOwnedPaths, change.Path) {
				// The installation wrote the whole file. Settings that were there before
				// the setup are listed as the user's.
				mutation.remove, mutation.after = true, nil
			}
			appendPortableRemovalResult(report, mutations, change.Path, mutation, "", nil)
		}
	}
}

// removeSeparateGitHook removes the Git hook that the receipt does not list, because
// `reconc hook install` wrote it later or because it belongs to the main checkout of a linked
// worktree. Without a policy it would refuse every commit. The hook that it had replaced
// comes back. One that somebody changed stays and is named.
func removeSeparateGitHook(root string, report *RemovalReport) {
	status, err := hooks.InspectPlatform(root, hooks.KindGitPreCommit)
	if err != nil || !status.Installed || status.State == hooks.StateShadowed {
		return
	}
	removed, err := hooks.Uninstall(hooks.KindGitPreCommit, root)
	if err != nil {
		report.Preserved = append(report.Preserved, status.TargetPath+": the Git hook of Reconc was changed")
		report.NextAction += " The changed Git hook still runs `reconc ci` at every commit. Remove it with `rm " + quoteBootstrapArgument(status.TargetPath) + "`."
		return
	}
	if removed.Action == "removed" {
		report.Removed = append(report.Removed, removed.TargetPath)
	}
}

// removeSeparateWrapper removes the wrapper that `reconc hook install` wrote after the setup,
// once no hook calls it. One that somebody changed stays.
func removeSeparateWrapper(root string, report *RemovalReport) {
	if used, err := wrapperInUse(root); err != nil || used {
		return
	}
	attributes := hooks.GenerateWrapperAttributes()
	for _, file := range []struct {
		path  string
		exact func([]byte) bool
	}{
		{hooks.WrapperPath, func(body []byte) bool { return hooks.WrittenByReconc("hook-wrapper", body) }},
		{attributes.TargetPath, func(body []byte) bool { return string(body) == attributes.Content }},
	} {
		body, err := readRepositoryRegularFile(root, file.path)
		if err != nil {
			continue
		}
		if !file.exact(body) {
			return
		}
		if removed, err := removeUnchangedFile(root, ManagedFile{Path: file.path, SHA256: bytesSHA256(body)}); err == nil && removed {
			report.Removed = append(report.Removed, file.path)
		}
	}
}

// callsWrapper reports whether a host file that Reconc cannot take apart still
// calls the wrapper. Any other file belongs to the user and concerns no removal.
func callsWrapper(root, relative string) bool {
	target, err := safeBootstrapTarget(root, relative)
	if err != nil {
		return false
	}
	body, err := boundedio.ReadRegularFile(target, maxHookSettingsBytes)
	return err == nil && bytes.Contains(body, []byte(hooks.WrapperPath))
}

func appendPrivateLifecycleRemoval(plan *Plan, report *RemovalReport, mutations *[]removalMutation) {
	privateReceipt, receiptRelative, err := loadInstallReceipt(plan)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		report.Preserved = append(report.Preserved, receiptRelative+": "+err.Error())
		return
	}
	for _, entry := range privateReceipt.Entries {
		if entry.Path != recordedPlanPath(plan) {
			continue
		}
		mutation, _, preserved, inspectErr := planReceiptEntryRemoval(plan.RepoRoot, entry)
		appendPortableRemovalResult(report, mutations, entry.Path, mutation, preserved, inspectErr)
	}
	receiptPath, err := safeBootstrapTarget(plan.RepoRoot, receiptRelative)
	if err != nil {
		report.Preserved = append(report.Preserved, receiptRelative+": "+err.Error())
		return
	}
	body, mode, info, err := readRemovalSnapshot(receiptPath, maxInstallReceiptBytes)
	if err != nil {
		report.Preserved = append(report.Preserved, receiptRelative+": "+err.Error())
		return
	}
	*mutations = append(*mutations, removalMutation{
		relative: receiptRelative, path: receiptPath, before: body, mode: mode, remove: true, identity: info,
	})
}

func planReceiptEntryRemoval(root string, entry InstallReceiptEntry) (*removalMutation, *removalCandidate, string, error) {
	target, err := safeBootstrapTarget(root, entry.Path)
	if err != nil {
		return nil, nil, "", err
	}
	body, mode, info, err := readRemovalSnapshot(target, maxBinaryBytes)
	if os.IsNotExist(err) {
		return nil, nil, "", nil
	}
	if err != nil {
		return nil, nil, "", err
	}
	digest := bytesSHA256(body)
	exact := digest == entry.SHA256 && modeSatisfies(mode, entry.Mode)
	if exact {
		switch entry.Ownership {
		case "file":
			return &removalMutation{relative: entry.Path, path: target, before: body, mode: mode, remove: true, identity: info}, nil, "", nil
		case "managed-block":
			stripped, found, stripErr := stripReceiptManagedBlock(string(body), entry.BlockStart, entry.BlockEnd)
			if stripErr != nil {
				return nil, nil, "", stripErr
			}
			if !found {
				return nil, nil, "managed block is missing", nil
			}
			return &removalMutation{relative: entry.Path, path: target, before: body, after: []byte(stripped), mode: mode, identity: info}, nil, "", nil
		}
	}
	if entry.BlockStart == "" {
		return nil, nil, "content or mode drifted; receipt ownership is no longer exact", nil
	}
	stripped, found, stripErr := stripReceiptManagedBlock(string(body), entry.BlockStart, entry.BlockEnd)
	if stripErr != nil {
		return nil, nil, "", stripErr
	}
	if !found {
		return nil, nil, "", nil
	}
	candidateBody := []byte(stripped)
	candidatePath := entry.Path + ".reconc-remove-candidate-" + bytesSHA256(candidateBody)[:12]
	return nil, &removalCandidate{relative: candidatePath, content: candidateBody, mode: entry.Mode}, "drifted managed file preserved", nil
}

func stripReceiptManagedBlock(content, start, end string) (string, bool, error) {
	if start == hooks.CodexActivationBlockStart && end == hooks.CodexActivationBlockEnd {
		return hooks.RemoveCodexActivation(content)
	}
	if start == "" || end == "" {
		return content, false, nil
	}
	if strings.Count(content, start) > 1 || strings.Count(content, end) > 1 {
		return "", false, fmt.Errorf("duplicate managed block markers")
	}
	startIndex := strings.Index(content, start)
	endIndex := strings.Index(content, end)
	if startIndex == -1 && endIndex == -1 {
		return content, false, nil
	}
	if startIndex == -1 || endIndex == -1 || endIndex < startIndex {
		return "", false, fmt.Errorf("incomplete managed block markers")
	}
	before := content[:startIndex]
	if start == repositoryignore.BlockStart {
		for _, ending := range []string{"\r\n", "\n"} {
			if original, added := strings.CutSuffix(before, ending); added &&
				strings.HasPrefix(content[startIndex:], start+ending+ignoreSeparator+bytesSHA256([]byte(original))+ending) {
				before = original
				break
			}
		}
	}
	return before + content[afterLineEnd(content, endIndex+len(end)):], true, nil
}

func materializeRemovalCandidates(plan *Plan, candidates []removalCandidate) ([]createdRecord, []createdDirectory, error) {
	created := []createdRecord{}
	dirs := []createdDirectory{}
	for _, candidate := range candidates {
		target, err := safeBootstrapTarget(plan.RepoRoot, candidate.relative)
		if err != nil {
			return created, dirs, err
		}
		digest := bytesSHA256(candidate.content)
		if info, err := os.Lstat(target); err == nil {
			if !info.Mode().IsRegular() || !modeSatisfies(info.Mode(), candidate.mode) {
				return created, dirs, fmt.Errorf("removal candidate exists with incompatible type or mode: %s", candidate.relative)
			}
			current, hashErr := fileSHA256(target)
			if hashErr != nil || current != digest {
				return created, dirs, fmt.Errorf("removal candidate exists with different content: %s", candidate.relative)
			}
			continue
		} else if !os.IsNotExist(err) {
			return created, dirs, fmt.Errorf("inspect removal candidate %s: %w", candidate.relative, err)
		}
		artifact := desiredArtifact{component: "removal-candidate", path: candidate.relative, mode: candidate.mode, content: candidate.content}
		record, createdDirs, err := publishArtifact(plan.RepoRoot, artifact, candidate.relative, digest, plan.PlanDigest)
		dirs = appendUniqueDirectories(dirs, createdDirs...)
		if record.path != "" {
			created = append(created, record)
		}
		if err != nil {
			return created, dirs, err
		}
	}
	return created, dirs, nil
}

func readRemovalFile(path string, limit int64) ([]byte, os.FileMode, error) {
	body, mode, _, err := readRemovalSnapshot(path, limit)
	return body, mode, err
}

func readRemovalSnapshot(path string, limit int64) ([]byte, os.FileMode, os.FileInfo, error) {
	pathInfo, err := os.Lstat(path)
	if err != nil {
		return nil, 0, nil, err
	}
	if !pathInfo.Mode().IsRegular() || pathInfo.Mode()&os.ModeSymlink != 0 || pathInfo.Size() > limit {
		return nil, 0, nil, fmt.Errorf("%s is not a bounded real regular file", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, nil, err
	}
	openedInfo, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, nil, err
	}
	if !os.SameFile(pathInfo, openedInfo) {
		_ = file.Close()
		return nil, 0, nil, fmt.Errorf("%s changed while opening", path)
	}
	body, readErr := io.ReadAll(io.LimitReader(file, limit+1))
	afterInfo, statErr := file.Stat()
	closeErr := file.Close()
	if int64(len(body)) > limit {
		return nil, 0, nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	if err := errors.Join(readErr, statErr, closeErr); err != nil {
		return nil, 0, nil, err
	}
	pathAfter, err := os.Lstat(path)
	if err != nil {
		return nil, 0, nil, err
	}
	if !afterInfo.Mode().IsRegular() || pathAfter.Mode()&os.ModeSymlink != 0 ||
		!pathAfter.Mode().IsRegular() || !os.SameFile(pathInfo, afterInfo) ||
		!os.SameFile(afterInfo, pathAfter) || afterInfo.Size() != int64(len(body)) ||
		pathAfter.Size() != afterInfo.Size() || !afterInfo.ModTime().Equal(pathAfter.ModTime()) ||
		afterInfo.Mode() != pathAfter.Mode() {
		return nil, 0, nil, fmt.Errorf("%s changed while it was read", path)
	}
	return body, pathAfter.Mode().Perm(), pathAfter, nil
}

func applyRemovalTransaction(repoRoot string, mutations []removalMutation) ([]string, []string, []string, error) {
	for _, mutation := range mutations {
		if err := validateRemovalMutation(mutation); err != nil {
			return nil, nil, nil, fmt.Errorf("revalidate removal target %s: %w", mutation.relative, err)
		}
	}
	applied := []removalMutation{}
	removed := []string{}
	updated := []string{}
	for _, mutation := range mutations {
		if beforeRemovalMutation != nil {
			if err := beforeRemovalMutation(mutation); err != nil {
				return removed, updated, nil, fmt.Errorf("prepare removal mutation %s: %w", mutation.relative, err)
			}
		}
		if err := validateRemovalMutation(mutation); err != nil {
			rolledBack, rollbackErr := rollbackRemovalMutations(repoRoot, applied)
			return removed, updated, rolledBack, fmt.Errorf("revalidate removal target %s: %w", mutation.relative, errors.Join(err, rollbackErr))
		}
		var err error
		mutationApplied := false
		if mutation.remove {
			mutationApplied, err = removeRemovalMutation(mutation)
		} else {
			_, err = atomicfile.WriteIfChanged(mutation.path, mutation.after, mutation.mode)
		}
		if err == nil {
			if !mutation.remove {
				_, _, mutation.appliedIdentity, err = readRemovalSnapshot(mutation.path, maxBinaryBytes)
			}
		}
		if err == nil {
			applied = append(applied, mutation)
			if mutation.remove {
				removed = append(removed, mutation.relative)
			} else {
				updated = append(updated, mutation.relative)
			}
			continue
		}
		if mutationApplied {
			applied = append(applied, mutation)
		}
		rolledBack, rollbackErr := rollbackRemovalMutations(repoRoot, applied)
		return removed, updated, rolledBack, fmt.Errorf("apply removal mutation %s: %w", mutation.relative, errors.Join(err, rollbackErr))
	}
	return removed, updated, nil, nil
}

func removeRemovalMutation(mutation removalMutation) (removed bool, resultErr error) {
	record, err := captureCreatedRecord(mutation.path)
	if err != nil {
		return false, err
	}
	defer func() {
		resultErr = errors.Join(resultErr, record.close())
	}()
	if !os.SameFile(mutation.identity, record.info) || record.sha256 != bytesSHA256(mutation.before) ||
		record.info.Mode().Perm() != mutation.mode.Perm() {
		return false, errors.New("removal target changed after preflight")
	}
	if beforeBoundRemoval != nil {
		if err := beforeBoundRemoval(mutation); err != nil {
			return false, err
		}
	}
	return removeCreatedRecordOutcome(&record)
}

func validateRemovalMutation(mutation removalMutation) error {
	if mutation.identity == nil {
		return errors.New("removal mutation has no bound file identity")
	}
	current, _, info, err := readRemovalSnapshot(mutation.path, maxBinaryBytes)
	if err != nil {
		return err
	}
	if !os.SameFile(mutation.identity, info) {
		return errors.New("removal target identity changed after preflight")
	}
	if !bytes.Equal(current, mutation.before) {
		return errors.New("removal target changed after preflight")
	}
	return nil
}

func rollbackRemovalMutations(repoRoot string, applied []removalMutation) ([]string, error) {
	rolledBack := []string{}
	var rollbackErr error
	for index := len(applied) - 1; index >= 0; index-- {
		mutation := applied[index]
		if mutation.remove {
			if _, err := os.Lstat(mutation.path); err == nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("refuse to overwrite path that appeared during removal rollback: %s", mutation.relative))
				continue
			} else if !os.IsNotExist(err) {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("inspect removal rollback target %s: %w", mutation.relative, err))
				continue
			}
		} else {
			current, _, info, err := readRemovalSnapshot(mutation.path, maxBinaryBytes)
			if err != nil || !bytes.Equal(current, mutation.after) {
				if err == nil {
					err = fmt.Errorf("content changed after removal mutation")
				}
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("refuse to overwrite removal rollback target %s: %w", mutation.relative, err))
				continue
			}
			if mutation.appliedIdentity != nil && !os.SameFile(mutation.appliedIdentity, info) {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("refuse to overwrite removal rollback target %s: identity changed after removal mutation", mutation.relative))
				continue
			}
		}
		parentDirs, mkdirErr := createSafeParents(repoRoot, filepath.Dir(mutation.path))
		closeCreatedDirectoryIdentities(parentDirs)
		if mkdirErr != nil {
			rollbackErr = errors.Join(rollbackErr, mkdirErr)
			continue
		}
		if _, err := atomicfile.WriteIfChanged(mutation.path, mutation.before, mutation.mode); err != nil {
			rollbackErr = errors.Join(rollbackErr, err)
			continue
		}
		rolledBack = append(rolledBack, mutation.relative)
	}
	sort.Strings(rolledBack)
	return rolledBack, rollbackErr
}

func removeString(values []string, target string) []string {
	result := values[:0]
	for _, value := range values {
		if value != target {
			result = append(result, value)
		}
	}
	return result
}
