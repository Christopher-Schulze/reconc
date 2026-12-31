package agentsession

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/runtime"
)

const (
	stopPolicyFingerprintVersion = "stop-policy-report-v15"
	stopPolicyUntrackedModeEnv   = "RECONC_STOP_FINGERPRINT_UNTRACKED"
	maxGitControlFileBytes       = 1 << 20
	maxPackedRefsBytes           = 64 << 20
	maxStopGitOutputBytes        = 32 << 20
	maxStopPolicyStabilityRuns   = 3
)

// MaxSavedReportBytes bounds persisted session reports and every report reader.
const MaxSavedReportBytes = 32 << 20

type stopPolicyFingerprintInput struct {
	Version            string            `json:"version"`
	RepoRoot           string            `json:"repo_root"`
	SessionID          string            `json:"session_id,omitempty"`
	PolicyLockHash     string            `json:"policy_lock_hash"`
	PolicySourceDigest string            `json:"policy_source_digest"`
	PolicySourceCount  int               `json:"policy_source_count"`
	TaskStateHash      string            `json:"task_state_hash"`
	ReportFormat       string            `json:"report_format"`
	SchemaBase         string            `json:"schema_base"`
	ReadPaths          []string          `json:"read_paths"`
	WritePaths         []string          `json:"write_paths"`
	WriteEpochs        map[string]uint64 `json:"write_epochs"`
	Commands           []string          `json:"commands"`
	Claims             []string          `json:"claims"`
	// ClaimGrantHash binds the operator grants and revocations that decide
	// which recorded claims are effective.
	ClaimGrantHash string `json:"claim_grant_hash"`
	// EffectiveClaims binds the claims that authorize this decision, so a
	// grant that expired while HEAD returned to its commit cannot reuse it.
	EffectiveClaims    []string        `json:"effective_claims"`
	CommandResults     []CommandResult `json:"command_results"`
	GitHead            string          `json:"git_head"`
	GitStatusMode      string          `json:"git_status_mode"`
	GitStatusOK        bool            `json:"git_status_ok"`
	GitStatus          string          `json:"git_status"`
	GitDirtyFiles      []gitDirtyFile  `json:"git_dirty_files"`
	ReconcAuditNoCache string          `json:"reconc_audit_no_cache"`
	// WorktreeProofs binds the command receipts of the repository, so a proof
	// recorded outside this session invalidates a cached decision.
	WorktreeProofs string `json:"worktree_proofs,omitempty"`
	// ChallengeReceipts binds what a rule that requires a challenge reads.
	ChallengeReceipts string `json:"challenge_receipts,omitempty"`
	// PolicyInputs binds the repository paths the compiled policy names but
	// Git does not report, most importantly gitignored require_evidence and
	// require_fresh_file targets.
	PolicyInputs []policyInputIdentity `json:"policy_inputs,omitempty"`
}

// policyInputIdentity is one policy-named repository path and its declared
// cache identity at fingerprint time. Trusted is explicit because bounded
// hashing can produce diagnostic identities that must never authorize report
// reuse. Opaque scripts remain responsible for the documented cache_inputs
// determinism contract.
type policyInputIdentity struct {
	Path     string `json:"path"`
	Identity string `json:"identity"`
	Trusted  bool   `json:"trusted"`
}

type stopPolicyEvidenceInput struct {
	Handoffs       map[string]Handoff `json:"handoffs,omitempty"`
	ReadPaths      []string           `json:"read_paths"`
	WritePaths     []string           `json:"write_paths"`
	WriteEpochs    map[string]uint64  `json:"write_epochs"`
	Commands       []string           `json:"commands"`
	Claims         []string           `json:"claims"`
	CommandResults []CommandResult    `json:"command_results"`
}

type stopPolicyEvidenceRevisionInput struct {
	Evidence             stopPolicyEvidenceInput `json:"evidence"`
	EvidenceEpoch        uint64                  `json:"evidence_epoch"`
	EvidenceSegmentCount uint64                  `json:"evidence_segment_count"`
	EvidenceSegmentHash  string                  `json:"evidence_segment_hash"`
	EvidenceOverflow     bool                    `json:"evidence_overflow"`
	MaterialEvents       uint64                  `json:"material_events"`
}

type gitDirtyFile struct {
	Path         string `json:"path"`
	WorktreeHash string `json:"worktree_hash"`
	IndexEntry   string `json:"index_entry"`
	Executable   bool   `json:"executable,omitempty"`
}

type stopPolicyGitSnapshot struct {
	Head       string
	Status     string
	StatusMode string
	StatusOK   bool
}

type stopPolicyCheckResult struct {
	Report       *runtime.CheckReport
	GitSnapshot  stopPolicyGitSnapshot
	TaskSnapshot stopTaskSnapshot
	// GitSnapshotCurrent records that GitSnapshot was observed after the last
	// repository work this attempt executed, so callers reuse it instead of
	// scanning the worktree again. Two observations with only reads between
	// them carry the same information as one.
	GitSnapshotCurrent bool
	GenerationHit      bool
}

