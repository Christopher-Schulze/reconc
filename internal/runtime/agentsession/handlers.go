package agentsession

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/shellcommand"
)

// Result is what one handler returns to the CLI wrapper: an exit
// code, optional stdout (JSON control response to the agent),
// optional stderr (human-readable explanation).
//
// Per the threat model:
//   - PreToolUse / Stop use Stdout = JSON control-response payload
//     so Claude Code renders the block reason in its UI.
//   - Post* handlers use Stdout for additionalContext warnings.
//   - Stderr is for human log consumption; not parsed by the agent.
type Result struct {
	ExitCode int
	Stdout   string
	Stderr   string
	// Err records an internal failure that prevented a trustworthy hook
	// response or identity from being produced. The CLI treats it as
	// fail-closed even when the route is configured fail-open.
	Err error
	// Notice is a line for the person at the end of a session. Stderr repeats
	// it for hosts without a message field.
	Notice        string
	decisionClass preDecisionResultClass
}

func resultWithPolicyDecision(result Result, reports ...*runtime.CheckReport) Result {
	if len(reports) == 0 {
		return result
	}
	hasBlock := false
	for _, report := range reports {
		if report == nil || !report.CacheableDecision() || report.Decision == runtime.DecisionWarn {
			return result
		}
		hasBlock = hasBlock || report.Decision == runtime.DecisionBlock
	}
	switch result.ExitCode {
	case 0:
		if !hasBlock {
			result.decisionClass = preDecisionResultPass
		}
	case 2:
		if hasBlock {
			result.decisionClass = preDecisionResultBlock
		}
	}
	return result
}

func resultWithHookJSON(result Result, payload interface{}) Result {
	body, err := json.Marshal(payload)
	if err != nil {
		return resultWithEncodingError(result, fmt.Errorf("marshal hook control response: %w", err))
	}
	result.Stdout = string(body)
	return result
}

func resultWithEncodingError(result Result, err error) Result {
	result.Err = err
	result.ExitCode = 2
	result.Stdout = ""
	if result.Stderr == "" {
		result.Stderr = "reconc hook encoding failure: " + err.Error()
	}
	return result
}

// BlockingModes are the Mode values that cause a pre-/stop-hook to
// actually refuse the action.
var blockingModes = map[policy.Mode]struct{}{
	policy.ModeBlock: {},
	policy.ModeFix:   {},
}

// preWriteBlockKinds are the subset of rule kinds that are meaningful
// to enforce at PreToolUse time (before a file is actually written).
// Composite selection and phase semantics belong to the runtime plan;
// this map only preserves its blocking violations in the adapter response.
var preWriteBlockKinds = map[policy.Kind]struct{}{
	policy.KindDenyWrite:   {},
	policy.KindRequireRead: {},
	policy.KindAllOf:       {},
	policy.KindAnyOf:       {},
	policy.KindNot:         {},
}

// preCommandBlockKinds are the policy rules whose effect must happen before a
// shell command executes. Evidence-requiring command rules stay at Stop; a
// forbid_command rule is a prevention control and therefore belongs here.
var preCommandBlockKinds = map[policy.Kind]struct{}{
	policy.KindForbidCommand: {},
	policy.KindAllOf:         {},
	policy.KindAnyOf:         {},
	policy.KindNot:           {},
}

// RunSessionStart opens, continues, or succeeds a session, depending on the
// source the host reports. The handler reports errors;
// the central route registry converts them to success for fail-open
// SessionStart integrations so a state failure cannot wedge the host session.
func RunSessionStart(repoRoot string, payloadBytes []byte) Result {
	root, err := ResolveRepoRootRef(repoRoot)
	if err != nil {
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook: session root: %s", err)}
	}
	return runSessionStartResolved(root.path, payloadBytes, "", runtime.NewEvaluator())
}

func runSessionStartResolved(root string, payloadBytes []byte, runtimeName string, evaluator *runtime.Evaluator) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook: %s", err)}
	}
	if runtimeName == "" {
		runtimeName = runtimeFromPayload(payload)
	}
	source, _ := payload.Raw["source"].(string)
	warning, err := startSession(root, payload.SessionID, runtimeName, source)
	if err != nil {
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook: session init: %s", err)}
	}
	warnings := []string{}
	if warning != "" {
		warnings = append(warnings, warning)
	}
	if warning := retentionWarning(routineRetention(root, payload.SessionID)); warning != "" {
		warnings = append(warnings, warning)
	}
	result := Result{ExitCode: 0, Stderr: strings.Join(warnings, "; ")}
	if note := startNotes(root, runtimeName, evaluator); note != "" {
		if result.Stdout, err = contextOutput("SessionStart", note); err != nil {
			return resultWithEncodingError(result, err)
		}
	}
	return result
}

func runtimeFromPayload(payload *HookPayload) string {
	if payload != nil && payload.Raw != nil {
		for _, key := range []string{"reconc_runtime", "runtime", "agent_runtime"} {
			if value, ok := payload.Raw[key].(string); ok && strings.TrimSpace(value) != "" {
				return normalizeRuntimeName(value)
			}
		}
	}
	return normalizeRuntimeName(os.Getenv(reconcHookRuntimeEnv))
}

func normalizeRuntimeName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "copilot" || value == "github-copilot" || strings.HasPrefix(value, "copilot-") || strings.HasPrefix(value, "github-copilot-") {
		return "github-copilot"
	}
	for _, prefix := range []string{"cursor-", "codex-", "claude-", "opencode-", "devin-", "antigravity-", "kilo-", "grok-", "omp-", "dsh-", "pi-", "zcode-"} {
		if strings.HasPrefix(value, prefix) {
			return strings.TrimSuffix(prefix, "-")
		}
	}
	return value
}

func runPassiveEventResolved(root string, payloadBytes []byte) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (passive, warn): %s", err)}
	}
	_, result := observePassiveEvent(root, payload)
	return result
}

// observePassiveEvent validates the state of the event's session and returns
// it, or nil when the session has none.
func observePassiveEvent(root string, payload *HookPayload) (*SessionState, Result) {
	state, err := observeSessionStateResolved(root, payload.SessionID)
	if err == nil {
		err = recordOMPUserPythonObservationResolved(root, payload)
	}
	if err != nil {
		return nil, Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (passive, warn): %s", err)}
	}
	return state, Result{ExitCode: 0}
}

func logRunStopDecision(repoRoot, branch string, payload *HookPayload, runtime string, before, after repositoryRunState, policyBlocked bool, violationCount int) error {
	return appendRunStopDecision(repoRoot, branch, payload, runtime, before, after, policyBlocked, violationCount)
}

func appendRunStopDecision(repoRoot, branch string, payload *HookPayload, runtime string, before, after repositoryRunState, policyBlocked bool, violationCount int) error {
	return appendRunDecisionResolved(repoRoot, RunDecision{
		Event:                      "stop",
		Branch:                     branch,
		Runtime:                    strings.TrimSpace(runtime),
		SessionID:                  sessionIDFromPayload(payload),
		EnabledBefore:              before.Enabled,
		EnabledAfter:               after.Enabled,
		DisabledReasonBefore:       before.DisabledReason.String(),
		DisabledReasonAfter:        after.DisabledReason.String(),
		AwaitingContinuationBefore: before.AwaitingContinuation,
		AwaitingContinuationAfter:  after.AwaitingContinuation,
		StopHookActive:             payload != nil && payload.StopHookActive,
		PolicyBlocked:              policyBlocked,
		ViolationCount:             violationCount,
	})
}

