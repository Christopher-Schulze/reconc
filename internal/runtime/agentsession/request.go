package agentsession

import (
	"os"
	"strings"
	"time"

	"reconc.dev/reconc/internal/runtime"
)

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
	HookHandlerClaudeSubagentStart   HookHandler = "claude-subagent-start"
	HookHandlerClaudeSubagentStop    HookHandler = "claude-subagent-stop"
	HookHandlerPostCompaction        HookHandler = "post-compaction"
	HookHandlerAntigravityPreInvoke  HookHandler = "antigravity-pre-invocation"
	HookHandlerAntigravityPreTool    HookHandler = "antigravity-pre-tool-use"
	HookHandlerAntigravityPostTool   HookHandler = "antigravity-post-tool-use"
	HookHandlerAntigravityPostInvoke HookHandler = "antigravity-post-invocation"
	HookHandlerAntigravityStop       HookHandler = "antigravity-stop"
)

// HookRequest is one normalized hook event for one validated repository root.
// RuntimeEvent is explicit request data, never process-global environment
// state, so concurrent in-process requests cannot cross-contaminate runtime
// attribution. A persistent worker sets Evaluator and StopCache to reuse its
// immutable runtime plans and its conservative Stop generation oracle.
type HookRequest struct {
	Root         ResolvedRepoRoot
	Handler      HookHandler
	RuntimeEvent string
	Payload      []byte
	// ParentSession is the session a child agent with its own identity works for.
	ParentSession string
	Evaluator     *runtime.Evaluator
	StopCache     *StopDecisionCache
	// CheckExcuse compares the tests behind a reason in a last message, and AnswerBy is when
	// the host needs the answer. Without a checker a reason starts nothing.
	CheckExcuse ExcuseChecker
	AnswerBy    time.Time
}

// Run executes the request.
func (request HookRequest) Run() Result {
	result := request.dispatch()
	if request.ParentSession != "" {
		linkParentSession(request.Root.path, request.Payload, request.ParentSession)
	}
	if result.ExitCode != 0 && hookRequestBudgetElapsed() && !strings.Contains(result.Stderr, hostLimitHint) {
		result.Stderr = joinStderr(result.Stderr, "Reconc stopped this hook when its host time budget ran out: "+
			"a session lock held by another Reconc process, Git, or a policy script did not finish in time. Retry the action.")
	}
	return result
}

func (request HookRequest) dispatch() Result {
	root, payload, stopCache := request.Root.path, request.Payload, request.StopCache
	if root == "" {
		return Result{ExitCode: 2, Stderr: "reconc hook: resolved repository root is empty"}
	}
	evaluator := request.Evaluator
	if evaluator == nil {
		evaluator = runtime.NewEvaluator()
	}
	switch request.Handler {
	case HookHandlerSessionStart:
		return runSessionStartResolved(root, payload, normalizeRuntimeName(request.RuntimeEvent), evaluator)
	case HookHandlerUserPrompt:
		return runUserPromptResolved(root, payload)
	case HookHandlerPassive:
		return runPassiveEventResolved(root, payload)
	case HookHandlerWorkspaceOpen:
		return Result{}
	case HookHandlerPreToolUse:
		return runPreDecisionResolved(root, payload, false, preToolCallReplayable(request.RuntimeEvent), evaluator, stopCache)
	case HookHandlerDevinPreToolUse:
		return runDevinPreToolUseResolved(root, payload, evaluator, stopCache)
	case HookHandlerPermissionRequest:
		return runPreDecisionResolved(root, payload, true, true, evaluator, stopCache)
	case HookHandlerPostToolUse:
		return runPostToolUseResolved(root, payload)
	case HookHandlerPostToolUseFailure:
		return runPostToolUseFailureResolved(root, payload)
	case HookHandlerPostToolUseComplete:
		return runPostToolUseCompleteResolved(root, payload)
	case HookHandlerPostToolUseStrict:
		return runPostToolUseCompleteStrictResolved(root, payload)
	case HookHandlerDevinPostToolUse:
		return runDevinPostToolUseResolved(root, payload)
	case HookHandlerCodexPostToolUse:
		return runCodexPostToolUseResolved(root, payload)
	case HookHandlerCodexPermission:
		return runCodexPermissionResolved(root, payload, evaluator, stopCache)
	case HookHandlerCodexSubagentStop:
		return runCodexSubagentStopResolved(root, payload, evaluator, stopCache)
	case HookHandlerMCPBefore:
		return runMCPBeforeResolved(root, payload, true, true, evaluator, stopCache)
	case HookHandlerMCPAfter:
		return runMCPAfterResolved(root, payload, true, evaluator)
	case HookHandlerMCPAwarePreToolUse:
		return runMCPBeforeResolved(root, payload, false, preToolCallReplayable(request.RuntimeEvent), evaluator, stopCache)
	case HookHandlerMCPAwarePostToolUse:
		return runMCPAfterResolved(root, payload, false, evaluator)
	case HookHandlerStop:
		return runStopResolvedClosing(root, payload, normalizeRuntimeName(request.RuntimeEvent), evaluator, stopCache, excuseGate{check: request.CheckExcuse, until: request.AnswerBy}, (*os.File).Close)
	case HookHandlerClaudeSubagentStart:
		return runClaudeSubagentStart(root, payload, evaluator)
	case HookHandlerClaudeSubagentStop:
		return runClaudeSubagentStop(root, payload, evaluator, stopCache, excuseGate{check: request.CheckExcuse, until: request.AnswerBy})
	case HookHandlerSessionEnd:
		return runSessionEndResolved(root, payload)
	case HookHandlerPostCompaction:
		return runPostCompactionResolved(root, payload, normalizeRuntimeName(request.RuntimeEvent), evaluator)
	case HookHandlerAntigravityPreInvoke:
		return runAntigravityPreInvocationResolved(root, payload)
	case HookHandlerAntigravityPreTool:
		return runAntigravityPreToolUseResolved(root, payload, evaluator, stopCache)
	case HookHandlerAntigravityPostTool:
		return runAntigravityPostToolUseResolved(root, payload)
	case HookHandlerAntigravityPostInvoke:
		return runAntigravityPostInvocationResolved(root, payload)
	case HookHandlerAntigravityStop:
		return runAntigravityStopResolved(root, payload, normalizeRuntimeName(request.RuntimeEvent), evaluator, stopCache)
	default:
		return Result{ExitCode: 1, Stderr: "reconc hook: unsupported normalized handler"}
	}
}
