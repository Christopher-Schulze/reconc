package agentsession

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"reconc.dev/reconc/internal/assurance"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/jsonhash"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/tasklifecycle"
)

// CaptureCompletionState returns a stable, content-bound snapshot without
// evaluating policy or mutating repository/session state. Callers must observe
// again with RecaptureCompletionState after evaluation and require the
// fingerprints to match, which closes the candidate-mutation race across HEAD,
// dirty index/worktree entries, policy bytes, active-session evidence, and the
// saved session report.
func CaptureCompletionState(repoRoot string) (CompletionStateSnapshot, error) {
	return captureCompletionState(repoRoot, "", &stopPolicyScanCache{})
}

// CaptureHandoffState follows the host session across both observations.
// A manual handoff still follows the active session and detects a switch.
func CaptureHandoffState(repoRoot, sessionID string) (CompletionStateSnapshot, SessionState, error) {
	if sessionID != "" {
		if err := validateSessionID(sessionID); err != nil {
			return CompletionStateSnapshot{}, SessionState{}, err
		}
	}
	before, err := captureCompletionState(repoRoot, sessionID, &stopPolicyScanCache{})
	if err != nil || before.SessionID == "" {
		return before, SessionState{}, err
	}
	state, err := inspectSessionStateResolved(before.RepoRoot, before.SessionID)
	return before, state, err
}

// RecaptureCompletionState observes the repository of an earlier snapshot of
// the same command again. It reads everything the fingerprint covers and only
// skips work whose inputs are proven unchanged since that snapshot.
func RecaptureCompletionState(before CompletionStateSnapshot) (CompletionStateSnapshot, error) {
	return captureCompletionState(before.RepoRoot, before.boundSession, before.scanCache.next())
}

// ObservationAttempts bounds how often one command judges a repository that
// other work, such as a second agent, changes at the same time.
const ObservationAttempts = 3

// Moved names what differs between two observations of one repository, for the
// person who has to find the cause. It is empty for the same candidate.
func (before CompletionStateSnapshot) Moved(after CompletionStateSnapshot) string {
	if before.Fingerprint == after.Fingerprint {
		return ""
	}
	parts := []string{}
	for _, part := range []struct {
		name  string
		moved bool
	}{
		{"HEAD", before.GitHead != after.GitHead},
		{"the index", before.GitIndexHash != after.GitIndexHash},
		{"files", before.WorktreeHash != after.WorktreeHash},
		{"the compiled policy", before.PolicyLockHash != after.PolicyLockHash},
		{"the active session", before.SessionID != after.SessionID || before.SessionEvidenceHash != after.SessionEvidenceHash ||
			before.SessionReportHash != after.SessionReportHash},
	} {
		if part.moved {
			parts = append(parts, part.name)
		}
	}
	if len(parts) == 0 {
		return "recorded results or policy inputs"
	}
	return strings.Join(parts, ", ")
}