func logRunContinuationDecision(repoRoot, branch string, payload *HookPayload, runtime string, before, after repositoryRunState, nudges int, strict bool) error {
	return appendRunDecisionResolved(repoRoot, RunDecision{
		Event: "stop", Branch: branch, Runtime: strings.TrimSpace(runtime),
		SessionID:     sessionIDFromPayload(payload),
		EnabledBefore: before.Enabled, EnabledAfter: after.Enabled,
		DisabledReasonBefore: before.DisabledReason.String(), DisabledReasonAfter: after.DisabledReason.String(),
		AwaitingContinuationBefore: before.AwaitingContinuation, AwaitingContinuationAfter: after.AwaitingContinuation,
		StopHookActive:   payload != nil && payload.StopHookActive,
		NoProgressNudges: nudges, StrictContinuation: strict,
	})
}

func runPreToolUseResolved(
	root string,
	payloadBytes []byte,
	evaluator *runtime.Evaluator,
	stopCache *StopDecisionCache,
) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		// Fail-closed per threat model.
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): %s", err)}
	}
	return runPreToolUseParsed(root, payload, evaluator, gitAliasSnapshot{}, stopCache)
}

func runPreToolUseParsed(
	root string,
	payload *HookPayload,
	evaluator *runtime.Evaluator,
	aliasSnapshot gitAliasSnapshot,
	stopCache *StopDecisionCache,
) Result {
	if payload == nil {
		return Result{ExitCode: 2, Stderr: "reconc hook (pre): parsed payload is unavailable"}
	}
	if decision, paused := pausedPreToolDecision(root, payload); paused {
		return decision
	}
	decision := evaluatePreToolUseParsed(root, payload, evaluator, aliasSnapshot, stopCache)
	if decision.ExitCode == 0 {
		observeCommandStart(root, payload, evaluator)
	}
	return decision
}