// CompletionStateSnapshot is the read-only repository/session identity shared
// by the final completion gate and the latency-bounded Stop fingerprint. It
// deliberately contains hashes and normalized evidence, never raw report
// bytes, prompts, command output, or environment values.
type CompletionStateSnapshot struct {
	FormatVersion          string                  `json:"format_version"`
	RepoRoot               string                  `json:"repo_root"`
	Fingerprint            string                  `json:"fingerprint"`
	PolicyLockHash         string                  `json:"policy_lock_hash"`
	SessionID              string                  `json:"session_id,omitempty"`
	SessionEvidenceHash    string                  `json:"session_evidence_hash,omitempty"`
	SessionReportHash      string                  `json:"session_report_hash,omitempty"`
	SessionReportTrusted   bool                    `json:"session_report_trusted"`
	EvidenceEpoch          uint64                  `json:"evidence_epoch,omitempty"`
	EvidenceOverflow       bool                    `json:"evidence_overflow"`
	EvidenceOverflowReason string                  `json:"evidence_overflow_reason,omitempty"`
	EvidenceOverflowLimit  string                  `json:"evidence_overflow_limit,omitempty"`
	GitAvailable           bool                    `json:"git_available"`
	GitHead                string                  `json:"git_head,omitempty"`
	GitIndexHash           string                  `json:"git_index_hash,omitempty"`
	GitStatusMode          string                  `json:"git_status_mode,omitempty"`
	GitStatusOK            bool                    `json:"git_status_ok"`
	GitStatus              string                  `json:"git_status,omitempty"`
	WorktreeHash           string                  `json:"worktree_hash,omitempty"`
	WorktreeTrusted        bool                    `json:"worktree_trusted"`
	WorktreeMatchesIndex   bool                    `json:"worktree_matches_index"`
	DirtyPaths             []string                `json:"dirty_paths"`
	Inputs                 runtime.ExecutionInputs `json:"inputs"`

	// UnboundContent explains an untrusted worktree when one path causes it.
	UnboundContent string `json:"-"`
	// scanCache lets the closing observation of the same command skip work
	// whose inputs did not change.
	scanCache    *stopPolicyScanCache
	boundSession string
}

type completionStateFingerprintInput struct {
	Version                   string                     `json:"version"`
	StopPolicyFingerprint     stopPolicyFingerprintInput `json:"stop_policy_fingerprint"`
	CompletionInputs          runtime.ExecutionInputs    `json:"completion_inputs"`
	CompletionPolicyInputs    []policyInputIdentity      `json:"completion_policy_inputs,omitempty"`
	CompletionFreshness       []completionFreshnessState `json:"completion_freshness,omitempty"`
	AssuranceInputIdentity    string                     `json:"assurance_input_identity,omitempty"`
	SessionReportHash         string                     `json:"session_report_hash"`
	ExpectedSessionReportHash string                     `json:"expected_session_report_hash"`
	GitIndexHash              string                     `json:"git_index_hash,omitempty"`
	CommittedWrites           map[string]uint64          `json:"committed_writes,omitempty"`
}

type completionFreshnessState struct {
	Path        string `json:"path"`
	MaxAgeHours int    `json:"max_age_hours"`
	Expired     bool   `json:"expired"`
}

func checkStopPolicy(
	repoRoot string,
	state SessionState,
	evaluator *runtime.Evaluator,
	cache *StopDecisionCache,
	taskSnapshot *stopTaskSnapshot,
	loadedEvidence *stopLoadedEvidence,
) (stopPolicyCheckResult, error) {
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return stopPolicyCheckResult{}, err
	}
	if taskSnapshot == nil {
		captured, captureErr := captureStopTaskSnapshot(root)
		if captureErr != nil {
			return stopPolicyCheckResult{}, fmt.Errorf("capture TASK snapshot: %w", captureErr)
		}
		taskSnapshot = &captured
	}
	if loadedEvidence == nil {
		loadedEvidence = &stopLoadedEvidence{}
	}
	return withStopPolicyReportLock(root, state.SessionID, func() (stopPolicyCheckResult, error) {
		return runStopPolicyCheckLocked(root, state, evaluator, cache, *taskSnapshot, loadedEvidence)
	})
}

func runStopPolicyCheckLocked(
	repoRoot string,
	state SessionState,
	evaluator *runtime.Evaluator,
	cache *StopDecisionCache,
	taskSnapshot stopTaskSnapshot,
	loadedEvidence *stopLoadedEvidence,
) (stopPolicyCheckResult, error) {
	return runStopPolicyCheckLockedAttempt(repoRoot, state, evaluator, cache, taskSnapshot, loadedEvidence, 1)
}