func captureCompletionState(repoRoot, boundSession string, scanCache *stopPolicyScanCache) (CompletionStateSnapshot, error) {
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return CompletionStateSnapshot{}, err
	}
	state := SessionState{
		RepoRoot: root, ReadPaths: []string{}, WritePaths: []string{},
		WriteEpochs: map[string]uint64{}, Commands: []string{}, Claims: []string{},
		CommandResults: []CommandResult{},
	}
	sessionID := boundSession
	if sessionID == "" {
		sessionID, err = resolveActiveSessionIDResolved(root)
		if err != nil {
			return CompletionStateSnapshot{}, err
		}
	}
	if sessionID != "" {
		state, err = loadSessionStateWithLockResolved(root, sessionID)
		if err != nil {
			return CompletionStateSnapshot{}, fmt.Errorf("load active session %q: %w", sessionID, err)
		}
		state, err = loadCompleteSessionEvidence(root, state)
		if err != nil {
			return CompletionStateSnapshot{}, fmt.Errorf("load active session %q evidence chain: %w", sessionID, err)
		}
	} else if taint, taintErr := loadEvidenceTaint(root); taintErr != nil {
		return CompletionStateSnapshot{}, taintErr
	} else if taint != nil {
		applyEvidenceTaint(&state, *taint)
	}

	scanCache.listIndexEarly(root)
	gitSnapshot := completionPolicyGitSnapshotFor(root)
	gitAvailable := gitSnapshot.StatusOK || gitMetadataPresent(root)
	gitIndexHash := ""
	if gitAvailable {
		// The same listing answers for the changed files below.
		gitIndexHash, _, err = listGitIndexWithScan(root, gitSnapshot.indexedDirtyPaths(), scanCache)
		if err != nil {
			return CompletionStateSnapshot{}, fmt.Errorf("fingerprint Git index: git ls-files --stage: %w", err)
		}
	}
	taskSnapshot, err := captureStopTaskSnapshot(root)
	if err != nil {
		taskSnapshot = stopTaskSnapshot{State: tasklifecycle.RunState{
			Disposition: tasklifecycle.RunInvalid,
			Blocker:     err.Error(),
		}}
	}
	policyDigest, policyCount, err := stopPolicySourceIdentity(root)
	if err != nil {
		policyDigest = "error:" + err.Error()
		policyCount = 0
	}
	fingerprintInput := stopPolicyFingerprintInputForSnapshotWithScan(root, state, gitSnapshot, taskSnapshot, stopGenerationCapture{
		PolicySourceDigest: policyDigest,
		PolicySourceCount:  policyCount,
		TaskStateHash:      stopTaskSnapshotHash(taskSnapshot),
	}, scanCache)
	dirtyFiles := fingerprintInput.GitDirtyFiles
	dirtyPaths := []string{}
	worktreeMatchesIndex := false
	if gitSnapshot.StatusOK {
		dirtyPaths = dirtyPathsFromStatus(gitSnapshot.Status)
		worktreeMatchesIndex = gitWorktreeMatchesIndex(gitSnapshot.Status)
	}
	capturedAt := time.Now().UTC()
	// Without an active session the last one still answers for what it committed and
	// did not prove.
	answering := state
	if sessionID == "" {
		if answering, err = endedSessionState(root, state); err != nil {
			return CompletionStateSnapshot{}, err
		}
	}
	scope := newSessionScope(root, answering.SessionID)
	scoped := scope.apply(answering, gitSnapshot, scanCache)
	state.judgedAt, state.origins = scope.judgedAt(answering), scoped.origins
	inputs, err := completionExecutionInputs(
		root, state, gitAvailable, gitSnapshot, dirtyPaths, worktreeMatchesIndex, capturedAt, scanCache,
	)
	if err != nil {
		return CompletionStateSnapshot{}, err
	}
	inputs.CommittedWrites = committedWrites(root, scoped)
	policyScan := scanCache.get(root, inputs.WritePaths)
	completionPolicyInputs := stopPolicyInputIdentitiesWithScan(root, policyScan.Paths, scanCache)
	worktreeTrusted := completionDirtyFilesTrusted(dirtyFiles) && completionPolicyInputsTrusted(completionPolicyInputs)
	assuranceInputIdentity := ""
	if len(policyScan.Assurance) > 0 {
		_, assuranceInputIdentity, err = assurance.EvaluateWithInputIdentity(root, policyScan.Assurance, assurance.Inputs{
			ChangedPaths: inputs.WritePaths, WriteEpochs: inputs.WriteEpochs, Now: capturedAt,
			SuccessfulCommandEvidence: runtime.SuccessfulAssuranceCommandEvidence(inputs.CommandResults, root),
		})
		if err != nil {
			return CompletionStateSnapshot{}, fmt.Errorf("capture native assurance inputs: %w", err)
		}
	}
	freshness := completionFreshnessStates(root, policyScan.FreshFiles, capturedAt)
	worktreeHash, err := jsonhash.SHA256(struct {
		Status     string         `json:"status"`
		DirtyFiles []gitDirtyFile `json:"dirty_files"`
	}{Status: gitSnapshot.Status, DirtyFiles: dirtyFiles})
	if err != nil {
		return CompletionStateSnapshot{}, fmt.Errorf("marshal completion worktree identity: %w", err)
	}

	// A state from before SavedReportHash existed proves its report through the
	// cache binding, if it has one.
	savedReportHash := state.SavedReportHash
	if savedReportHash == "" {
		savedReportHash = state.StopPolicyReportHash
	}
	reportHash := ""
	reportTrusted := true
	if sessionID != "" {
		if _, statErr := os.Stat(state.ReportPath); statErr == nil {
			_, reportHash, err = readLatestReport(root, sessionID)
			switch {
			case errors.Is(err, errCorruptSessionReport):
				reportHash, reportTrusted = "", false
			case err != nil:
				return CompletionStateSnapshot{}, fmt.Errorf("read active session report: %w", err)
			default:
				reportTrusted = savedReportHash != "" && savedReportHash == reportHash
			}
		} else if errors.Is(statErr, os.ErrNotExist) {
			reportTrusted = savedReportHash == ""
		} else {
			return CompletionStateSnapshot{}, fmt.Errorf("inspect active session report: %w", statErr)
		}
	}
	completionInput := completionStateFingerprintInput{
		Version:                   "completion-state-v4",
		StopPolicyFingerprint:     fingerprintInput,
		CompletionInputs:          inputs,
		CompletionPolicyInputs:    completionPolicyInputs,
		CompletionFreshness:       freshness,
		AssuranceInputIdentity:    assuranceInputIdentity,
		SessionReportHash:         reportHash,
		ExpectedSessionReportHash: savedReportHash,
		GitIndexHash:              gitIndexHash,
		CommittedWrites:           inputs.CommittedWrites,
	}
	fingerprint, err := jsonhash.SHA256(completionInput)
	if err != nil {
		return CompletionStateSnapshot{}, fmt.Errorf("marshal completion state identity: %w", err)
	}
	evidenceHash, err := stopPolicyEvidenceHash(state)
	if err != nil {
		return CompletionStateSnapshot{}, fmt.Errorf("marshal completion evidence identity: %w", err)
	}
	return CompletionStateSnapshot{
		FormatVersion: "4", RepoRoot: root, Fingerprint: fingerprint,
		PolicyLockHash: fingerprintInput.PolicyLockHash,
		SessionID:      sessionID, SessionEvidenceHash: evidenceHash,
		SessionReportHash: reportHash, SessionReportTrusted: reportTrusted,
		EvidenceEpoch:    state.EvidenceEpoch,
		EvidenceOverflow: state.EvidenceOverflow, EvidenceOverflowReason: state.EvidenceOverflowReason,
		EvidenceOverflowLimit: state.EvidenceOverflowLimit,
		GitAvailable:          gitAvailable,
		GitHead:               gitSnapshot.Head, GitIndexHash: gitIndexHash, GitStatusMode: gitSnapshot.StatusMode,
		GitStatusOK: gitSnapshot.StatusOK, GitStatus: gitSnapshot.Status,
		WorktreeHash: worktreeHash, WorktreeTrusted: worktreeTrusted, UnboundContent: unboundContent(dirtyFiles),
		WorktreeMatchesIndex: worktreeMatchesIndex,
		DirtyPaths:           dirtyPaths, Inputs: inputs,
		scanCache: scanCache, boundSession: boundSession,
	}, nil
}