// evaluatePreToolUseParsed is the pre-tool policy evaluation for a payload
// whose caller has already applied the operator pause.
func evaluatePreToolUseParsed(
	root string,
	payload *HookPayload,
	evaluator *runtime.Evaluator,
	aliasSnapshot gitAliasSnapshot,
	stopCache *StopDecisionCache,
) Result {
	if payload.IsCommandTool() {
		var policyReports []*runtime.CheckReport
		if strings.TrimSpace(payload.Command()) == "" {
			return Result{ExitCode: 2, Stderr: "reconc hook (pre): command tool payload has no parseable command; refusing to pass an unsupported write surface through the gate"}
		}
		if reason := forbiddenShellCommandReasonInRepoWithAliasSnapshot(root, payload.Command(), aliasSnapshot); reason != "" {
			return Result{ExitCode: 2, Stderr: reason, decisionClass: preDecisionResultBlock}
		}
		if reason := operatorOnlyCommandReason(payload.Command()); reason != "" {
			return Result{ExitCode: 2, Stderr: reason, decisionClass: preDecisionResultBlock}
		}
		state, err := ensureSessionStateResolved(root, payload.SessionID)
		if err != nil {
			return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): %s", err)}
		}
		if state.EvidenceOverflow {
			// A tainted session must still be able to diagnose itself.
			if isSelfAdministrationCommand(root, payload.Command()) {
				return Result{ExitCode: 0}
			}
			return Result{ExitCode: 2, Stderr: evidenceOverflowMessage(state)}
		}
		state, err = loadCompleteSessionEvidenceWithCache(root, state, stopCache)
		if err != nil {
			return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): load evidence chain: %s", err)}
		}
		claims, err := claimsForEvaluation(root, state)
		if err != nil {
			return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): %s", err)}
		}
		declaredWrites, declared, declaredErr := commandWritePaths(payload)
		if declaredErr != nil {
			return Result{ExitCode: 2, Stderr: "reconc hook (pre): command write declaration: " + declaredErr.Error()}
		}
		trialState := state
		var normalizedWrites runtime.ExecutionInputs
		if declared {
			var normalizeErr error
			normalizedWrites, normalizeErr = runtime.NormalizeReplayInputs(root, runtime.ExecutionInputs{WritePaths: declaredWrites})
			if normalizeErr != nil {
				return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): normalize command write paths: %s", normalizeErr)}
			}
			trialState.WritePaths = append(append([]string(nil), state.WritePaths...), normalizedWrites.WritePaths...)
		}
		// Literal shell write targets meet write policy before execution, as
		// Edit and Write calls do.
		literalWrites := literalCommandWritePaths(root, payload)
		commandWrites := slices.Concat(normalizedWrites.WritePaths, literalWrites)
		if len(literalWrites) > 0 {
			trialState.WritePaths = append(append([]string(nil), trialState.WritePaths...), literalWrites...)
		}
		paths := pathidentity.NewProspectiveResolver()
		report, err := runPreCommandPolicyCheck(evaluator, paths, root, trialState, commandWrites, payload.Command())
		if err != nil {
			// A stale lockfile or an invalid source blocks every gated command,
			// including the refresh that repairs it. Admitting the repair is what
			// keeps this fail-closed instead of sealed shut.
			if (isLockfileError(err) || isPolicySourceError(err)) &&
				(isLockfileRepairCommand(root, payload.Command()) || isSelfAdministrationCommand(root, payload.Command())) {
				return Result{ExitCode: 0}
			}
			if isLockfileError(err) {
				return Result{ExitCode: 2, Stderr: lockfileBlockMessage("pre", err)}
			}
			return Result{ExitCode: 2, Stderr: preCheckFailureMessage("pre", "command check", err)}
		}
		violations := blockingViolationsForKinds(report, preCommandBlockKinds)
		policyReports = append(policyReports, report)
		if len(violations) > 0 {
			return resultWithPolicyDecision(Result{ExitCode: 2, Stderr: firstLinesForViolations(violations, "reconc blocked this command before execution.")}, policyReports...)
		}
		if len(literalWrites) > 0 && !declared {
			writeReport, writeErr := runPreWritePolicyCheck(evaluator, paths, root, state.ReadPaths, trialState.WritePaths, commandWrites, state.WriteEpochs, state.Commands, state.CommandResults, claims)
			if writeErr != nil {
				return Result{ExitCode: 2, Stderr: preCheckFailureMessage("pre", "command write check", writeErr)}
			}
			writeViolations := preWriteBlockingViolations(writeReport)
			policyReports = append(policyReports, writeReport)
			if len(writeViolations) > 0 {
				return resultWithPolicyDecision(Result{ExitCode: 2, Stderr: firstLinesForViolations(writeViolations, "reconc blocked this command's repository write before execution.")}, policyReports...)
			}
		}
		if declared || commandMayWriteRepository(payload.Command()) {
			compiled, _, compiledErr := evaluator.CurrentCompiledPolicyEvaluator(root)
			if compiledErr != nil {
				return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): resolve authority policy for command write: %s", compiledErr)}
			}
			hasBoundRules := compiled.HasBoundApprovalRules()
			if hasBoundRules && !declared {
				return Result{ExitCode: 2, Stderr: "reconc hook (pre): " + undeclaredCommandWriteCapabilityMessage}
			}
			boundRuleIDs, boundErr := compiled.BoundApprovalRuleIDs(root, normalizedWrites.WritePaths)
			if boundErr != nil {
				return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): resolve bound authority approval: %s", boundErr)}
			}
			if staleErr := rejectStaleNativeApprovalEnvelope(payload, boundRuleIDs); staleErr != nil {
				return Result{ExitCode: 2, Stderr: "reconc hook (pre): " + staleErr.Error()}
			}
			if declared {
				writeReport, writeErr := runPreWritePolicyCheck(evaluator, paths, root, state.ReadPaths, trialState.WritePaths, commandWrites, state.WriteEpochs, state.Commands, state.CommandResults, claims)
				if writeErr != nil {
					return Result{ExitCode: 2, Stderr: preCheckFailureMessage("pre", "command write check", writeErr)}
				}
				writeViolations := preWriteBlockingViolations(writeReport)
				policyReports = append(policyReports, writeReport)
				if len(writeViolations) > 0 {
					return resultWithPolicyDecision(Result{ExitCode: 2, Stderr: firstLinesForViolations(writeViolations, "reconc blocked this command's repository write before execution.")}, policyReports...)
				}
				if len(boundRuleIDs) > 0 {
					if err := verifyAndConsumeNativeApproval(root, payload, state, declaredWrites, boundRuleIDs, evaluator); err != nil {
						return Result{ExitCode: 2, Stderr: "reconc hook (pre): " + err.Error()}
					}
				}
			}
		}
		return resultWithPolicyDecision(Result{ExitCode: 0}, policyReports...)
	}
	if !payload.IsWriteTool() {
		return Result{ExitCode: 0}
	}
	pendingWrites := payload.FilePathsIn(root)
	if len(pendingWrites) == 0 {
		// Write tools with no extractable paths mean envelope drift or an
		// unsupported path shape. Passing them through would silently ungate
		// deny_write / require_read. Fail closed for every write tool name,
		// not only apply_patch.
		if payload.ToolName == "apply_patch" && payload.Command() != "" {
			return Result{ExitCode: 2, Stderr: "reconc hook (pre): apply_patch payload contains no parseable file operations; refusing to pass an unparseable write through the gate"}
		}
		return Result{ExitCode: 2, Stderr: "reconc hook (pre): write tool payload has no extractable file paths; refusing to pass an unparseable write through the gate"}
	}
	// Agent persistent-memory writes (~/.claude/projects/<p>/memory/**) are
	// harness runtime state, not repository writes: they are excluded from the
	// repo write policy instead of being denied as boundary escapes.
	pendingWrites = withoutAgentMemoryPaths(root, pendingWrites)
	if len(pendingWrites) == 0 {
		return Result{ExitCode: 0}
	}
	if len(pendingWrites) > maxPathEvidenceItems {
		// After the write its evidence could no longer be kept.
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): one edit of %d files is more than the %d that can be recorded; split it into smaller ones", len(pendingWrites), maxPathEvidenceItems)}
	}
	state, err := ensureSessionStateResolved(root, payload.SessionID)
	if err != nil {
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): %s", err)}
	}
	if state.EvidenceOverflow {
		return Result{ExitCode: 2, Stderr: evidenceOverflowMessage(state)}
	}
	state, err = loadCompleteSessionEvidenceWithCache(root, state, stopCache)
	if err != nil {
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): load evidence chain: %s", err)}
	}
	claims, err := claimsForEvaluation(root, state)
	if err != nil {
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): %s", err)}
	}
	trialWrites := append([]string{}, state.WritePaths...)
	trialWrites = append(trialWrites, pendingWrites...)
	report, err := runPreWritePolicyCheck(evaluator, nil, root, state.ReadPaths, trialWrites, pendingWrites,
		state.WriteEpochs, state.Commands, state.CommandResults, claims)
	if err != nil {
		if (isLockfileError(err) || isPolicySourceError(err)) && runtime.AdmitsPolicySourceWrites(root, state.ReadPaths, pendingWrites) {
			return Result{ExitCode: 0}
		}
		if isLockfileError(err) {
			// Other writes stay blocked: a write authorized by an unreadable
			// policy is exactly what this gate exists to prevent. The message
			// names a reachable repair instead of one the gate refuses.
			return Result{ExitCode: 2, Stderr: lockfileBlockMessage("pre", err)}
		}
		return Result{ExitCode: 2, Stderr: preCheckFailureMessage("pre", "check", err)}
	}
	violations := preWriteBlockingViolations(report)
	normalizedPending, normalizeErr := runtime.NormalizeReplayInputs(root, runtime.ExecutionInputs{WritePaths: pendingWrites})
	if normalizeErr != nil {
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): normalize proposed writes: %s", normalizeErr)}
	}
	boundRuleIDs, boundErr := boundApprovalRuleIDs(evaluator, root, normalizedPending.WritePaths)
	if boundErr != nil {
		return Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (pre): resolve bound authority approval: %s", boundErr)}
	}
	if staleErr := rejectStaleNativeApprovalEnvelope(payload, boundRuleIDs); staleErr != nil {
		return Result{ExitCode: 2, Stderr: "reconc hook (pre): " + staleErr.Error()}
	}
	if len(boundRuleIDs) > 0 {
		// A receipt satisfies only the reserved approval claim. Composite
		// violations can also contain deny_write or other blocking checks;
		// filtering the parent rule by ID would let a receipt bypass those
		// independent checks.
		if len(violations) == 0 {
			if err := verifyAndConsumeNativeApproval(root, payload, state, pendingWrites, boundRuleIDs, evaluator); err != nil {
				return Result{ExitCode: 2, Stderr: "reconc hook (pre): " + err.Error()}
			}
		} else {
			return resultWithPolicyDecision(Result{
				ExitCode: 2,
				Stderr: firstLinesForViolations(violations,
					"reconc blocked this file modification before execution."),
			}, report)
		}
	}
	if len(violations) == 0 {
		return resultWithPolicyDecision(Result{ExitCode: 0}, report)
	}
	return resultWithPolicyDecision(Result{
		ExitCode: 2,
		Stderr: firstLinesForViolations(violations,
			"reconc blocked this file modification before execution."),
	}, report)
}

func runPostToolUseResolved(root string, payloadBytes []byte) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		// Fail-open on parse errors for observation-only events.
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (post, warn): %s", err)}
	}
	return runPostToolUseParsed(root, payload)
}

