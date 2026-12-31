package bootstrap

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/hooks"
	reconruntime "reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/semver"
)

type recordedInitState string

const (
	recordedInitAbsent  recordedInitState = "absent"
	recordedInitValid   recordedInitState = "valid"
	recordedInitInvalid recordedInitState = "invalid"
)

type recordedInitInspection struct {
	State recordedInitState
	Plan  *Plan
	Path  string
}

type recordedInitPlanLoader func(string) (*Plan, error)

var beforeInitVerification = func(*Plan) error { return nil }

// Initialize executes the canonical inspect, select, plan, apply, and verify
// transaction. It never prompts and never guesses a profile for a repository
// that already has unreceipted control artifacts.
func Initialize(request InitRequest, productVersion string) (*InitReport, error) {
	report := &InitReport{
		FormatVersion: InitFormatVersion, Operation: "init", Status: InitRefused,
		CurrentVersion: productVersion, PolicyPacks: []string{},
		HarnessPacks: []HarnessPackSelection{}, Hooks: []string{}, Tests: []TestRule{}, Notes: []string{},
		Checks: []Check{}, Actions: []Action{}, Candidates: []string{},
		Warnings: append([]string{}, request.CompatibilityWarning...),
	}
	root, err := canonicalRepoRoot(request.RepoRoot)
	if err != nil {
		report.NextAction = err.Error()
		return report, err
	}
	report.RepoRoot = root
	if err := refuseUserHome(root); err != nil {
		report.NextAction = "cd PROJECT && reconc init"
		return report, err
	}
	var interrupted *Plan
	if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(startedSetupPath))); err == nil {
		err := withRepositoryTransactionLock(root, func() error {
			var undoErr error
			interrupted, undoErr = takeBackInterruptedSetup(root)
			return undoErr
		})
		if err != nil {
			report.NextAction = err.Error()
			return report, err
		}
	}
	if handled, err := resumeRecordedSetup(request, report, productVersion); handled {
		if err != nil && report.NextAction == "" {
			report.NextAction = err.Error()
		}
		return report, err
	}
	completed := report.Changed
	err = withRepositoryTransactionLock(root, func() error {
		return initializeLocked(request, report, productVersion, interrupted)
	})
	report.Changed = report.Changed || completed
	if err != nil && report.NextAction == "" {
		report.NextAction = err.Error()
	}
	return report, err
}