func runStopPolicyCheckLockedAttempt(
	repoRoot string,
	state SessionState,
	evaluator *runtime.Evaluator,
	cache *StopDecisionCache,
	taskSnapshot stopTaskSnapshot,
	loadedEvidence *stopLoadedEvidence,
	stabilityRun int,
) (stopPolicyCheckResult, error) {
	scanCache := &stopPolicyScanCache{}
	currentState, initialEvidenceRevision, err := loadCurrentStopPolicyStateWithRevisionCacheAndLoaded(
		repoRoot, state.SessionID, cache, loadedEvidence,
	)
	if err != nil {
		return stopPolicyCheckResult{}, err
	}
	state = currentState
	if len(state.WritePaths) > 0 {
		scanCache.listIndexEarly(repoRoot)
	}
	scope := newSessionScope(repoRoot, state.SessionID)
	git := observeStopPolicyGit(repoRoot)
	if scope.known {
		// The writes this Stop judges depend on Git.
		observed := make(chan stopPolicyGitSnapshot, 1)
		snapshot := <-git
		state = scope.apply(state, snapshot, scanCache)
		observed <- snapshot
		git = observed
	}
	beforeSnapshot := captureStopPolicyBoundaryWithGit(
		stopCaptureBeforeEvaluation, repoRoot, state, initialEvidenceRevision, taskSnapshot, git, scanCache,
	)
	gitSnapshot := beforeSnapshot.Git
	if report, ok := cache.readStableReportWithSnapshot(repoRoot, state, taskSnapshot, gitSnapshot, scanCache, &beforeSnapshot); ok {
		current, _, loadErr := loadCurrentStopPolicyStateWithRevisionCacheAndLoaded(
			repoRoot, state.SessionID, cache, loadedEvidence,
		)
		if loadErr != nil {
			return stopPolicyCheckResult{}, loadErr
		}
		currentTask, captureErr := captureStopTaskSnapshot(repoRoot)
		if captureErr != nil {
			return stopPolicyCheckResult{}, fmt.Errorf("recapture TASK snapshot for generation cache: %w", captureErr)
		}
		// Only reads ran since gitSnapshot was observed.
		currentGit := gitSnapshot
		current = scope.apply(current, currentGit, scanCache)
		currentSnapshot := captureStopPolicyBoundarySnapshot(
			stopCaptureBeforeCachePublication, repoRoot, current, "", currentTask, currentGit, scanCache,
		)
		currentGeneration, generationOK := captureStopRepositoryGenerationWithIdentityAndScan(
			repoRoot, currentGit, currentSnapshot.PolicyDigest, currentSnapshot.PolicyCount,
			stopTaskSnapshotHash(currentTask), current.WritePaths, scanCache,
		)
		entry, entryOK := cache.entry(repoRoot, state.SessionID)
		if stopPolicyCacheBindingMatches(current, state) && generationOK && entryOK &&
			entry.generation == currentGeneration.Fingerprint {
			return stopPolicyCheckResult{
				Report: report, GitSnapshot: currentGit, TaskSnapshot: currentTask, GitSnapshotCurrent: true, GenerationHit: true,
			}, nil
		}
		cache.invalidate(repoRoot, state.SessionID)
		state = current
		taskSnapshot = currentTask
		gitSnapshot = currentGit
	}
	// Only a cacheable plan over a readable Git status can use the
	// fingerprint. Both conditions are cheap, while building the fingerprint
	// reads the Git index and hashes every dirty file.
	var fingerprintInput stopPolicyFingerprintInput
	cacheable := false
	fingerprint := ""
	if gitSnapshot.StatusOK && scanCache.get(repoRoot, sortedUniqueExact(state.WritePaths)).Cacheable {
		fingerprintInput = stopPolicyFingerprintInputForSnapshotWithScan(repoRoot, state, gitSnapshot, taskSnapshot, beforeSnapshot.generationCapture(), scanCache)
		cacheable = stopPolicyFingerprintCacheableWithScan(fingerprintInput, scanCache)
		fingerprint, err = hashStopPolicyFingerprintInputWithError(fingerprintInput)
		if err != nil {
			return stopPolicyCheckResult{}, fmt.Errorf("hash Stop fingerprint: %w", err)
		}
	}
	if cacheable && fingerprint != "" && state.StopPolicyFingerprint == fingerprint &&
		state.StopPolicyReportHash != "" && !stopPolicyReportExpired(state.StopPolicyExpiresAt) {
		report, reportHash, err := readLatestReport(repoRoot, state.SessionID)
		if err == nil && reportHash == state.StopPolicyReportHash {
			current, _, loadErr := loadCurrentStopPolicyStateWithRevisionCacheAndLoaded(
				repoRoot, state.SessionID, cache, loadedEvidence,
			)
			if loadErr != nil {
				return stopPolicyCheckResult{}, loadErr
			}
			currentTask, captureErr := captureStopTaskSnapshot(repoRoot)
			if captureErr != nil {
				return stopPolicyCheckResult{}, fmt.Errorf("recapture TASK snapshot for cached Stop: %w", captureErr)
			}
			// Only reads ran since gitSnapshot was observed.
			currentGit := gitSnapshot
			current = scope.apply(current, currentGit, scanCache)
			currentSnapshot := captureStopPolicyBoundarySnapshot(
				stopCaptureBeforeCachePublication, repoRoot, current, "", currentTask, currentGit, scanCache,
			)
			currentInput := stopPolicyFingerprintInputForSnapshotWithScan(
				repoRoot, current, currentGit, currentTask, currentSnapshot.generationCapture(), scanCache,
			)
			currentFingerprint, hashErr := hashStopPolicyFingerprintInputWithError(currentInput)
			if hashErr != nil {
				return stopPolicyCheckResult{}, fmt.Errorf("hash cached Stop fingerprint: %w", hashErr)
			}
			if stopPolicyCacheBindingMatches(current, state) &&
				stopPolicyFingerprintCacheableWithScan(currentInput, scanCache) &&
				currentFingerprint == fingerprint &&
				!stopPolicyReportExpired(current.StopPolicyExpiresAt) {
				if err := storeStopGenerationIfWorthwhileWithScan(cache, repoRoot, current, currentInput, scanCache); err != nil {
					return stopPolicyCheckResult{}, fmt.Errorf("store Stop generation: %w", err)
				}
				return stopPolicyCheckResult{Report: report, GitSnapshot: currentGit, TaskSnapshot: currentTask, GitSnapshotCurrent: true}, nil
			}
			cache.invalidate(repoRoot, state.SessionID)
			state = current
			taskSnapshot = currentTask
			gitSnapshot = currentGit
			fingerprintInput = currentInput
			cacheable = stopPolicyFingerprintCacheableWithScan(fingerprintInput, scanCache)
			fingerprint, err = hashStopPolicyFingerprintInputWithError(fingerprintInput)
			if err != nil {
				return stopPolicyCheckResult{}, fmt.Errorf("hash Stop fingerprint: %w", err)
			}
		}
	}

	scopedWritePaths := stopScopeWritePathsToUncommitted(repoRoot, state.WritePaths, stopPolicyGitSnapshot{
		Head:       gitSnapshot.Head,
		Status:     gitSnapshot.Status,
		StatusMode: gitSnapshot.StatusMode,
		StatusOK:   gitSnapshot.StatusOK,
	})
	claims, err := claimsForEvaluation(repoRoot, state)
	if err != nil {
		return stopPolicyCheckResult{}, err
	}
	inputs := executionInputs(state.ReadPaths, scopedWritePaths,
		filterWriteEpochs(state.WriteEpochs, scopedWritePaths), state.Commands, state.CommandResults, claims)
	inputs.CommittedWrites = committedWrites(repoRoot, state)
	inputs.GitPaths = pathSet(state.gitPaths)
	if gitSnapshot.StatusOK || gitMetadataPresent(repoRoot) {
		inputs.Challenges = newChallengeSource(repoRoot, state, claims, gitSnapshot, scanCache)
	}
	if len(scopedWritePaths)+len(inputs.CommittedWrites) > 0 {
		if err := bindCommandResults(repoRoot, &inputs, state, scope.judgedAt(state), gitSnapshot, scanCache); err != nil {
			return stopPolicyCheckResult{}, fmt.Errorf("bind command results to content: %w", err)
		}
	}
	report, err := runCheckAndSave(evaluator, repoRoot, state.SessionID, inputs)
	if err != nil {
		return stopPolicyCheckResult{}, err
	}
	reportHash, err := hashCheckReport(report)
	if err != nil {
		return stopPolicyCheckResult{}, fmt.Errorf("hash Stop policy report: %w", err)
	}
	// The evidence hash only binds cache metadata, which a plan that cannot be
	// cached never publishes.
	initialEvidenceHash := ""
	if cacheable {
		initialEvidenceHash, err = stopPolicyEvidenceHash(state)
		if err != nil {
			return stopPolicyCheckResult{}, fmt.Errorf("hash Stop evidence: %w", err)
		}
	}
	cacheInputsStable := false
	var postFingerprintInput stopPolicyFingerprintInput
	if cacheable && fingerprint != "" && reportHash != "" {
		postGit := observeStopPolicyGit(repoRoot)
		if currentTaskSnapshot, captureErr := captureStopTaskSnapshot(repoRoot); captureErr != nil {
			<-postGit
		} else {
			afterSnapshot := captureStopPolicyBoundaryWithGit(
				stopCaptureAfterEvaluation, repoRoot, state, initialEvidenceRevision, currentTaskSnapshot, postGit, scanCache,
			)
			postFingerprintInput = stopPolicyFingerprintInputForSnapshotWithScan(
				repoRoot, state, afterSnapshot.Git, afterSnapshot.Task, afterSnapshot.generationCapture(), scanCache,
			)
			postFingerprint, hashErr := hashStopPolicyFingerprintInputWithError(postFingerprintInput)
			if hashErr != nil {
				return stopPolicyCheckResult{}, fmt.Errorf("hash post-evaluation Stop fingerprint: %w", hashErr)
			}
			cacheInputsStable = stopPolicyFingerprintCacheableWithScan(postFingerprintInput, scanCache) &&
				postFingerprint == fingerprint &&
				scanCache.stable(repoRoot, state.WritePaths)
		}
	}
	cacheMetadataPublished := false
	evidenceStable := false
	var evidenceRevisionErr error
	completeEvaluatedState := state
	blocking := blockingViolations(report)
	// The stored report omits both live bindings. A later Stop may supply a
	// reason even when there was no recorded command result.
	needsReceipt := slices.ContainsFunc(blocking, func(v runtime.Violation) bool {
		return v.FailedCommand != "" || v.HandoffDigest != ""
	})
	if len(blocking) == 0 && !gitSnapshot.StatusOK && gitMetadataPresent(repoRoot) {
		// The recorded writes pass, but changes that no tool reported would pass
		// unseen.
		failure := strings.Fields(strings.TrimPrefix(gitSnapshot.Status, "error:"))
		return stopPolicyCheckResult{}, fmt.Errorf("%w: %s", errStopGitUnverified, strings.Join(failure, " "))
	}
	updated, err := mutateSessionStateResolved(repoRoot, state.SessionID, func(current SessionState) SessionState {
		current.ReportPath = sessionReportPath(repoRoot, state.SessionID)
		current.SavedReportHash = reportHash
		if len(blocking) == 0 {
			current.VerifiedEpoch = state.EvidenceEpoch
		}
		currentRevision, revisionErr := stopPolicyEvidenceRevision(current)
		if revisionErr != nil {
			evidenceRevisionErr = revisionErr
			return current
		}
		evidenceStable = currentRevision == initialEvidenceRevision
		if cacheInputsStable && evidenceStable && !needsReceipt {
			current.StopPolicyFingerprint = fingerprint
			current.StopPolicyEvidenceHash = initialEvidenceHash
			current.StopPolicyReportHash = reportHash
			current.StopPolicyExpiresAt = stopPolicyReportExpiry(
				repoRoot,
				scanCache.get(repoRoot, state.WritePaths).FreshFiles,
			)
			cacheMetadataPublished = true
		} else {
			clearStopPolicyCacheMetadata(&current)
		}
		return current
	})
	if err != nil {
		return stopPolicyCheckResult{}, fmt.Errorf("persist stop-policy cache metadata: %w", err)
	}
	if evidenceRevisionErr != nil {
		return stopPolicyCheckResult{}, fmt.Errorf("hash Stop evidence revision: %w", evidenceRevisionErr)
	}
	state = updated
	inputsChangedDuringEvaluation := cacheable && !cacheInputsStable
	if !evidenceStable || inputsChangedDuringEvaluation {
		cache.invalidate(repoRoot, state.SessionID)
		if stabilityRun >= maxStopPolicyStabilityRuns {
			return stopPolicyCheckResult{}, fmt.Errorf(
				"%w during %d consecutive policy evaluations",
				errStopInputsUnstable, maxStopPolicyStabilityRuns,
			)
		}
		current, loadErr := loadCurrentStopPolicyState(repoRoot, state.SessionID)
		if loadErr != nil {
			return stopPolicyCheckResult{}, loadErr
		}
		currentTask, captureErr := captureStopTaskSnapshot(repoRoot)
		if captureErr != nil {
			return stopPolicyCheckResult{}, fmt.Errorf("recapture TASK snapshot after unstable Stop: %w", captureErr)
		}
		return runStopPolicyCheckLockedAttempt(
			repoRoot, current, evaluator, cache, currentTask, loadedEvidence, stabilityRun+1,
		)
	}
	if len(blocking) == 0 {
		if err := scope.verified(); err != nil {
			return stopPolicyCheckResult{}, err
		}
	}
	if cacheMetadataPublished {
		completeEvaluatedState.StopPolicyFingerprint = updated.StopPolicyFingerprint
		completeEvaluatedState.StopPolicyEvidenceHash = updated.StopPolicyEvidenceHash
		completeEvaluatedState.StopPolicyReportHash = updated.StopPolicyReportHash
		completeEvaluatedState.StopPolicyExpiresAt = updated.StopPolicyExpiresAt
		completeEvaluatedState.ReportPath = updated.ReportPath
		completeEvaluatedState.SavedReportHash = updated.SavedReportHash
		if err := storeStopGenerationIfWorthwhileWithScan(cache, repoRoot, completeEvaluatedState, postFingerprintInput, scanCache); err != nil {
			return stopPolicyCheckResult{}, fmt.Errorf("store Stop generation: %w", err)
		}
	} else {
		cache.invalidate(repoRoot, state.SessionID)
	}
	// A stable post-evaluation observation equals gitSnapshot and follows the
	// evaluation's repository work; otherwise the caller must observe again.
	return stopPolicyCheckResult{Report: report, GitSnapshot: gitSnapshot, TaskSnapshot: taskSnapshot, GitSnapshotCurrent: cacheInputsStable}, nil
}