func runPostToolUseParsed(root string, payload *HookPayload) Result {
	outcome := hostCommandOutcome(payload)
	if outcome == runtime.CommandOutcomeFailure {
		return runPostToolUseFailureParsed(root, payload)
	}
	binding, bindingErr := finishCommandObservation(root, payload, outcome)
	var recordErr error
	updated, err := mutateSessionStateResolved(root, payload.SessionID, func(state SessionState) SessionState {
		updated, err := recordToolUse(state, payload, outcome, binding)
		recordErr = err
		return updated
	})
	if err != nil {
		return lostToolResult(root, payload, false, err)
	}
	if recordErr != nil {
		return resultWithEncodingError(Result{}, recordErr)
	}
	if updated.EvidenceOverflow {
		return Result{ExitCode: 0, Stderr: evidenceOverflowMessage(updated)}
	}
	if bindingErr != nil {
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (post, warn): bind command to content: %s", bindingErr)}
	}
	return Result{ExitCode: 0}
}

func runPostToolUseFailureResolved(root string, payloadBytes []byte) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (post-fail, warn): %s", err)}
	}
	return runPostToolUseFailureParsed(root, payload)
}

func runPostToolUseFailureParsed(root string, payload *HookPayload) Result {
	outcome := runtime.CommandOutcomeFailure
	if missingWrapper(payload) {
		outcome = commandUnfinished
	}
	binding, bindingErr := finishCommandObservation(root, payload, outcome)
	var recordErr error
	updated, err := mutateSessionStateResolved(root, payload.SessionID, func(state SessionState) SessionState {
		if outcome == commandUnfinished {
			return state
		}
		updated, err := recordToolFailure(state, payload, binding)
		recordErr = err
		return updated
	})
	if err != nil {
		return lostToolResult(root, payload, true, err)
	}
	if recordErr != nil {
		return resultWithEncodingError(Result{}, recordErr)
	}
	result := Result{ExitCode: 0}
	if binding.observed && outcome == runtime.CommandOutcomeFailure && !updated.EvidenceOverflow {
		result.Stdout, err = failedRequiredCommandOutput(payload.Command())
		if err != nil {
			return resultWithEncodingError(Result{}, err)
		}
	}
	if bindingErr != nil {
		result.Stderr = fmt.Sprintf("reconc hook (post-fail, warn): bind command to content: %s", bindingErr)
	}
	return result
}

func runPostToolUseCompleteResolved(root string, payloadBytes []byte) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (post-complete, warn): %s", err)}
	}
	return runPostToolUseCompleteParsed(root, payload)
}

func runPostToolUseCompleteParsed(root string, payload *HookPayload) Result {
	if toolResponseFailed(payload) {
		return runPostToolUseFailureParsed(root, payload)
	}
	return runPostToolUseParsed(root, payload)
}

func runPostToolUseCompleteStrictResolved(root string, payloadBytes []byte) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (post-complete, warn): %s", err)}
	}
	return runPostToolUseCompleteStrictParsed(root, payload)
}

func runPostToolUseCompleteStrictParsed(root string, payload *HookPayload) Result {
	if !payload.IsCommandTool() {
		return runPostToolUseCompleteParsed(root, payload)
	}
	if zcodeResultUnknown(payload) {
		_, result := observePassiveEvent(root, payload)
		if result.Stderr == "" {
			result.Stderr = "reconc: ZCode shell completion has no exit status; use reconc exec for command-success evidence"
		}
		return result
	}
	success, diagnostic := strictCommandOutcome(payload)
	if success {
		return runPostToolUseParsed(root, payload)
	}
	if strings.TrimSpace(payload.Error) == "" && diagnostic != "" {
		payload.Raw["error"] = diagnostic
		toolResponse := payload.ToolResponse
		if toolResponse == nil {
			toolResponse = map[string]interface{}{}
		}
		toolResponse["success"] = false
		payload.Raw["tool_response"] = toolResponse
		// Rebuilding from the edited map derives every field exactly as
		// parsing its encoding would, without re-encoding the tool output.
		rebuilt, rebuildErr := payloadFromMap(payload.Raw)
		if rebuildErr != nil {
			return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (post-fail, warn): %s", rebuildErr)}
		}
		payload = rebuilt
	}
	return runPostToolUseFailureParsed(root, payload)
}

func strictCommandOutcome(payload *HookPayload) (bool, string) {
	if payload == nil {
		return false, "missing authoritative shell outcome"
	}
	if strings.TrimSpace(payload.Error) != "" {
		return false, payload.Error
	}
	if errorValue, present := payload.ToolResponse["error"]; present && errorValue != nil {
		if errorText, ok := errorValue.(string); !ok || strings.TrimSpace(errorText) != "" {
			return false, "host reported shell execution failure"
		}
	}
	success, hasSuccess := payload.ToolResponse["success"].(bool)
	exitCode, hasExit, validExit := strictExitCode(payload.ToolResponse)
	if hasExit && !validExit {
		return false, "invalid authoritative shell exit status"
	}
	if !hasExit {
		return false, "missing authoritative shell exit status"
	}
	exitSuccess := exitCode == 0
	if hasSuccess && success != exitSuccess {
		return false, "conflicting authoritative shell outcome"
	}
	if !exitSuccess {
		return false, fmt.Sprintf("shell command exited with status %d", exitCode)
	}
	return true, ""
}

func strictExitCode(response map[string]interface{}) (int, bool, bool) {
	var value int
	found := false
	for _, key := range []string{"exit_code", "exitCode", "status_code", "statusCode"} {
		raw, present := response[key]
		if !present {
			continue
		}
		current, valid := strictInteger(raw)
		if !valid {
			return 0, true, false
		}
		if found && current != value {
			return 0, true, false
		}
		value = current
		found = true
	}
	return value, found, true
}

func strictInteger(value interface{}) (int, bool) {
	switch number := value.(type) {
	case json.Number:
		integer, err := number.Int64()
		if err != nil || int64(int(integer)) != integer {
			return 0, false
		}
		return int(integer), true
	case float64:
		integer := int(number)
		if float64(integer) != number {
			return 0, false
		}
		return integer, true
	default:
		return 0, false
	}
}

func toolResponseFailed(payload *HookPayload) bool {
	if payload.Error != "" {
		return true
	}
	if exitCode := payload.ExitCode(); exitCode != nil && *exitCode != 0 {
		return true
	}
	if success, ok := payload.ToolResponse["success"].(bool); ok && !success {
		return true
	}
	errorValue, present := payload.ToolResponse["error"]
	if !present || errorValue == nil {
		return false
	}
	if errorText, ok := errorValue.(string); ok {
		return strings.TrimSpace(errorText) != ""
	}
	return true
}

// RunSessionEnd cleans up the mutable session state; saved reports
// survive so post-session diagnostics remain available.
func RunSessionEnd(repoRoot string, payloadBytes []byte) Result {
	root, err := ResolveRepoRootRef(repoRoot)
	if err != nil {
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (end, warn): %s", err)}
	}
	return runSessionEndResolved(root.path, payloadBytes)
}