// resumeRecordedSetup finishes a setup that the committed receipt describes: in
// a fresh clone the ignored parts are missing, after an upgrade the generated
// ones are old, and somebody may have deleted a file. The sync engine replaces only
// bytes that the receipt proves to be Reconc's own. It reports false when an ordinary
// init has to decide: for a new choice, and if nothing is left to finish.
func resumeRecordedSetup(request InitRequest, report *InitReport, productVersion string) (bool, error) {
	receipt, err := LoadRepositoryReceipt(report.RepoRoot)
	if err != nil || policyMissing(report.RepoRoot, receipt) {
		return false, nil
	}
	chosen := request.Profile != "" || len(request.Packs) > 0 || request.HooksExplicit || request.NoHooks || request.Tests != "" || request.NoTests
	ordinary := chosen || receipt.ProductVersion == productVersion
	report.Profile = receipt.Profile
	report.PolicyPacks, report.Hooks = packNames(receipt.PolicyPacks), append([]string{}, receipt.Hooks...)
	if olderBuild(productVersion, receipt.ProductVersion) {
		// Completing it here would turn the files of the whole team back.
		report.NextAction = "reconc update"
		return true, fmt.Errorf("this repository is set up with Reconc %s, which is newer than this build %s; run `reconc update`, then `reconc init` again", receipt.ProductVersion, productVersion)
	}
	plan, err := BuildSyncPlan(report.RepoRoot, productVersion)
	if err != nil {
		return true, fmt.Errorf("compare the recorded setup with this build: %w", err)
	}
	if ordinary && !slices.ContainsFunc(plan.Actions, func(action SyncAction) bool { return action.State != SyncUnchanged }) &&
		!repositoryReceiptNeedsAdvance(receipt, plan) {
		return false, nil
	}
	if len(plan.BlockingIssues) > 0 {
		report.Status = InitDrift
		report.Warnings = append(report.Warnings, plan.BlockingIssues...)
		report.NextAction = "reconc repo sync plan " + quoteBootstrapArgument(report.RepoRoot)
		return true, nil
	}
	applied, err := ApplySyncPlan(plan, plan.PlanDigest, productVersion)
	if err != nil {
		return true, fmt.Errorf("complete the recorded setup: %w", err)
	}
	// A restored document can be a source of the policy, whose lockfile then follows.
	if plan, err = BuildSyncPlan(report.RepoRoot, productVersion); err != nil {
		return true, fmt.Errorf("compare the completed setup with this build: %w", err)
	}
	if len(plan.BlockingIssues) == 0 && slices.ContainsFunc(plan.Actions, func(action SyncAction) bool { return mutableSyncState(action.State) }) {
		written := applied.Changed
		if applied, err = ApplySyncPlan(plan, plan.PlanDigest, productVersion); err != nil {
			return true, fmt.Errorf("complete the recorded setup: %w", err)
		}
		applied.Changed = dedupePreservingOrder(append(written, applied.Changed...))
		sort.Strings(applied.Changed)
	}
	report.Status, report.Changed = InitComplete, len(applied.Changed) > 0
	report.Checks = append(report.Checks, applied.Verification...)
	report.ReceiptPath = stringPointer(RepositoryReceiptRelativePath)
	report.NextAction = applied.NextAction
	if report.Changed {
		report.Notes = append(report.Notes, "Completed the setup this repository records. Written: "+strings.Join(applied.Changed, ", ")+".")
	}
	// A new choice comes on top of the finished setup.
	return !chosen, nil
}

// olderBuild compares two released versions. A development build has none.
func olderBuild(running, recorded string) bool {
	left, leftErr := semver.Parse(running)
	right, rightErr := semver.Parse(recorded)
	return leftErr == nil && rightErr == nil && semver.Compare(left, right) < 0
}