// endedSessionState loads the last session if it ended with unverified work, and
// returns the given state otherwise.
func endedSessionState(root string, none SessionState) (SessionState, error) {
	sessionID, err := latestSession(root)
	if err != nil || sessionID == "" {
		return none, err
	}
	state, err := inspectSessionStateResolved(root, sessionID)
	if errors.Is(err, os.ErrNotExist) {
		return none, nil
	}
	if err == nil {
		state, err = loadCompleteSessionEvidence(root, state)
	}
	if err != nil {
		return none, fmt.Errorf("load ended session %q: %w", sessionID, err)
	}
	return state, nil
}

func completionExecutionInputs(
	root string,
	state SessionState,
	gitAvailable bool,
	gitSnapshot stopPolicyGitSnapshot,
	dirtyPaths []string,
	worktreeMatchesIndex bool,
	now time.Time,
	scanCache *stopPolicyScanCache,
) (runtime.ExecutionInputs, error) {
	claims, err := claimsForEvaluation(root, state)
	if err != nil {
		return runtime.ExecutionInputs{}, err
	}
	inputs := executionInputs(
		filterRepoScopedReadPaths(root, state.ReadPaths, nil),
		append([]string{}, state.WritePaths...), cloneWriteEpochs(state.WriteEpochs),
		append([]string{}, state.Commands...), append([]CommandResult{}, state.CommandResults...),
		claims,
	)
	// Mutable session history cannot mint the marker reserved for verified
	// staged receipts. Only the proof loader below may add that authority.
	for index := range inputs.CommandResults {
		if inputs.CommandResults[index].EvidenceEpoch == runtime.ExplicitEvidenceEpoch {
			inputs.CommandResults[index].EvidenceEpoch = 0
		}
	}
	if gitAvailable {
		inputs.Challenges = newChallengeSource(root, state, claims, gitSnapshot, scanCache)
	}
	if !gitAvailable || !gitSnapshot.StatusOK {
		return inputs, nil
	}
	inputs.WritePaths = append([]string{}, dirtyPaths...)
	inputs.GitPaths = pathSet(dirtyPaths)
	inputs.WriteEpochs = runtime.RelativizeEpochKeys(root, state.WriteEpochs)
	if inputs.WriteEpochs == nil {
		inputs.WriteEpochs = map[string]uint64{}
	}
	nextEpoch := state.EvidenceEpoch
	if nextEpoch < runtime.ExplicitEvidenceEpoch-1 {
		nextEpoch++
	}
	for _, path := range inputs.WritePaths {
		if inputs.WriteEpochs[path] == 0 {
			inputs.WriteEpochs[path] = nextEpoch
		}
	}
	if err := bindCommandResults(root, &inputs, state, state.judgedAt, gitSnapshot, scanCache); err != nil {
		return runtime.ExecutionInputs{}, fmt.Errorf("bind command results to content: %w", err)
	}
	if len(inputs.WritePaths) == 0 || !worktreeMatchesIndex {
		return inputs, nil
	}
	proofs, err := commandproof.LoadCurrentSuccesses(root, now)
	if err != nil {
		return runtime.ExecutionInputs{}, fmt.Errorf("load current command proofs: %w", err)
	}
	for _, proof := range proofs {
		inputs.Commands = append(inputs.Commands, proof.Command)
		inputs.CommandResults = append(inputs.CommandResults, runtime.CommandResult{
			Command: proof.Command, Outcome: runtime.CommandOutcomeSuccess, EvidenceEpoch: runtime.ExplicitEvidenceEpoch, CompletedAt: proof.CompletedAt,
		})
	}
	sortByCompletion(inputs.CommandResults)
	return inputs, nil
}