func runSessionEndResolved(root string, payloadBytes []byte) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (end, warn): %s", err)}
	}
	if err := cleanupSessionStateResolved(root, payload.SessionID); err != nil {
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (end, warn): %s", err)}
	}
	if warning := retentionWarning(routineRetention(root, "")); warning != "" {
		return Result{ExitCode: 0, Stderr: warning}
	}
	return Result{ExitCode: 0}
}

// routineRetention cleans up when it is due and the hook still has time. The
// next session start or end goes on with what is left.
func routineRetention(root, sessionID string) retention.Report {
	ctx := hookRequestContext()
	if ctx.Err() != nil {
		return retention.Report{}
	}
	return retention.RunIfDueContext(ctx, retention.Options{RepoRoot: root, StateRoot: stateRoot(), ActiveSession: sessionID})
}

func retentionWarning(report retention.Report) string {
	if len(report.Errors) == 0 {
		return ""
	}
	return "reconc retention (warn): " + strings.Join(report.Errors, "; ")
}

// --- shared internals ----------------------------------------------

// recordToolUse inspects the payload's tool_name and appends the
// matching evidence (read path, write path, command) to the state.
// Returns a new SessionState; caller must save.
func recordToolUse(state SessionState, payload *HookPayload, outcome string, binding commandContentBinding) (SessionState, error) {
	if state.EvidenceOverflow {
		return state, nil
	}
	if payload.Raw["cursor_event"] == "cursor-post-tool-use" && !payload.IsWriteTool() {
		state.CursorPendingWriteKey = ""
		state.CursorPendingWriteSource = ""
	}
	switch {
	case payload.IsReadTool():
		paths := payload.FilePathsIn(state.RepoRoot)
		if len(paths) == 0 || !isRepoScopedReadEvidence(state.RepoRoot, paths[0]) {
			return state, nil
		}
		return AppendReadPath(state, paths[0]), nil
	case payload.IsWriteTool():
		// Agent memory writes are runtime state, never repo write evidence.
		paths := withoutAgentMemoryPaths(state.RepoRoot, payload.FilePathsIn(state.RepoRoot))
		if len(paths) > 0 {
			signature, signatureErr := materialEventSignature(state.RepoRoot, payload, "success")
			if signatureErr != nil {
				return state, signatureErr
			}
			var paired bool
			var pairErr error
			state, paired, pairErr = pairCursorWriteEvent(state, payload, paths, signature)
			if pairErr != nil {
				return state, pairErr
			}
			if paired {
				return state, nil
			}
			if signature != "" && signature == state.LastMaterialSignature {
				return state, nil
			}
			state = RecordWriteEvent(state, paths)
			state = RecordMaterialEvent(state, signature)
		}
		return state, nil
	case payload.IsCommandTool():
		state.CursorPendingWriteKey = ""
		state.CursorPendingWriteSource = ""
		cmd := payload.Command()
		if cmd == "" {
			return state, nil
		}
		signature, signatureErr := materialEventSignature(state.RepoRoot, payload, outcome)
		if signatureErr != nil {
			return state, signatureErr
		}
		if signature != "" && signature == state.LastMaterialSignature {
			return state, nil
		}
		state = AppendCommand(state, cmd)
		state = AppendCommandResult(state, commandResultFromPayload(state, payload, outcome, binding))
		if outcome == runtime.CommandOutcomeSuccess {
			state = recordShownFiles(state, payload)
		}
		return RecordMaterialEvent(state, signature), nil
	}
	return state, nil
}

// maxShownFiles bounds the reads that one command adds.
const maxShownFiles = 64

// recordShownFiles counts a file that cat or sed -n showed as read. Some hosts have no
// tool of their own for reading.
func recordShownFiles(state SessionState, payload *HookPayload) SessionState {
	files := shellcommand.ReadFiles(payload.Command())
	if len(files) == 0 {
		return state
	}
	base := commandWorkingDirectory(state.RepoRoot, payload)
	for _, path := range files[:min(len(files), maxShownFiles)] {
		if !filepath.IsAbs(path) {
			path = filepath.Join(base, path)
		}
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && isRepoScopedReadEvidence(state.RepoRoot, path) {
			state = AppendReadPath(state, path)
		}
	}
	return state
}

// Cursor emits afterFileEdit and postToolUse for one write, but only the
// generic event has a tool_use_id. Pair adjacent opposite events by the
// generation and exact path set; each new pair can still advance the epoch.
func pairCursorWriteEvent(state SessionState, payload *HookPayload, paths []string, signature string) (SessionState, bool, error) {
	event, _ := payload.Raw["cursor_event"].(string)
	if event != "cursor-after-file-edit" && event != "cursor-post-tool-use" {
		state.CursorPendingWriteKey = ""
		state.CursorPendingWriteSource = ""
		return state, false, nil
	}
	generation, _ := payload.Raw["generation_id"].(string)
	ordered := append([]string(nil), paths...)
	sort.Strings(ordered)
	body, err := json.Marshal(struct {
		Generation string   `json:"generation"`
		Paths      []string `json:"paths"`
	}{Generation: generation, Paths: ordered})
	if err != nil {
		return state, false, fmt.Errorf("marshal cursor write pair: %w", err)
	}
	sum := sha256.Sum256(body)
	key := hex.EncodeToString(sum[:])
	if state.CursorPendingWriteKey == key && state.CursorPendingWriteSource != event {
		state.CursorPendingWriteKey = ""
		state.CursorPendingWriteSource = ""
		state.LastMaterialSignature = signature
		return state, true, nil
	}
	if signature != state.LastMaterialSignature {
		state.CursorPendingWriteKey = key
		state.CursorPendingWriteSource = event
	}
	return state, false, nil
}

// recordToolFailure appends a command-result with outcome "failure"
// if the payload describes a Bash tool failure. Non-Bash failures are
// ignored (reads / writes don't have a success/failure binary).
func recordToolFailure(state SessionState, payload *HookPayload, binding commandContentBinding) (SessionState, error) {
	if state.EvidenceOverflow {
		return state, nil
	}
	if payload.Raw["cursor_event"] == "cursor-post-tool-use-failure" {
		state.CursorPendingWriteKey = ""
		state.CursorPendingWriteSource = ""
	}
	if !payload.IsCommandTool() {
		return state, nil
	}
	cmd := payload.Command()
	if cmd == "" {
		return state, nil
	}
	signature, signatureErr := materialEventSignature(state.RepoRoot, payload, "failure")
	if signatureErr != nil {
		return state, signatureErr
	}
	if signature != "" && signature == state.LastMaterialSignature {
		return state, nil
	}
	result := commandResultFromPayload(state, payload, runtime.CommandOutcomeFailure, binding)
	if result.Located {
		state = AppendCommand(state, cmd)
	}
	state = AppendCommandResult(state, result)
	return RecordMaterialEvent(state, signature), nil
}