func initializeLocked(request InitRequest, result *InitReport, productVersion string, interrupted *Plan) error {
	if err := ensureNoPendingRepositorySync(result.RepoRoot); err != nil {
		result.Status = InitRefused
		result.NextAction = err.Error()
		return err
	}
	inspection, err := Inspect(result.RepoRoot)
	if err != nil {
		return fmt.Errorf("inspect repository: %w", err)
	}
	receipt, err := LoadRepositoryReceipt(result.RepoRoot)
	if errors.Is(err, os.ErrNotExist) {
		receipt = nil
		if _, policyErr := os.Lstat(filepath.Join(result.RepoRoot, ".reconc.yml")); errors.Is(policyErr, os.ErrNotExist) {
			// Somebody took the setup back. Git leaves its ignored records behind.
			result.Warnings = append(result.Warnings, dropBootstrapReceipts(result.RepoRoot)...)
		}
	} else if err != nil {
		result.Status = InitRefused
		return damagedReceipt(err)
	} else if policyMissing(result.RepoRoot, receipt) {
		// A new policy needs a new lockfile, and the compiler wrote the old one.
		if err := removeCompiledLock(result.RepoRoot); err != nil {
			return err
		}
	}
	recorded, recordedErr := inspectRecordedInitPlan(result.RepoRoot)
	if recordedErr != nil && receipt == nil {
		result.Status = InitRefused
		result.Profile = suggestedExplicitProfile(inspection)
		result.NextAction = recordedInitRemediation(result.RepoRoot, recorded.Path)
		return recordedErr
	}
	recordedPlan := recorded.Plan
	if recordedPlan == nil {
		recordedPlan = interrupted
	}
	profile := request.Profile
	packs := append([]string{}, request.Packs...)
	hookKinds := append([]string{}, request.Hooks...)
	if containsString(hookKinds, "all") {
		hookKinds = append(removeString(hookKinds, "all"), hooks.BootstrapKinds()...)
	}
	if receipt != nil {
		// Everybody has the committed receipt, and it knows what was removed since.
		if profile == "" {
			profile = receipt.Profile
		}
		packs = dedupePreservingOrder(append(packNames(receipt.PolicyPacks), packs...))
		hookKinds = dedupePreservingOrder(append(append([]string{}, receipt.Hooks...), hookKinds...))
	} else if profile == "" && recordedPlan != nil {
		profile = recordedPlan.Selection.Profile
		if len(packs) == 0 {
			packs = append([]string{}, recordedPlan.Selection.Packs...)
		}
		if !request.HooksExplicit && !request.NoHooks {
			hookKinds = append([]string{}, recordedPlan.Selection.Hooks...)
		}
	}
	if profile == "" && hasUnreceiptedControlState(inspection) {
		result.Status = InitRefused
		result.Profile = suggestedExplicitProfile(inspection)
		result.NextAction = renderInitCommand(result.RepoRoot, result.Profile, packs, nil, request.NoHooks)
		return fmt.Errorf("repository has existing control artifacts without one valid Reconc transaction receipt; explicit --profile is required")
	}
	if profile == "" {
		profile = ProfileMinimal
	}
	if request.NoHooks && request.HooksExplicit {
		result.Status = InitRefused
		result.Profile = profile
		result.NextAction = renderInitCommand(result.RepoRoot, profile, packs, nil, true)
		return fmt.Errorf("--hook and --no-hooks are mutually exclusive")
	}
	if receipt != nil {
		sort.Strings(hookKinds)
	} else if request.NoHooks {
		hookKinds = []string{}
	} else if !request.HooksExplicit && recordedPlan == nil {
		hookKinds, err = detectedInitHooks(inspection, request.SkipGitHook, request.SkipAgentHooks)
		if err != nil {
			result.Status = InitRefused
			result.Profile = profile
			return err
		}
		hookKinds = withoutUserSettings(result, hookKinds)
	}
	selectedProfile, err := profileByName(profile)
	if err != nil {
		result.Status = InitRefused
		return err
	}
	if receipt != nil {
		if err := extendExistingPolicy(result.RepoRoot, request.Packs, selectedProfile, result); err != nil {
			result.Status = InitRefused
			result.Profile = profile
			return err
		}
	}
	testRules, keepPaths, err := selectTestRules(request, selectedProfile, packs, inspection, recordedPlan, receipt, result)
	if err != nil {
		result.Status = InitRefused
		result.Profile = profile
		return err
	}
	if !request.NoHooks {
		hookKinds, err = withoutForeignGitHook(result, hookKinds, request.HooksExplicit)
		if err != nil {
			result.Status = InitRefused
			result.Profile = profile
			return err
		}
	}
	linked, err := linkedDocuments(result, selectedProfile)
	if err != nil {
		result.Profile = profile
		return err
	}
	keepPaths = append(keepPaths, linked...)
	if receipt != nil && request.Profile == "" {
		keepPaths = append(keepPaths, deletedUserPaths(result.RepoRoot, receipt)...)
	}
	mergeHooks, err := sharedHookSettings(result.RepoRoot, hookKinds)
	if err != nil {
		return err
	}
	planRequest := Request{
		RepoRoot: result.RepoRoot, Profile: profile, Packs: packs, Hooks: hookKinds,
		TrustExistingWrapper: profile == ProfileMinimal, TestRules: testRules,
		KeepPaths: keepPaths, MergeHooks: mergeHooks,
	}
	plan, err := buildPlan(result.RepoRoot, planRequest, productVersion, inspection)
	if err != nil {
		result.Status = InitRefused
		result.Profile = profile
		result.NextAction = renderInitCommand(result.RepoRoot, profile, packs, hookKinds, request.NoHooks)
		return fmt.Errorf("build init plan: %w", err)
	}
	result.Profile = plan.Selection.Profile
	result.PolicyPacks = append([]string{}, plan.Selection.Packs...)
	result.HarnessPacks = append([]HarnessPackSelection{}, plan.Selection.HarnessPacks...)
	result.Hooks = append([]string{}, plan.Selection.Hooks...)
	result.Actions = append([]Action{}, plan.Actions...)
	result.PlanDigest = stringPointer(plan.PlanDigest)
	if len(plan.BlockingIssues) > 0 {
		result.Status = InitRefused
		result.NextAction = renderInitCommand(result.RepoRoot, profile, packs, hookKinds, request.NoHooks)
		return fmt.Errorf("init plan has blocking issue: %s", plan.BlockingIssues[0])
	}

	paths := make([]string, len(plan.Actions))
	for index, action := range plan.Actions {
		paths[index] = action.Path
	}
	removeInterrupted(result.RepoRoot, append(paths, startedSetupPath))
	if err := beginSetup(plan); err != nil {
		return err
	}
	err = writeSetup(request, planRequest, result, productVersion, plan, recorded.Plan, inspection)
	return errors.Join(err, endSetup(result.RepoRoot))
}