func loadCurrentStopPolicyState(repoRoot, sessionID string) (SessionState, error) {
	current, _, err := loadCurrentStopPolicyStateWithRevision(repoRoot, sessionID)
	return current, err
}

func loadCurrentStopPolicyStateWithRevision(repoRoot, sessionID string) (SessionState, string, error) {
	return loadCurrentStopPolicyStateWithRevisionAndCache(repoRoot, sessionID, nil)
}

func loadCurrentStopPolicyStateWithRevisionAndCache(repoRoot, sessionID string, cache *StopDecisionCache) (SessionState, string, error) {
	return loadCurrentStopPolicyStateWithRevisionCacheAndLoaded(repoRoot, sessionID, cache, nil)
}

func loadCurrentStopPolicyStateWithRevisionCacheAndLoaded(
	repoRoot, sessionID string,
	cache *StopDecisionCache,
	loadedEvidence *stopLoadedEvidence,
) (SessionState, string, error) {
	current, err := loadSessionStateWithLockResolved(repoRoot, sessionID)
	if err != nil {
		return SessionState{}, "", fmt.Errorf("reload session state for Stop revalidation: %w", err)
	}
	revision, err := stopPolicyEvidenceRevision(current)
	if err != nil {
		return SessionState{}, "", fmt.Errorf("hash Stop evidence revision: %w", err)
	}
	current, err = loadedEvidence.loadRevision(repoRoot, current, revision, cache)
	if err != nil {
		return SessionState{}, "", fmt.Errorf("reload evidence chain for Stop revalidation: %w", err)
	}
	if current.EvidenceOverflow {
		return SessionState{}, "", errors.New("session evidence overflowed during Stop evaluation")
	}
	return current, revision, nil
}