func pathSet(paths []string) map[string]struct{} {
	set := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		set[path] = struct{}{}
	}
	return set
}

func completionPolicyInputsTrusted(inputs []policyInputIdentity) bool {
	for _, input := range inputs {
		if !input.Trusted {
			return false
		}
	}
	return true
}

func completionFreshnessStates(root string, files []stopPolicyFreshFile, now time.Time) []completionFreshnessState {
	states := make([]completionFreshnessState, 0, len(files))
	for _, fresh := range files {
		state := completionFreshnessState{Path: fresh.Path, MaxAgeHours: fresh.MaxAgeHours}
		resolved, err := resolveStopPolicyInputPath(root, fresh.Path)
		if err == nil {
			if info, statErr := os.Stat(resolved); statErr == nil && info.Mode().IsRegular() {
				state.Expired = now.Sub(info.ModTime()) > policy.AgeLimit(fresh.MaxAgeHours)
			}
		}
		states = append(states, state)
	}
	return states
}

// gitMetadataPresent reports whether Git should be able to tell what changed.
// A project that its checkout ignores counts as one outside Git.
func gitMetadataPresent(repoRoot string) bool {
	if ignoredByCheckout(repoRoot) {
		return false
	}
	for dir := filepath.Clean(repoRoot); ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil || !errors.Is(err, os.ErrNotExist) {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
	}
}

func gitIndexFingerprint(repoRoot string) (string, error) {
	identity, _, err := listGitIndex(repoRoot, nil)
	if err != nil {
		return "", fmt.Errorf("git ls-files --stage: %w", err)
	}
	return identity, nil
}

func gitWorktreeMatchesIndex(status string) bool {
	records := strings.Split(status, "\x00")
	for index := 0; index < len(records); index++ {
		record := records[index]
		if record == "" {
			continue
		}
		if len(record) < 4 || record[2] != ' ' {
			return false
		}
		if record[0] == '?' || record[1] == '?' || record[1] != ' ' {
			return false
		}
		if isRenameOrCopyStatus(record[0], record[1]) && index+1 < len(records) {
			index++
		}
	}
	return true
}

// errCorruptSessionReport marks a saved report whose bytes do not decode; it
// is untrusted evidence, not an unreadable state.
var errCorruptSessionReport = errors.New("corrupt session report")

// RewriteSessionReport replaces the active session's saved report with a fresh
// evaluation of its recorded evidence.
func RewriteSessionReport(repoRoot, sessionID string) error {
	state, err := LoadSessionState(repoRoot, sessionID)
	if err != nil {
		return err
	}
	_, err = checkStopPolicy(repoRoot, state, runtime.NewEvaluator(), nil, nil, nil)
	return err
}

func readLatestReport(repoRoot, sessionID string) (*runtime.CheckReport, string, error) {
	path := sessionReportPath(repoRoot, sessionID)
	body, err := boundedio.ReadRegularFile(path, MaxSavedReportBytes)
	if err != nil {
		return nil, "", err
	}
	var report runtime.CheckReport
	if err := json.Unmarshal(body, &report); err != nil {
		return nil, "", fmt.Errorf("%w: unmarshal report %s: %w", errCorruptSessionReport, path, err)
	}
	reportHash, err := hashCheckReport(&report)
	if err != nil {
		return nil, "", err
	}
	return &report, reportHash, nil
}

func hashCheckReport(report *runtime.CheckReport) (string, error) {
	if report == nil {
		return "", nil
	}
	digest, err := jsonhash.SHA256(report)
	if err != nil {
		return "", fmt.Errorf("marshal check report identity: %w", err)
	}
	return digest, nil
}

func hashBlockingViolations(violations []runtime.Violation) (string, error) {
	digest, err := jsonhash.SHA256(violations)
	if err != nil {
		return "", fmt.Errorf("marshal blocking-violation identity: %w", err)
	}
	return digest, nil
}

func hashBytes(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func fileContentHash(path string) string {
	hash, err := hashFileContent(path)
	if err != nil {
		return "error:" + err.Error()
	}
	return hash
}