// writeSetup applies the plan of a setup, takes the entries into files that were there,
// and verifies the result.
func writeSetup(request InitRequest, planRequest Request, result *InitReport, productVersion string, plan, recordedPlan *Plan, inspection *Inspection) error {
	applyReport, err := apply(plan, productVersion, applyOptions{})
	if err != nil {
		result.Status, result.Changed = classifyInitApplyFailure(applyReport, err)
		result.Candidates = append([]string{}, applyReport.Candidates...)
		result.NextAction = err.Error()
		return fmt.Errorf("apply init plan: %w", err)
	}
	result.Warnings = append(result.Warnings, applyReport.Summary.InspectionErrors...)
	result.Changed = len(applyReport.Created) > 0 || applyReport.receiptExtended
	if note, err := committedOutputNote(result.RepoRoot, result.PolicyPacks); err != nil {
		return err
	} else if note != "" {
		result.Notes = append(result.Notes, note)
	}
	result.Candidates = append([]string{}, applyReport.Candidates...)
	if applyReport.ReceiptPath != "" {
		result.ReceiptPath = stringPointer(applyReport.ReceiptPath)
		result.PlanPath = stringPointer(recordedPlanPath(plan))
	}
	additive := false
	if applyReport.Status == ApplyDrift {
		additive, err = onlyAdditions(plan)
		if err != nil {
			result.Status = InitDrift
			return err
		}
	}
	if applyReport.Status == ApplyDrift && (request.AcceptManagedBlocks || additive) {
		accepted, acceptErr := acceptManagedCandidatesLocked(plan, applyReport)
		if acceptErr != nil {
			result.Status = InitDrift
			result.NextAction = initDriftNext(plan, applyReport)
			return fmt.Errorf("accept managed init candidates: %w", acceptErr)
		}
		result.Changed = true
		notes := len(result.Notes)
		acceptedNote := "Added the Reconc entries to " + strings.Join(accepted.Updated, ", ") + "; everything else in there is unchanged."
		result.Notes = append(result.Notes, acceptedNote)
		if slices.ContainsFunc(accepted.applied, func(mutation removalMutation) bool {
			return mutation.relative == ".codex/config.toml" && hooks.CodexHooksSwitchedOff(string(mutation.before))
		}) {
			result.Notes = append(result.Notes, "Codex hooks were turned off in .codex/config.toml. They are on now, and `reconc hook uninstall codex` turns them off again.")
		}
		plan, err = buildPlan(result.RepoRoot, planRequest, productVersion, inspection)
		if err == nil {
			err = beginSetup(plan)
		}
		if err == nil {
			applyReport, err = apply(plan, productVersion, applyOptions{})
		}
		if err != nil {
			// Hooks without the files they call would block the agent.
			if undoErr := accepted.undo(result.RepoRoot); undoErr != nil {
				result.Status = InitDrift
				return fmt.Errorf("apply accepted init plan: %w", errors.Join(err, undoErr))
			}
			result.Status, result.Changed = InitRolledBack, false
			result.Notes = result.Notes[:notes]
			return fmt.Errorf("apply accepted init plan: %w", err)
		}
		result.Warnings = append(result.Warnings, applyReport.Summary.InspectionErrors...)
		result.Actions = append([]Action{}, plan.Actions...)
		result.PlanDigest = stringPointer(plan.PlanDigest)
		result.Candidates = append([]string{}, applyReport.Candidates...)
		if applyReport.ReceiptPath != "" {
			result.ReceiptPath = stringPointer(applyReport.ReceiptPath)
			result.PlanPath = stringPointer(recordedPlanPath(plan))
		}
	}
	if applyReport.Status != ApplyComplete {
		result.Status = InitDrift
		result.NextAction = initDriftNext(plan, applyReport)
		return nil
	}
	if err := beforeInitVerification(plan); err != nil {
		result.Status = InitDrift
		result.NextAction = initVerificationDriftNext(plan, err.Error())
		return fmt.Errorf("prepare init verification: %w", err)
	}
	verification, err := Verify(plan)
	if err != nil {
		result.Status = InitDrift
		result.NextAction = initVerificationDriftNext(plan, err.Error())
		return fmt.Errorf("verify init transaction: %w", err)
	}
	result.Checks = append([]Check{}, verification.Checks...)
	if !verification.Valid {
		result.Status = InitDrift
		result.NextAction = initVerificationDriftNext(plan, verification.NextAction)
		return fmt.Errorf("init verification failed: %s", verification.NextAction)
	}
	result.Status = InitComplete
	if note := ignoredArtifactsNote(plan); note != "" {
		result.Notes = append(result.Notes, note)
	}
	if command := testsBeforeFirstCommit(plan); command != "" {
		result.Notes = append(result.Notes, "The new files match the test rule. Run `"+command+"` once before you commit them.")
	}
	result.NextAction = "reconc check " + quoteBootstrapArgument(result.RepoRoot)
	if result.ReceiptPath == nil && recordedPlan != nil {
		if _, receiptPath, receiptErr := loadInstallReceipt(recordedPlan); receiptErr == nil {
			result.ReceiptPath = stringPointer(receiptPath)
			result.PlanPath = stringPointer(recordedPlanPath(recordedPlan))
		}
	}
	return nil
}