func stopPolicyCacheBindingMatches(current, expected SessionState) bool {
	currentEvidence, currentErr := stopPolicyEvidenceHash(current)
	expectedEvidence, expectedErr := stopPolicyEvidenceHash(expected)
	if currentErr != nil || expectedErr != nil {
		return false
	}
	return currentEvidence == expectedEvidence &&
		current.StopPolicyFingerprint == expected.StopPolicyFingerprint &&
		current.StopPolicyEvidenceHash == expected.StopPolicyEvidenceHash &&
		current.StopPolicyReportHash == expected.StopPolicyReportHash &&
		current.StopPolicyExpiresAt == expected.StopPolicyExpiresAt
}

func clearStopPolicyCacheMetadata(state *SessionState) {
	state.StopPolicyFingerprint = ""
	state.StopPolicyEvidenceHash = ""
	state.StopPolicyReportHash = ""
	state.StopPolicyExpiresAt = 0
}

func storeStopGenerationIfWorthwhileWithScan(
	cache *StopDecisionCache,
	root string,
	state SessionState,
	fingerprintInput stopPolicyFingerprintInput,
	scanCache *stopPolicyScanCache,
) error {
	var metrics *stopPolicyAttemptMetrics
	if scanCache != nil {
		metrics = &scanCache.metrics
	}
	if cache == nil || !stopPolicyFingerprintCacheableWithScan(fingerprintInput, scanCache) ||
		!stopGenerationWorthwhileWithMetrics(root, fingerprintInput.GitDirtyFiles, metrics) {
		cache.invalidate(root, state.SessionID)
		return nil
	}
	taskBefore, err := captureStopTaskSnapshot(root)
	if err != nil {
		cache.invalidate(root, state.SessionID)
		return nil
	}
	gitBefore := stopPolicyGitSnapshotFor(root)
	revision, err := stopPolicyEvidenceRevision(state)
	if err != nil {
		cache.invalidate(root, state.SessionID)
		return fmt.Errorf("hash Stop evidence revision: %w", err)
	}
	publicationSnapshot := captureStopPolicyBoundarySnapshot(
		stopCaptureBeforeCachePublication, root, state, revision, taskBefore, gitBefore, scanCache,
	)
	generationBefore, ok := captureStopRepositoryGenerationWithIdentityAndScan(
		root, publicationSnapshot.Git, publicationSnapshot.PolicyDigest, publicationSnapshot.PolicyCount,
		stopTaskSnapshotHash(publicationSnapshot.Task), state.WritePaths, scanCache,
	)
	if !ok {
		cache.invalidate(root, state.SessionID)
		return nil
	}
	currentInput := stopPolicyFingerprintInputForSnapshotWithScan(
		root, state, publicationSnapshot.Git, publicationSnapshot.Task, publicationSnapshot.generationCapture(), scanCache,
	)
	currentFingerprint, err := hashStopPolicyFingerprintInputWithError(currentInput)
	if err != nil {
		cache.invalidate(root, state.SessionID)
		return fmt.Errorf("hash Stop fingerprint: %w", err)
	}
	if !stopPolicyFingerprintCacheableWithScan(currentInput, scanCache) || currentFingerprint != state.StopPolicyFingerprint {
		cache.invalidate(root, state.SessionID)
		return nil
	}
	taskAfter, err := captureStopTaskSnapshot(root)
	if err != nil {
		cache.invalidate(root, state.SessionID)
		return nil
	}
	gitAfter := stopPolicyGitSnapshotFor(root)
	generationAfter, ok := captureStopRepositoryGenerationWithScan(root, gitAfter, taskAfter, state.WritePaths, scanCache)
	if !ok || generationBefore.Fingerprint != generationAfter.Fingerprint || !scanCache.stable(root, state.WritePaths) {
		cache.invalidate(root, state.SessionID)
		return nil
	}
	return cache.store(root, state, generationAfter.Fingerprint)
}

