package agentsession

import "reconc.dev/reconc/internal/runtime"

// HookHandler identifies one normalized agent-session operation. Platform
// adapters select the handler after normalizing their payload; this package
// owns the resolved-root dispatch so a request never falls back to string-based
// APIs that rediscover the same repository identity.
type HookHandler string

const (
	HookHandlerSessionStart          HookHandler = "session-start"
	HookHandlerPassive               HookHandler = "passive"
	HookHandlerUserPrompt            HookHandler = "user-prompt"
	HookHandlerWorkspaceOpen         HookHandler = "workspace-open"
	HookHandlerPreToolUse            HookHandler = "pre-tool-use"
	HookHandlerDevinPreToolUse       HookHandler = "devin-pre-tool-use"
	HookHandlerPermissionRequest     HookHandler = "permission-request"
	HookHandlerPostToolUse           HookHandler = "post-tool-use"
	HookHandlerPostToolUseFailure    HookHandler = "post-tool-use-failure"
	HookHandlerPostToolUseComplete   HookHandler = "post-tool-use-complete"
	HookHandlerPostToolUseStrict     HookHandler = "post-tool-use-strict"
	HookHandlerDevinPostToolUse      HookHandler = "devin-post-tool-use"
	HookHandlerCodexPostToolUse      HookHandler = "codex-post-tool-use"
	HookHandlerCodexPermission       HookHandler = "codex-permission"
	HookHandlerCodexSubagentStop     HookHandler = "codex-subagent-stop"
	HookHandlerMCPBefore             HookHandler = "mcp-before"
	HookHandlerMCPAfter              HookHandler = "mcp-after"
	HookHandlerMCPAwarePreToolUse    HookHandler = "mcp-aware-pre-tool-use"
	HookHandlerMCPAwarePostToolUse   HookHandler = "mcp-aware-post-tool-use"
	HookHandlerStop                  HookHandler = "stop"
	HookHandlerSessionEnd            HookHandler = "session-end"
	HookHandlerPostCompaction        HookHandler = "post-compaction"
	HookHandlerAntigravityPreInvoke  HookHandler = "antigravity-pre-invocation"
	HookHandlerAntigravityPreTool    HookHandler = "antigravity-pre-tool-use"
	HookHandlerAntigravityPostTool   HookHandler = "antigravity-post-tool-use"
	HookHandlerAntigravityPostInvoke HookHandler = "antigravity-post-invocation"
	HookHandlerAntigravityStop       HookHandler = "antigravity-stop"
)

// RunHookRequest executes a normalized hook payload against one validated
// repository root. runtimeEvent is explicit request data, never process-global
// environment state, so concurrent in-process requests cannot cross-contaminate
// runtime attribution.
func RunHookRequest(root ResolvedRepoRoot, handler HookHandler, runtimeEvent string, payload []byte) Result {
	return RunHookRequestWithEvaluator(root, handler, runtimeEvent, payload, runtime.NewEvaluator())
}

// RunHookRequestWithEvaluator lets a session-owned hook worker reuse one
// immutable policy-plan owner while preserving the same normalized dispatch.
func RunHookRequestWithEvaluator(root ResolvedRepoRoot, handler HookHandler, runtimeEvent string, payload []byte, evaluator *runtime.Evaluator) Result {
	return RunHookRequestWithEvaluatorAndStopCache(root, handler, runtimeEvent, payload, evaluator, nil)
}

// RunHookRequestWithEvaluatorAndStopCache lets a persistent worker reuse both
// its immutable runtime plans and its conservative Stop generation oracle.
func RunHookRequestWithEvaluatorAndStopCache(
	root ResolvedRepoRoot,
	handler HookHandler,
	runtimeEvent string,
	payload []byte,
	evaluator *runtime.Evaluator,
	stopCache *StopDecisionCache,
) Result {
	result := dispatchHookRequest(root, handler, runtimeEvent, payload, evaluator, stopCache)
	if result.ExitCode != 0 && hookRequestBudgetElapsed() {
		result.Stderr = joinStderr(result.Stderr, "Reconc stopped this hook when its host time budget ran out: "+
			"a session lock held by another Reconc process, Git, or a policy script did not finish in time. Retry the action.")
	}
	return result
}