// HasRecordedSetup reports a setup that only this checkout records, as older versions of
// Reconc leave it.
func HasRecordedSetup(root string) bool {
	recorded, err := inspectRecordedInitPlan(root)
	return err == nil && recorded.Plan != nil
}

func inspectRecordedInitPlan(root string) (recordedInitInspection, error) {
	return inspectRecordedInitPlanWith(root, LoadPlan)
}

func inspectRecordedInitPlanWith(root string, load recordedInitPlanLoader) (recordedInitInspection, error) {
	inspection := recordedInitInspection{State: recordedInitAbsent}
	canonicalRoot, err := canonicalRepoRoot(root)
	if err != nil {
		inspection.State = recordedInitInvalid
		return inspection, fmt.Errorf("resolve recorded init repository: %w", err)
	}
	root = canonicalRoot
	pattern := filepath.Join(root, ".reconc", "bootstrap-plan-*.json")
	paths, err := filepath.Glob(pattern)
	if err != nil {
		inspection.State = recordedInitInvalid
		return inspection, fmt.Errorf("inspect recorded init plans: %w", err)
	}
	paths = slices.DeleteFunc(paths, func(path string) bool { return recordedElsewhere(path, root) })
	if len(paths) == 0 {
		return inspection, nil
	}
	if len(paths) > 1 {
		inspection.State = recordedInitInvalid
		return inspection, fmt.Errorf("repository has %d recorded init plan candidates; refusing ambiguous state", len(paths))
	}
	path := paths[0]
	inspection.Path = filepath.ToSlash(path)
	plan, err := load(path)
	if err != nil {
		inspection.State = recordedInitInvalid
		return inspection, fmt.Errorf("recorded init plan %s is unreadable or invalid: %w", path, err)
	}
	if plan.RepoRoot != root {
		inspection.State = recordedInitInvalid
		return inspection, fmt.Errorf("recorded init plan %s belongs to %s, not %s", path, plan.RepoRoot, root)
	}
	if _, _, err := loadInstallReceipt(plan); err != nil {
		inspection.State = recordedInitInvalid
		return inspection, fmt.Errorf("recorded init plan %s has no valid matching receipt: %w", path, err)
	}
	inspection.State = recordedInitValid
	inspection.Plan = plan
	return inspection, nil
}