func filterWriteEpochs(epochs map[string]uint64, paths []string) map[string]uint64 {
	out := make(map[string]uint64, len(paths))
	for _, path := range paths {
		if epoch := epochs[path]; epoch > 0 {
			out[path] = epoch
		}
	}
	return out
}

// committedWrites maps the recorded writes a commit already contains to their
// epochs. Only a test of that content still has to answer for them.
func committedWrites(root string, state SessionState) map[string]uint64 {
	if len(state.committedPaths) == 0 {
		return nil
	}
	writes := make(map[string]uint64, len(state.committedPaths))
	for index, path := range repositoryRelativePaths(root, state.committedPaths) {
		writes[path] = max(writes[path], state.WriteEpochs[state.committedPaths[index]])
	}
	return writes
}

// stopScopeWritePathsToUncommitted intersects this session's recorded writes
// with the exact Git status snapshot already used by the Stop fingerprint.
// A clean committed path was gated at commit time and no longer needs to
// trigger stop-time batch rules. If Git status or path normalization cannot be
// trusted, the original path is retained so scoping always fails closed.
func stopScopeWritePathsToUncommitted(repoRoot string, writePaths []string, snapshot stopPolicyGitSnapshot) []string {
	if len(writePaths) == 0 {
		return writePaths
	}
	if !snapshot.StatusOK {
		return writePaths
	}
	dirty := map[string]struct{}{}
	for _, path := range dirtyPathsFromStatus(snapshot.Status) {
		dirty[path] = struct{}{}
	}
	if len(dirty) == 0 {
		return nil
	}
	out := make([]string, 0, len(writePaths))
	scope := stopRepoPaths{repoRoot: repoRoot, prospective: pathidentity.NewProspectiveResolver()}
	_ = scope.prospective.WithConfirmedSpellings(func() error {
		for _, writePath := range writePaths {
			if _, named := dirty[writePath]; named {
				// Git reported it in the spelling of its index.
				out = append(out, writePath)
				continue
			}
			rel := scope.relPosix(writePath)
			if rel == "" || stopPathDirtyOrUnderDirtyDir(rel, dirty) {
				out = append(out, writePath)
			}
		}
		return nil
	})
	return out
}

