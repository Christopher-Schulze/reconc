package agentsession

import "reconc.dev/reconc/internal/runtime"

// The helpers below drive the hook handlers through the same HookRequest the
// CLI dispatches.

func runHandler(repoRoot string, handler HookHandler, payload []byte) Result {
	root, err := ResolveRepoRootRef(repoRoot)
	if err != nil {
		return Result{ExitCode: 2, Stderr: err.Error()}
	}
	return RunHookRequest(root, handler, "", payload)
}

func runHookRequestReusing(root ResolvedRepoRoot, handler HookHandler, runtimeEvent string, payload []byte, evaluator *runtime.Evaluator, stopCache *StopDecisionCache) Result {
	return HookRequest{
		Root: root, Handler: handler, RuntimeEvent: runtimeEvent, Payload: payload, Evaluator: evaluator, StopCache: stopCache,
	}.Run()
}

func RunHookRequest(root ResolvedRepoRoot, handler HookHandler, runtimeEvent string, payload []byte) Result {
	return HookRequest{Root: root, Handler: handler, RuntimeEvent: runtimeEvent, Payload: payload}.Run()
}

func RunPassiveEvent(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerPassive, payload)
}

func RunPreToolUse(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerPreToolUse, payload)
}

func RunPermissionRequest(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerPermissionRequest, payload)
}

func RunPostToolUse(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerPostToolUse, payload)
}

func RunPostToolUseFailure(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerPostToolUseFailure, payload)
}

func RunPostToolUseComplete(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerPostToolUseComplete, payload)
}

func RunPostToolUseCompleteStrict(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerPostToolUseStrict, payload)
}

func RunMCPBefore(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerMCPBefore, payload)
}

func RunMCPAfter(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerMCPAfter, payload)
}

func RunPreToolUseMCPAware(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerMCPAwarePreToolUse, payload)
}

func RunPostToolUseMCPAware(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerMCPAwarePostToolUse, payload)
}

func RunPostCompaction(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerPostCompaction, payload)
}

func RunAntigravityPreInvocation(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerAntigravityPreInvoke, payload)
}

func RunAntigravityPreToolUse(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerAntigravityPreTool, payload)
}

func RunAntigravityPostToolUse(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerAntigravityPostTool, payload)
}

func RunAntigravityPostInvocation(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerAntigravityPostInvoke, payload)
}

func RunAntigravityStop(repoRoot string, payload []byte) Result {
	return runHandler(repoRoot, HookHandlerAntigravityStop, payload)
}

func InitializeSessionState(repoRoot, sessionID string) (SessionState, error) {
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return SessionState{}, err
	}
	return createSessionState(root, sessionID, "", nil)
}

func SaveSessionState(state SessionState) error {
	root, err := ResolveRepoRoot(state.RepoRoot)
	if err != nil {
		return err
	}
	state.RepoRoot = root
	return withSessionLock(root, state.SessionID, func() error {
		return saveSessionStateLocked(state)
	})
}

func ActiveClaims(repoRoot string) ([]string, error) {
	evidence, err := ActiveEvidence(repoRoot)
	return evidence.Claims, err
}

func runDecisionLogPath(repoRoot string) (string, error) {
	root, err := ResolveRepoRoot(repoRoot)
	return runDecisionLogPathResolved(root), err
}

// RecordHookLiveness records at most one timestamp per runtime route every six
// hours. A bounded marker and stable state generation keep the common path
// read-only without trusting a marker for a route that has been trimmed.
func RecordHookLiveness(repoRoot, runtime, event string) error {
	root, err := ResolveRepoRootRef(repoRoot)
	if err != nil {
		return err
	}
	return RecordHookLivenessResolved(root, runtime, event)
}

// EnsureSessionState loads the state for (repo, session_id), creating
// an empty one if missing. Also refreshes the active-session pointer
// so resolveActiveSessionID returns this sessionID next time.
func EnsureSessionState(repoRoot, sessionID string) (SessionState, error) {
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return SessionState{}, err
	}
	return ensureSessionStateResolved(root, sessionID)
}

// CleanupSessionState ends one session (called at SessionEnd). A session with
// unverified writes keeps its state, because a host also ends a session before
// it resumes, clears, or forks it. The corresponding report file is preserved
// so post-session diagnostics remain available.
func CleanupSessionState(repoRoot, sessionID string) error {
	if err := validateSessionID(sessionID); err != nil {
		return err
	}
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return err
	}
	return cleanupSessionStateResolved(root, sessionID)
}

// InspectSessionState reads one session snapshot without acquiring locks,
// creating state directories, normalizing the file on disk, or persisting
// evidence taint. Enforcement callers must continue using LoadSessionState.
func InspectSessionState(repoRoot, sessionID string) (SessionState, error) {
	if err := validateSessionID(sessionID); err != nil {
		return SessionState{}, err
	}
	root, err := ResolveRepoRoot(repoRoot)
	if err != nil {
		return SessionState{}, err
	}
	return inspectSessionStateResolved(root, sessionID)
}

// marshalStateDeterministic serialises SessionState with sorted keys
// (which Go's default json.Marshal does for struct fields anyway) and a
// trailing newline. We dedupe + sort the slice fields first so two
// semantically-equal states produce identical bytes.
func marshalStateDeterministic(state SessionState) ([]byte, error) {
	return marshalNormalizedStateDeterministic(normalizeSessionState(state))
}