// recordedElsewhere reports a plan that was made for another directory, as before this one
// was renamed or copied. It says nothing about this one.
func recordedElsewhere(planPath, root string) bool {
	body, err := boundedio.ReadRegularFile(planPath, maxPlanBytes)
	var recorded struct {
		RepoRoot string `json:"repo_root"`
	}
	if err != nil || json.Unmarshal(body, &recorded) != nil || !filepath.IsAbs(recorded.RepoRoot) {
		return false
	}
	there, err := os.Stat(recorded.RepoRoot)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	here, err := os.Stat(root)
	return err == nil && !os.SameFile(there, here)
}

// policyMissing reports a recorded setup whose policy file is gone.
func policyMissing(root string, receipt *RepositoryReceipt) bool {
	_, err := os.Lstat(filepath.Join(root, ".reconc.yml"))
	return errors.Is(err, os.ErrNotExist) && containsString(receipt.PolicySources, ".reconc.yml")
}

func removeCompiledLock(root string) error {
	body, err := readRepositoryRegularFile(root, policyLockfilePath)
	if errors.Is(err, os.ErrNotExist) || err == nil && !compiledPolicyLock(body) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(policyLockfilePath))); err != nil {
		return fmt.Errorf("remove the lockfile of the missing policy: %w", err)
	}
	return nil
}

// deletedUserPaths lists the files of the setup that belong to the user and are gone. An
// ordinary init does not bring them back. The policy is no choice.
func deletedUserPaths(root string, receipt *RepositoryReceipt) []string {
	return slices.DeleteFunc(slices.Clone(receipt.UserOwnedPaths), func(path string) bool {
		_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path)))
		return path == ".reconc.yml" || !errors.Is(err, os.ErrNotExist)
	})
}

// damagedReceipt says how to go on with a committed receipt that cannot be read.
func damagedReceipt(err error) error {
	return fmt.Errorf("%s is damaged: %w; restore it with `git checkout -- %s`, or delete it to set up this repository again",
		RepositoryReceiptRelativePath, err, RepositoryReceiptRelativePath)
}

func recordedInitRemediation(root, path string) string {
	target := path
	if target == "" {
		target = filepath.Join(root, ".reconc")
	}
	return "inspect and repair or remove the invalid recorded init state at " + target + ", then rerun reconc init"
}

func initVerificationDriftNext(plan *Plan, detail string) string {
	prefix := strings.TrimSpace(detail)
	if prefix != "" {
		prefix += "; "
	}
	return prefix + "resolve the installed artifact drift, then rerun " +
		renderInitCommand(plan.RepoRoot, plan.Selection.Profile, plan.Selection.Packs, plan.Selection.Hooks, false)
}