func materialEventSignature(root string, payload *HookPayload, outcome string) (string, error) {
	if payload == nil {
		return "", nil
	}
	toolName := strings.ToLower(strings.TrimSpace(payload.ToolName))
	input := payload.ToolInput
	if payload.IsWriteTool() {
		toolName = "write"
		paths := append([]string(nil), payload.FilePathsIn(root)...)
		sort.Strings(paths)
		input = map[string]interface{}{"paths": paths}
	} else if payload.IsCommandTool() {
		toolName = "command"
		input = map[string]interface{}{"command": payload.Command()}
	}
	body, err := json.Marshal(struct {
		ToolName  string                 `json:"tool_name"`
		ToolInput map[string]interface{} `json:"tool_input"`
		Outcome   string                 `json:"outcome"`
		ToolUseID string                 `json:"tool_use_id,omitempty"`
	}{ToolName: toolName, ToolInput: input, Outcome: outcome, ToolUseID: strings.TrimSpace(payload.ToolUseID)})
	if err != nil {
		return "", fmt.Errorf("marshal material event identity: %w", err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

// commandResultFromPayload extracts the normalised CommandResult from
// a Bash tool-use payload.
func commandResultFromPayload(state SessionState, payload *HookPayload, outcome string, binding commandContentBinding) CommandResult {
	result := CommandResult{
		Command:       payload.Command(),
		Outcome:       outcome,
		EvidenceEpoch: state.EvidenceEpoch,
		ToolUseID:     payload.ToolUseID,
		ExitCode:      payload.ExitCode(),
		Error:         payload.Error,
		IsInterrupt:   payload.IsInterrupt,
		ContentBound:  binding.receipt != "",
		Receipt:       binding.receipt,
	}
	if binding.located != "" && binding.located != result.Command {
		result.Command, result.Located = binding.located, true
	}
	if binding.observed {
		// An edit during the run is newer than what the command ran on.
		result.EvidenceEpoch = min(binding.epoch, state.EvidenceEpoch)
	}
	return result
}

// runCheckAndSave runs the evaluator and also writes the
// resulting CheckReport to the session's reports/ file so later inspection
// (`reconc why`, `reconc fix`, agent tooling) finds the latest view.
func runCheckAndSave(
	evaluator *runtime.Evaluator,
	repoRoot, sessionID string,
	inputs runtime.ExecutionInputs,
) (*runtime.CheckReport, error) {
	report, err := evaluator.CheckRepoPolicyContext(hookEvaluationContext(nil, nil), repoRoot, inputs)
	if err != nil {
		return nil, err
	}
	if err := writeLatestReport(repoRoot, sessionID, report); err != nil {
		return nil, err
	}
	return report, nil
}

// runPreWritePolicyCheck judges a write. paths is the request's
// shared prospective resolver; nil gives the check its own.
func runPreWritePolicyCheck(
	evaluator *runtime.Evaluator,
	paths *pathidentity.ProspectiveResolver,
	repoRoot string,
	readPaths, writePaths, pendingWrites []string,
	writeEpochs map[string]uint64,
	commands []string,
	cmdResults []CommandResult,
	claims []string,
) (*runtime.CheckReport, error) {
	inputs := executionInputs(readPaths, writePaths, writeEpochs, commands, cmdResults, claims)
	return evaluator.CheckRepoPolicyForPreWriteContext(hookEvaluationContext(paths, pendingWrites), repoRoot, inputs)
}

// runPreCommandPolicyCheck judges a command. paths is the
// request's shared prospective resolver; nil gives the check its own.
func runPreCommandPolicyCheck(evaluator *runtime.Evaluator, paths *pathidentity.ProspectiveResolver, repoRoot string, state SessionState, pendingWrites []string, command string) (*runtime.CheckReport, error) {
	claims, err := claimsForEvaluation(repoRoot, state)
	if err != nil {
		return nil, err
	}
	inputs := executionInputs(state.ReadPaths, state.WritePaths, state.WriteEpochs, []string{command}, state.CommandResults, claims)
	return evaluator.CheckRepoPolicyForPreCommandContext(hookEvaluationContext(paths, pendingWrites), repoRoot, inputs)
}

// hookEvaluationContext shares paths (nil gives the check its own resolver)
// and has the evaluator drop absolute read evidence outside the repository,
// which the hooks record for reads anywhere on disk. It ends with the hook
// request's budget, so a policy script stops with the request. Before a tool
// call it inspects recorded reads only when a rule needs them.
// pendingWrites are the write paths the request decides about; every other
// write path of the evaluation is recorded evidence.
func hookEvaluationContext(paths *pathidentity.ProspectiveResolver, pendingWrites []string) context.Context {
	if paths == nil {
		paths = pathidentity.NewProspectiveResolver()
	}
	ctx := runtime.WithReadsOnDemand(runtime.WithPendingWritePaths(hookRequestContext(), pendingWrites))
	return runtime.WithForeignReadPathsDropped(runtime.WithProspectiveResolver(ctx, paths))
}

// filterRepoScopedReadPaths keeps the read paths inside the repository,
// resolving them through prospective (nil gives the batch its own resolver).
// A relative path is one below the repository root.
func filterRepoScopedReadPaths(repoRoot string, paths []string, prospective *pathidentity.ProspectiveResolver) []string {
	if prospective == nil {
		prospective = pathidentity.NewProspectiveResolver()
	}
	scope := readEvidenceScope{repoRoot: repoRoot, prospective: prospective}
	out := make([]string, 0, len(paths))
	_ = prospective.WithConfirmedSpellings(func() error {
		for _, path := range paths {
			if scope.contains(path) {
				out = append(out, path)
			}
		}
		return nil
	})
	return out
}

func isRepoScopedReadEvidence(repoRoot, raw string) bool {
	scope := readEvidenceScope{repoRoot: repoRoot}
	return scope.contains(raw)
}

// resolveReadEvidenceRoot is the repository identity seam for read evidence.
var resolveReadEvidenceRoot = pathidentity.ResolveExisting

// readEvidenceScope resolves the repository root identity at most once for a
// batch of read paths instead of once per absolute path, and resolves the
// paths of a batch through one prospective resolver.
type readEvidenceScope struct {
	repoRoot    string
	resolved    string
	err         error
	done        bool
	prospective *pathidentity.ProspectiveResolver
}

func (scope *readEvidenceScope) contains(raw string) bool {
	path := raw
	if path == "" {
		return false
	}
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) {
		path = filepath.Join(scope.repoRoot, path)
	}
	if !scope.done {
		scope.resolved, scope.err = resolveReadEvidenceRoot(scope.repoRoot)
		scope.done = true
	}
	if scope.err != nil {
		return false
	}
	cleaned, err := scope.prospective.Resolve(filepath.Clean(path))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(scope.resolved, cleaned)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func executionInputs(
	readPaths, writePaths []string,
	writeEpochs map[string]uint64,
	commands []string,
	cmdResults []CommandResult,
	claims []string,
) runtime.ExecutionInputs {
	settled := settledCommandResults(cmdResults)
	evalResults := make([]runtime.CommandResult, len(settled))
	for i, r := range settled {
		evalResults[i] = runtime.CommandResult{
			Command:       r.Command,
			Outcome:       r.Outcome,
			EvidenceEpoch: r.EvidenceEpoch,
			Located:       r.Located,
		}
		if r.CompletedAtUnixNano > 0 {
			evalResults[i].CompletedAt = time.Unix(0, r.CompletedAtUnixNano)
		}
	}
	return runtime.ExecutionInputs{
		ReadPaths:      readPaths,
		WritePaths:     writePaths,
		WriteEpochs:    writeEpochs,
		Commands:       commands,
		Claims:         claims,
		CommandResults: evalResults,

		UnfinishedCommands: unfinishedCommands(cmdResults),
	}
}

func evidenceOverflowMessage(state SessionState) string {
	field := strings.TrimSpace(state.EvidenceOverflowReason)
	if field == "" {
		field = "unknown"
	}
	limit := strings.TrimSpace(state.EvidenceOverflowLimit)
	if limit == "" {
		limit = "unknown_limit"
	}
	return fmt.Sprintf("reconc evidence is uncertified because %s exceeded %s. Material tools, claims, policy passes, and completion stay blocked across sessions until the operator resolves the taint; read-only Reconc diagnostics still run. Operator recovery without ending this session, from a terminal: `reconc hook evidence-status .` then `reconc hook evidence-resolve . --token TOKEN --reason TEXT`.", field, limit)
}

// writeLatestReport persists the CheckReport JSON to the session's
// reports/<id>.json path. Atomic via tmp-rename.
func writeLatestReport(repoRoot, sessionID string, report *runtime.CheckReport) error {
	path := sessionReportPath(repoRoot, sessionID)
	if err := ensurePrivateStateDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("mkdir reports dir: %w", err)
	}
	body, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("marshal report: %w", err)
	}
	body = append(body, '\n')
	if len(body) > MaxSavedReportBytes {
		return fmt.Errorf("report exceeds %d bytes", MaxSavedReportBytes)
	}
	if _, err := atomicfile.WritePrivateOrderedIfChanged(path, body, 0o600); err != nil {
		return fmt.Errorf("write report: %w", err)
	}
	return nil
}

// --- violation helpers ---------------------------------------------

func preWriteBlockingViolations(report *runtime.CheckReport) []runtime.Violation {
	return blockingViolationsForKinds(report, preWriteBlockKinds)
}

func blockingViolationsForKinds(report *runtime.CheckReport, kinds map[policy.Kind]struct{}) []runtime.Violation {
	out := []runtime.Violation{}
	for _, v := range report.Violations {
		if _, blocking := blockingModes[v.Mode]; !blocking {
			continue
		}
		if _, ok := kinds[v.Kind]; !ok {
			continue
		}
		out = append(out, v)
	}
	return out
}

func blockingViolations(report *runtime.CheckReport) []runtime.Violation {
	out := []runtime.Violation{}
	for _, v := range report.Violations {
		if _, blocking := blockingModes[v.Mode]; blocking {
			out = append(out, v)
		}
	}
	return out
}

// firstLinesForViolations produces a compact human-readable summary
// of up to 3 violations plus an "N more" tail.
func firstLinesForViolations(violations []runtime.Violation, title string) string {
	var b strings.Builder
	b.WriteString(title)
	n := len(violations)
	upto := n
	if upto > 3 {
		upto = 3
	}
	for i := 0; i < upto; i++ {
		v := violations[i]
		b.WriteString("\n- [")
		b.WriteString(v.RuleID)
		b.WriteString("] ")
		b.WriteString(v.Advice())
	}
	if n > 3 {
		b.WriteString(fmt.Sprintf("\n- %d more violation(s) remain.", n-3))
	}
	return b.String()
}

// --- JSON control-response builders --------------------------------

// PermissionRequestDenial is the decision object Claude Code and Codex read on
// PermissionRequest. Neither treats exit code 2 as a decision there.
func PermissionRequestDenial(reason string) (string, error) {
	payload := map[string]interface{}{
		"hookSpecificOutput": map[string]interface{}{
			"hookEventName": "PermissionRequest",
			"decision": map[string]string{
				"behavior": "deny",
				"message":  reason,
			},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal permission-request denial: %w", err)
	}
	return string(body), nil
}

// failedRequiredCommandOutput tells the agent that a required command counts
// for nothing yet. The host already shows the failure itself.
func failedRequiredCommandOutput(command string) (string, error) {
	return contextOutput("PostToolUseFailure",
		"Reconc: the required command `"+boundedFeedbackLine(command, stopFeedbackLineMaxRunes)+"` failed. It counts once it passes on the final content.")
}

// contextOutput is the response with which Claude Code and Codex show text to the model.
func contextOutput(event, text string) (string, error) {
	body, err := json.Marshal(map[string]interface{}{
		"hookSpecificOutput": map[string]interface{}{"hookEventName": event, "additionalContext": text},
	})
	if err != nil {
		return "", fmt.Errorf("marshal %s response: %w", event, err)
	}
	return string(body), nil
}

// Stop feedback re-enters the agent's context on every held Stop, so it stays
// small whatever the violations say. The session report keeps the full text.
// stopFeedbackMaxBytes bounds the complete encoded response a host reads: half
// of the route's 8 KiB output budget, less its frame, so the response never
// trips the oversize fallback. Hosts whose adapter re-renders the reason apply
// the smaller maxHostReasonBytes on top, which is why identifiers come first.
const (
	stopFeedbackMaxBytes = 4095
	// stopFeedbackReasonMaxBytes leaves room for the JSON envelope and the
	// durability warning.
	stopFeedbackReasonMaxBytes = stopFeedbackMaxBytes - 256
	stopFeedbackLineMaxRunes   = 240
	// stopFeedbackCommandMaxRunes bounds a line that tells the agent what to
	// run. A cut command is useless, so such a line gets more room.
	stopFeedbackCommandMaxRunes = 700

	stopBlockDurabilityWarning = "\nWarning: repeated-stop state durability is unconfirmed; this stop remains blocked until session state storage recovers."
	stopReportPathOmitted      = "stored in the session state directory; its path is too long to show here"
)

// stopFeedbackLineLimits are the per-line sizes tried in turn until the encoded
// reason fits. JSON escaping expands a character up to six bytes, so a limit in
// runes alone does not bound the response.
var stopFeedbackLineLimits = []int{stopFeedbackLineMaxRunes, 120, 60, 30}

// stopBlockJSONOutput returns the Stop-hook block control-response.
// Claude/Codex sees decision=block + reason and refuses to finalise
// the session, prompting the agent to resolve the remaining
// blocking violations.
func stopBlockJSONOutput(repoRoot, sessionID string, gaps []EvidenceGap, report *runtime.CheckReport, violations []runtime.Violation) (string, error) {
	return stopBlockJSONOutputWith(repoRoot, sessionID, gaps, violations, nil, "")
}

// stopBlockJSONOutputWith adds what Reconc answers to the last message in front, and a note
// behind everything.
func stopBlockJSONOutputWith(repoRoot, sessionID string, gaps []EvidenceGap, violations []runtime.Violation, answers []string, note string) (string, error) {
	record := recordStopBlockAndRepeated(repoRoot, sessionID, violations)
	if record.encodingErr {
		return "", record.err
	}
	around := len(note)
	for index, answer := range answers[:min(len(answers), 3)] {
		answers[index] = boundedFeedbackLine(answer, stopFeedbackCommandMaxRunes)
		around += len(answers[index])
	}
	reason := stopReasonWithin(violations, reportPathForStop(repoRoot, sessionID), record.feedbackID, record.repeated,
		joinLines(repositoryRunStatusLine(repoRoot), evidenceGapLine(gaps)), stopFeedbackReasonMaxBytes-around-around/8)
	reason = joinLines(append(slices.Clone(answers[:min(len(answers), 3)]), reason, note)...)
	if record.err != nil {
		reason += stopBlockDurabilityWarning
	}
	payload := map[string]string{
		"decision": "block",
		"reason":   reason,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal stop block response: %w", err)
	}
	return string(body), record.err
}

// stopReasonForViolations renders the Stop feedback within its encoded budget:
// it shortens the violation lines first and, when a report path alone cannot
// fit, says so instead of showing a shortened path that names no file.
func stopReasonForViolations(violations []runtime.Violation, reportPath, feedbackID string, repeated bool, repositoryRunStatus string) string {
	return stopReasonWithin(violations, reportPath, feedbackID, repeated, repositoryRunStatus, stopFeedbackReasonMaxBytes)
}

func stopReasonWithin(violations []runtime.Violation, reportPath, feedbackID string, repeated bool, repositoryRunStatus string, limit int) string {
	reason := ""
	for _, lineLimit := range stopFeedbackLineLimits {
		reason = renderStopReason(violations, reportPath, feedbackID, repeated, repositoryRunStatus, lineLimit)
		if encodedJSONStringBytes(reason) <= limit {
			return reason
		}
	}
	return renderStopReason(violations, stopReportPathOmitted, feedbackID, repeated, repositoryRunStatus, stopFeedbackLineLimits[len(stopFeedbackLineLimits)-1])
}

func encodedJSONStringBytes(value string) int {
	body, err := json.Marshal(value)
	if err != nil {
		return len(value) * 6
	}
	return len(body)
}

func renderStopReason(violations []runtime.Violation, reportPath, feedbackID string, repeated bool, repositoryRunStatus string, lineLimit int) string {
	var b strings.Builder
	if len(violations) > 0 && violations[0].FailingTests != "" {
		b.WriteString(boundedFeedbackLine(violations[0].RecommendedAction, lineLimit))
		b.WriteByte('\n')
		violations = violations[1:]
	}
	if repeated {
		b.WriteString(stopFeedbackRepeatedOpening)
	} else {
		b.WriteString(stopFeedbackOpening)
	}
	if reportPath != "" {
		b.WriteString("\nReport: ")
		b.WriteString(reportPath)
	}
	if feedbackID != "" {
		b.WriteString("\nFeedback: ")
		b.WriteString(feedbackID)
	}
	if repositoryRunStatus != "" {
		b.WriteString("\n")
		b.WriteString(repositoryRunStatus)
	}
	writeViolationLines(&b, violations, lineLimit)
	return b.String()
}

func repositoryRunStatusLine(repoRoot string) string {
	state, err := loadRepositoryRunStateResolved(repoRoot)
	if err != nil {
		return "Repository run: unknown"
	}
	if repositoryRunEnabled(state) {
		return "Repository run: enabled, blocked_by_policy"
	}
	if state.DisabledReason != repositoryRunDisabledNone {
		return fmt.Sprintf("Repository run: disabled, reason=%s", state.DisabledReason.String())
	}
	return "Repository run: disabled"
}

func writeViolationLines(b *strings.Builder, violations []runtime.Violation, lineLimit int) {
	n := len(violations)
	upto := n
	if upto > 3 {
		upto = 3
	}
	for i := 0; i < upto; i++ {
		v := violations[i]
		action := v.Advice()
		if strings.Contains(action, "Inspect the script output above") {
			if detail := firstDiagnosticLine(v.Explanation); detail != "" {
				action = detail
			}
		}
		if action == "" {
			action = v.Message
		}
		b.WriteString("\n- [")
		b.WriteString(boundedFeedbackLine(v.RuleID, lineLimit))
		b.WriteString("] ")
		b.WriteString(boundedActionLine(action, lineLimit))
	}
	if n > 3 {
		b.WriteString(fmt.Sprintf("\n- %d more violation(s) remain.", n-3))
	}
}

// boundedFeedbackLine keeps one violation's share of the Stop feedback small: an
// action can carry whole script output, while the full text stays in the report.
func boundedFeedbackLine(text string, lineLimit int) string {
	text = strings.TrimSpace(text)
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		text = strings.TrimSpace(text[:index])
	}
	if runes := []rune(text); len(runes) > lineLimit {
		return string(runes[:lineLimit]) + "..."
	}
	return text
}

// boundedActionLine is boundedFeedbackLine for a line that can name a command,
// after "Run: " or between backticks. It shows a command whole or points to the
// report.
func boundedActionLine(text string, lineLimit int) string {
	const introduction = "Run: "
	if lineLimit == stopFeedbackLineMaxRunes && (strings.Contains(text, introduction) || strings.Contains(text, "`")) {
		lineLimit = stopFeedbackCommandMaxRunes
	}
	bounded := boundedFeedbackLine(text, lineLimit)
	shown, cut := strings.CutSuffix(bounded, "...")
	if !cut || strings.HasPrefix(strings.TrimSpace(text), bounded) {
		return bounded
	}
	start := -1
	if index := strings.LastIndex(shown, introduction); index >= 0 {
		start = index + len(introduction)
	} else if strings.Count(shown, "`")%2 == 1 {
		start = strings.LastIndex(shown, "`")
	}
	if start < 0 {
		return bounded
	}
	return shown[:start] + "the command in the report."
}

func firstDiagnosticLine(explanation string) string {
	explanation = strings.TrimSpace(explanation)
	for _, marker := range []string{" blocked: ", " error: "} {
		if idx := strings.Index(explanation, marker); idx >= 0 {
			explanation = strings.TrimSpace(explanation[idx+len(marker):])
			break
		}
	}
	if explanation == "" {
		return ""
	}
	for _, sep := range []string{"\n", ";"} {
		if idx := strings.Index(explanation, sep); idx >= 0 {
			explanation = strings.TrimSpace(explanation[:idx])
		}
	}
	if len([]rune(explanation)) > 220 {
		runes := []rune(explanation)
		explanation = string(runes[:220]) + "..."
	}
	return explanation
}

// repositoryRunBlockJSON returns the Stop-hook block control-response
// that carries the repository-run continuation prompt as the reason so the
// agent auto-continues without a separate JS plugin.
func repositoryRunBlockJSON(prompt string) (string, error) {
	payload := map[string]string{
		"decision": "block",
		"reason":   prompt,
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return "", fmt.Errorf("encode repository-run block response: %w", err)
	}
	return strings.TrimSpace(buf.String()), nil
}

func repositoryRunBlockResult(prompt string) Result {
	body, err := repositoryRunBlockJSON(prompt)
	if err != nil {
		return resultWithEncodingError(Result{}, err)
	}
	return Result{ExitCode: 0, Stdout: body}
}