func stopPathDirtyOrUnderDirtyDir(rel string, dirty map[string]struct{}) bool {
	listed := func(name string) bool {
		_, found := dirty[name]
		return found
	}
	for index, letter := range rel {
		// Git names an untracked directory with a slash. Without one it names a
		// submodule, or a file that a directory replaced.
		if letter == '/' && (listed(rel[:index+1]) || listed(rel[:index])) {
			return true
		}
	}
	return listed(rel) || listed(rel+"/")
}

// stopRepoPaths resolves the repository root once and every write path of a
// batch through one prospective resolver.
type stopRepoPaths struct {
	repoRoot    string
	root        string
	rootErr     error
	rootDone    bool
	prospective *pathidentity.ProspectiveResolver
}

// relPosix spells a recorded path as Git does. A relative path that names a link
// is that link, because Git reports its own changes; every other link on the way
// is followed.
func (scope *stopRepoPaths) relPosix(raw string) string {
	if raw == "" {
		return ""
	}
	if !scope.rootDone {
		scope.root, scope.rootErr = pathidentity.ResolveExisting(scope.repoRoot)
		scope.rootDone = true
	}
	if scope.rootErr != nil {
		return ""
	}
	path, link := filepath.FromSlash(raw), ""
	if !filepath.IsAbs(path) {
		path = filepath.Join(scope.repoRoot, path)
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			path, link = filepath.Dir(path), filepath.Base(path)
		}
	}
	resolved, err := scope.prospective.Resolve(filepath.Clean(path))
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(scope.root, filepath.Join(resolved, link))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return pathidentity.CanonicalSpelling(filepath.ToSlash(rel))
}