func classifyInitApplyFailure(report *Report, err error) (InitStatus, bool) {
	var rollbackFailure *applyRollbackFailure
	if errors.As(err, &rollbackFailure) {
		return InitDrift, true
	}
	if report != nil && len(report.RolledBack) > 0 {
		return InitRolledBack, false
	}
	return InitRefused, false
}

// hasUnreceiptedControlState reports an earlier Reconc setup. Files that every
// repository has, such as .gitignore or AGENTS.md, are no such setup.
func hasUnreceiptedControlState(inspection *Inspection) bool {
	return inspection != nil && slices.ContainsFunc(inspection.ExistingPaths, func(path string) bool {
		return path == ".reconc.yml" || path == policyLockfilePath || path == RepositoryReceiptRelativePath
	})
}

func suggestedExplicitProfile(inspection *Inspection) ProfileName {
	if inspection == nil {
		return ProfileMinimal
	}
	has := map[string]bool{}
	for _, path := range inspection.ExistingPaths {
		has[path] = true
	}
	if has[".reconc.yml"] && has[policyLockfilePath] {
		if err := reconruntime.ValidatePolicyLockfile(inspection.RepoRoot); err == nil {
			return ProfileExisting
		}
	}
	if has[".reconc.yml"] && (has["docs/tasks.md"] || has["docs/documentation.md"] || has["start.md"]) {
		return ProfileGoverned
	}
	return ProfileMinimal
}

func detectedInitHooks(inspection *Inspection, skipGit, skipAgents bool) ([]string, error) {
	kinds := []string{}
	if !skipGit {
		present, err := inspectRepositoryGitMetadata(inspection.RepoRoot)
		if err != nil {
			return nil, err
		}
		if present {
			kinds = append(kinds, hooks.KindGitPreCommit)
		}
	}
	if !skipAgents {
		agents := map[string]bool{}
		for _, platform := range hooks.RepositoryAgentPlatforms() {
			agents[platform.Kind] = true
		}
		for _, kind := range inspection.DetectedPlatforms {
			if agents[kind] {
				kinds = append(kinds, kind)
			}
		}
	}
	kinds = dedupePreservingOrder(kinds)
	sort.Strings(kinds)
	return kinds, nil
}

func initDriftNext(plan *Plan, report *Report) string {
	for _, action := range plan.Actions {
		kind, isHook := strings.CutPrefix(action.Component, "hook:")
		if action.State != ActionConflict || !isHook || mergesHookSettings(plan.Selection, action.Component) {
			continue
		}
		body, err := boundedio.ReadRegularFile(filepath.Join(plan.RepoRoot, filepath.FromSlash(action.Path)), maxHookSettingsBytes)
		if err != nil {
			continue
		}
		if problem := hooks.MergeProblem(kind, body); problem != "" {
			return action.Path + " " + problem + ". Correct it, then run `reconc init` again"
		}
	}
	if HasManagedCandidates(plan) {
		return renderInitCommand(plan.RepoRoot, plan.Selection.Profile, plan.Selection.Packs, plan.Selection.Hooks, false) + " --accept-managed-blocks"
	}
	if len(report.Candidates) > 0 {
		return "review " + report.Candidates[0] + ", integrate or reject it, then rerun " +
			renderInitCommand(plan.RepoRoot, plan.Selection.Profile, plan.Selection.Packs, plan.Selection.Hooks, false)
	}
	return report.NextAction
}

func renderInitCommand(root string, profile ProfileName, packs, hookKinds []string, noHooks bool) string {
	args := []string{"init", root, "--profile", string(profile)}
	for _, pack := range packs {
		if pack != "default" && pack != "agent" {
			args = append(args, "--pack", pack)
		}
	}
	if noHooks {
		args = append(args, "--no-hooks")
	} else {
		for _, kind := range hookKinds {
			args = append(args, "--hook", kind)
		}
	}
	return renderBootstrapCommand("reconc", args...)
}

func stringPointer(value string) *string {
	copy := value
	return &copy
}