func dispatchHookRequest(
	root ResolvedRepoRoot,
	handler HookHandler,
	runtimeEvent string,
	payload []byte,
	evaluator *runtime.Evaluator,
	stopCache *StopDecisionCache,
) Result {
	if evaluator == nil {
		evaluator = runtime.NewEvaluator()
	}
	if root.path == "" {
		return Result{ExitCode: 2, Stderr: "reconc hook: resolved repository root is empty"}
	}
	switch handler {
	case HookHandlerSessionStart:
		return runSessionStartResolved(root.path, payload, normalizeRuntimeName(runtimeEvent))
	case HookHandlerUserPrompt:
		return runUserPromptResolved(root.path, payload)
	case HookHandlerPassive:
		return runPassiveEventResolved(root.path, payload)
	case HookHandlerWorkspaceOpen:
		return Result{}
	case HookHandlerPreToolUse:
		return runPreDecisionResolvedWithEvaluatorAndStopCache(root.path, payload, false, preToolCallReplayable(runtimeEvent), evaluator, stopCache)
	case HookHandlerDevinPreToolUse:
		return runDevinPreToolUseResolved(root.path, payload, evaluator, stopCache)
	case HookHandlerPermissionRequest:
		return runPreDecisionResolvedWithEvaluatorAndStopCache(root.path, payload, true, true, evaluator, stopCache)
	case HookHandlerPostToolUse:
		return runPostToolUseResolved(root.path, payload)
	case HookHandlerPostToolUseFailure:
		return runPostToolUseFailureResolved(root.path, payload)
	case HookHandlerPostToolUseComplete:
		return runPostToolUseCompleteResolved(root.path, payload)
	case HookHandlerPostToolUseStrict:
		return runPostToolUseCompleteStrictResolved(root.path, payload)
	case HookHandlerDevinPostToolUse:
		return runDevinPostToolUseResolved(root.path, payload)
	case HookHandlerCodexPostToolUse:
		return runCodexPostToolUseResolved(root.path, payload)
	case HookHandlerCodexPermission:
		return runCodexPermissionResolved(root.path, payload, evaluator, stopCache)
	case HookHandlerCodexSubagentStop:
		return runCodexSubagentStopResolved(root.path, payload, evaluator, stopCache)
	case HookHandlerMCPBefore:
		return runMCPBeforeResolvedWithEvaluatorAndStopCache(root.path, payload, true, true, evaluator, stopCache)
	case HookHandlerMCPAfter:
		return runMCPAfterResolvedWithEvaluator(root.path, payload, true, evaluator)
	case HookHandlerMCPAwarePreToolUse:
		return runMCPBeforeResolvedWithEvaluatorAndStopCache(root.path, payload, false, preToolCallReplayable(runtimeEvent), evaluator, stopCache)
	case HookHandlerMCPAwarePostToolUse:
		return runMCPAfterResolvedWithEvaluator(root.path, payload, false, evaluator)
	case HookHandlerStop:
		return runStopResolvedWithEvaluatorAndCache(root.path, payload, normalizeRuntimeName(runtimeEvent), evaluator, stopCache)
	case HookHandlerSessionEnd:
		return runSessionEndResolved(root.path, payload)
	case HookHandlerPostCompaction:
		return runPostCompactionResolved(root.path, payload)
	case HookHandlerAntigravityPreInvoke:
		return runAntigravityPreInvocationResolved(root.path, payload)
	case HookHandlerAntigravityPreTool:
		return runAntigravityPreToolUseResolvedWithEvaluatorAndStopCache(root.path, payload, evaluator, stopCache)
	case HookHandlerAntigravityPostTool:
		return runAntigravityPostToolUseResolved(root.path, payload)
	case HookHandlerAntigravityPostInvoke:
		return runAntigravityPostInvocationResolved(root.path, payload)
	case HookHandlerAntigravityStop:
		return runAntigravityStopResolvedWithEvaluatorAndCache(root.path, payload, normalizeRuntimeName(runtimeEvent), evaluator, stopCache)
	default:
		return Result{ExitCode: 1, Stderr: "reconc hook: unsupported normalized handler"}
	}
}