func cachedCleanStopPolicyResultForEvidenceAndSnapshot(
	repoRoot string,
	state SessionState,
	evidenceHash string,
	taskSnapshot stopTaskSnapshot,
	gitSnapshot stopPolicyGitSnapshot,
) (stopPolicyCheckResult, bool) {
	scanCache := &stopPolicyScanCache{}
	if evidenceHash == "" || state.StopPolicyEvidenceHash != evidenceHash || state.StopPolicyReportHash == "" {
		return stopPolicyCheckResult{}, false
	}
	fingerprintInput := stopPolicyFingerprintInputForSnapshotWithScan(
		repoRoot, state, gitSnapshot, taskSnapshot, stopGenerationCapture{}, scanCache,
	)
	if !stopPolicyFingerprintCacheableWithScan(fingerprintInput, scanCache) {
		return stopPolicyCheckResult{}, false
	}
	currentFingerprint, err := hashStopPolicyFingerprintInputWithError(fingerprintInput)
	if err != nil || currentFingerprint == "" || currentFingerprint != state.StopPolicyFingerprint {
		return stopPolicyCheckResult{}, false
	}
	report, reportHash, err := readLatestReport(repoRoot, state.SessionID)
	if err != nil || reportHash != state.StopPolicyReportHash {
		return stopPolicyCheckResult{}, false
	}
	if len(blockingViolations(report)) != 0 {
		return stopPolicyCheckResult{}, false
	}
	current, err := loadCurrentStopPolicyState(repoRoot, state.SessionID)
	if err != nil || !stopPolicyCacheBindingMatches(current, state) {
		return stopPolicyCheckResult{}, false
	}
	currentTask, err := captureStopTaskSnapshot(repoRoot)
	if err != nil {
		return stopPolicyCheckResult{}, false
	}
	// Only reads ran since gitSnapshot was observed.
	currentGit := gitSnapshot
	currentInput := stopPolicyFingerprintInputForSnapshotWithScan(
		repoRoot, current, currentGit, currentTask, stopGenerationCapture{}, scanCache,
	)
	currentFingerprint, err = hashStopPolicyFingerprintInputWithError(currentInput)
	if err != nil || !stopPolicyFingerprintCacheableWithScan(currentInput, scanCache) || currentFingerprint != current.StopPolicyFingerprint ||
		stopPolicyReportExpired(current.StopPolicyExpiresAt) || !scanCache.stable(repoRoot, current.WritePaths) {
		return stopPolicyCheckResult{}, false
	}
	return stopPolicyCheckResult{Report: report, GitSnapshot: currentGit, TaskSnapshot: currentTask, GitSnapshotCurrent: true}, true
}

func cachedCleanStopPolicyReportForEvidenceWithCache(
	repoRoot string,
	state SessionState,
	evidenceHash string,
	cache *StopDecisionCache,
	taskSnapshot stopTaskSnapshot,
) (stopPolicyCheckResult, bool) {
	if evidenceHash == "" || state.StopPolicyEvidenceHash != evidenceHash || state.StopPolicyReportHash == "" {
		return stopPolicyCheckResult{}, false
	}
	root := repoRoot
	if state.RepoRoot != "" {
		root = state.RepoRoot
	}
	gitSnapshot := stopPolicyGitSnapshotFor(root)
	scanCache := &stopPolicyScanCache{}
	entry, generationAvailable := cache.entry(root, state.SessionID)
	if generationAvailable && entry.evidenceHash == evidenceHash &&
		entry.fingerprint == state.StopPolicyFingerprint && entry.reportHash == state.StopPolicyReportHash {
		report, ok := cache.readStableReport(root, state, taskSnapshot, gitSnapshot, scanCache)
		if ok && len(blockingViolations(report)) == 0 {
			current, loadErr := loadCurrentStopPolicyState(root, state.SessionID)
			currentTask, taskErr := captureStopTaskSnapshot(root)
			// Only reads ran since gitSnapshot was observed.
			currentGit := gitSnapshot
			currentGeneration, generationOK := captureStopRepositoryGenerationWithScan(
				root, currentGit, currentTask, current.WritePaths, scanCache,
			)
			if loadErr == nil && taskErr == nil && generationOK &&
				stopPolicyCacheBindingMatches(current, state) &&
				currentGeneration.Fingerprint == entry.generation {
				return stopPolicyCheckResult{Report: report, GitSnapshot: currentGit, TaskSnapshot: currentTask, GitSnapshotCurrent: true, GenerationHit: true}, true
			}
			cache.invalidate(root, state.SessionID)
		}
	}
	return cachedCleanStopPolicyResultForEvidenceAndSnapshot(root, state, evidenceHash, taskSnapshot, gitSnapshot)
}

func withStopPolicyReportLock(repoRoot, sessionID string, fn func() (stopPolicyCheckResult, error)) (stopPolicyCheckResult, error) {
	if err := validateSessionID(sessionID); err != nil {
		return stopPolicyCheckResult{}, err
	}
	lockPath := filepath.Join(projectDir(repoRoot), "locks", sessionFileKey(sessionID)+".stop-policy.lock")
	file, unlock, err := lockStateFile(lockPath, "stop-policy")
	if err != nil {
		return stopPolicyCheckResult{}, err
	}
	result, fnErr := fn()
	unlockErr := unlock()
	closeErr := file.Close()
	if err := errors.Join(fnErr, wrapOperationError("unlock stop-policy report", unlockErr), wrapOperationError("close stop-policy lock", closeErr)); err != nil {
		return stopPolicyCheckResult{}, err
	}
	return result, nil
}
