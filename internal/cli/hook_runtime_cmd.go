package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/challengerun"
	"reconc.dev/reconc/internal/grokacp"
	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/usercli"
)

type firstClassRouteReadiness struct {
	entries [3]firstClassRouteReadinessEntry
	count   int
	inspect func(string, string) (hooks.PlatformStatus, error)
}

type firstClassRouteReadinessEntry struct {
	kind   string
	report hooks.PlatformStatus
	err    error
}

func newFirstClassRouteReadiness() *firstClassRouteReadiness {
	return &firstClassRouteReadiness{
		inspect: hooks.InspectPlatform,
	}
}

func (readiness *firstClassRouteReadiness) platform(root, kind string) (hooks.PlatformStatus, error) {
	for index := 0; index < readiness.count; index++ {
		if readiness.entries[index].kind == kind {
			return readiness.entries[index].report, readiness.entries[index].err
		}
	}
	report, err := readiness.inspect(root, kind)
	if readiness.count < len(readiness.entries) {
		readiness.entries[readiness.count] = firstClassRouteReadinessEntry{kind: kind, report: report, err: err}
		readiness.count++
	}
	return report, err
}

// devinOwnsEvent defers a compatible duplicate to the first-class Devin route.
// A payload marker proves the event came from Devin. The inherited
// DEVIN_PROJECT_DIR alone suffices only for non-blocking routes: any process
// started from a Devin shell carries it, and a blocking Claude, Codex or
// Cursor gate must never be skipped on the environment alone.
func devinOwnsEvent(route hooks.RuntimeRoute, payload []byte, repo string) bool {
	if agentsession.PayloadMarkedDevin(payload) {
		return true
	}
	return route.ErrorPolicy != hooks.FailureBlock && agentsession.PayloadLooksLikeDevin(payload, repo)
}

// dedupToFirstClassRoute defers a compatible duplicate only when the configured
// first-class hooks evaluate the same call; any other call is gated here.
func dedupToFirstClassRoute(readiness *firstClassRouteReadiness, root agentsession.ResolvedRepoRoot, route hooks.RuntimeRoute, payload []byte, firstClassKind, event string, stderr io.Writer) bool {
	if !hooks.FirstClassRouteCovers(firstClassKind, route, agentsession.PayloadToolName(payload)) {
		return false
	}
	report, err := readiness.platform(root.Path(), firstClassKind)
	if err != nil || report.State != hooks.StateConfigured {
		return false
	}
	fmt.Fprintf(stderr, "reconc hook runtime: %s deduplicated; first-class %s owns this event\n", event, report.TargetPath)
	if err := agentsession.RecordHookLivenessResolved(root, route.PlatformKind, event); err != nil {
		fmt.Fprintf(stderr, "reconc hook liveness (warn): %s\n", err)
	}
	return true
}

// runKimiCodeRuntime is the global Kimi Code hook entry point. It no-ops
// outside repositories with an explicit Reconc config, then delegates the
// discovered root to the ordinary registry runtime.
func runKimiCodeRuntime(args []string, stdout, stderr io.Writer) error {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, "Usage: reconc hook kimi-runtime receipt-v1 <event>   (internal; reads JSON from stdin)")
		return nil
	}
	if len(args) != 2 || args[0] != hooks.KimiCodeRuntimeContract {
		return &CLIError{ExitCode: 1, Message: "reconc hook kimi-runtime: expected receipt-v1 <event>; reinstall Kimi Code hooks with the intended Reconc binary"}
	}
	event := args[1]
	route, ok := hooks.RuntimeEvent(event)
	if !ok || route.PlatformKind != hooks.KindKimiCode {
		return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc hook kimi-runtime: unknown Kimi Code event %q", event)}
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "reconc hook kimi-runtime warning: resolve working directory: "+err.Error())
		return nil
	}
	discovery, err := ingest.DiscoverGoverningPolicyRepo(cwd)
	if err != nil {
		fmt.Fprintln(stderr, "reconc hook kimi-runtime warning: discover repository: "+err.Error())
		return nil
	}
	if !discovery.Discovered || discovery.ConfigPath == nil {
		return nil
	}
	if _, err := usercli.VerifyRunningReceiptIdentity(); err != nil {
		return &CLIError{
			ExitCode: 2,
			Message:  "reconc hook kimi-runtime: running executable is not bound to a valid installation receipt: " + err.Error() + "; run `reconc doctor --global`, repair with `install-cli`, then restart Kimi Code CLI",
		}
	}
	return runHookRuntime([]string{event, discovery.RepoRoot}, stdout, stderr)
}

// lowerObservationHookPriority is replaced in tests, because the change stays
// with the process.
var lowerObservationHookPriority = lowerObservationHookPriorityBestEffort

// Design anchor: the threat model in docs/architecture.md#threat-model-hook-runtime
// specifies the behaviour for every failure mode (fail-closed vs
// fail-open per event, max payload size, depth limits, timeout).
// runHookRuntime is the single enforcement point for those contracts.
func runHookRuntime(args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		if isObservationOnlyHookEvent(args[0]) {
			// A process cannot raise its priority again. Only one that ends with
			// this event may lower it; a resident worker decides later calls too.
			lowerObservationHookPriority()
		}
		defer beginHookRequestBudget(args[0])()
	}
	return runHookRuntimeWithInput(args, os.Stdin, stdout, stderr)
}

// hookRouteTimeout is the host's time budget for a runtime event's route.
var hookRouteTimeout = hooks.RuntimeEventTimeout

// beginHookRequestBudget bounds the hook request this process serves next by
// the host's budget for event, so its lock and Git waits and its policy
// evaluation end before the host kills the hook. The returned call ends it.
func beginHookRequestBudget(event string) (end func()) {
	budget, ok := hookRouteTimeout(event)
	if !ok {
		return func() {}
	}
	// Only the comparison behind a reason takes longer, and it has a bound of its own.
	budget = min(budget, hooks.StopSeconds*time.Second)
	return agentsession.BeginHookRequest(time.Now().Add(hookWaitBudget(budget)))
}

// hookWaitBudget keeps a tenth of the host budget, at least half a second, for
// Reconc to report an exhausted wait before the host kills the hook.
// takeHookLimit returns when the host needs the answer to a Stop: the limit that the installed
// hook names, or the one that hooks of an earlier version have. The variable does not reach
// the tests that a comparison runs.
func takeHookLimit(started time.Time) (time.Time, error) {
	seconds := hooks.StopSeconds
	if given := os.Getenv(hooks.HookSecondsEnv); given != "" {
		if number, err := strconv.Atoi(given); err == nil && number > 0 && number <= hooks.CheckedStopSeconds {
			seconds = number
		}
		if err := os.Unsetenv(hooks.HookSecondsEnv); err != nil {
			return time.Time{}, fmt.Errorf("take the limit of the hook: %w", err)
		}
	}
	return started.Add(hookWaitBudget(time.Duration(seconds) * time.Second)), nil
}

func hookWaitBudget(budget time.Duration) time.Duration {
	return budget - max(budget/10, 500*time.Millisecond)
}

func runHookRuntimeWithInput(args []string, input io.Reader, stdout, stderr io.Writer) error {
	return runHookRuntimeWithResolver(args, input, stdout, stderr, agentsession.ResolveRepoRootRef)
}

func runHookRuntimeWithResolver(
	args []string,
	input io.Reader,
	stdout, stderr io.Writer,
	resolveRoot func(string) (agentsession.ResolvedRepoRoot, error),
) error {
	return runHookRuntimeWithResolverAndEvaluator(args, input, stdout, stderr, resolveRoot,
		runtime.NewEvaluatorWithPlanFreshnessFile(agentsession.PlanFreshnessPath))
}

func runHookRuntimeWithResolverAndEvaluator(
	args []string,
	input io.Reader,
	stdout, stderr io.Writer,
	resolveRoot func(string) (agentsession.ResolvedRepoRoot, error),
	evaluator *runtime.Evaluator,
) error {
	return runHookRuntimeWithResolverEvaluatorAndStopCache(args, input, stdout, stderr, resolveRoot, evaluator, nil)
}

func runHookRuntimeWithResolverEvaluatorAndStopCache(
	args []string,
	input io.Reader,
	stdout, stderr io.Writer,
	resolveRoot func(string) (agentsession.ResolvedRepoRoot, error),
	evaluator *runtime.Evaluator,
	stopCache *agentsession.StopDecisionCache,
) error {
	if len(args) == 0 {
		return &CLIError{ExitCode: 1, Message: "reconc hook runtime: missing <event> <repo>"}
	}
	for _, a := range args {
		if a == "-h" || a == "--help" {
			fmt.Fprintln(stdout, "Usage: reconc hook runtime <event> <repo>   (reads JSON from stdin)")
			fmt.Fprintln(stdout, "")
			fmt.Fprintln(stdout, "Events:")
			for _, event := range hooks.RuntimeEvents() {
				fmt.Fprintln(stdout, "  "+event)
			}
			return nil
		}
	}
	if len(args) < 2 {
		return &CLIError{ExitCode: 1, Message: "reconc hook runtime: expected <event> <repo>"}
	}
	started := time.Now()
	event := args[0]
	repo := args[1]
	route, knownEvent := hooks.RuntimeEvent(event)
	if !knownEvent {
		return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc hook runtime: unknown event %q", event)}
	}
	timing := newHookRuntimeTiming(event, stderr)
	exitCode := 0
	defer func() {
		timing.finish(exitCode)
	}()

	payload, err := agentsession.ReadPayload(input)
	if err != nil {
		exitCode, err = emitHookRuntimeFailure(adaptHookRuntimeFailure(route, hookRuntimeFailurePayloadRead, err), stdout, stderr)
		return err
	}
	timing.mark("payload_read")
	root, err := resolveRoot(repo)
	if err != nil {
		exitCode, err = emitHookRuntimeFailure(adaptHookRuntimeFailure(route, hookRuntimeFailureRootResolve, err), stdout, stderr)
		return err
	}
	repo = root.Path()
	project := root
	timing.mark("root_resolve")
	if route.PlatformKind == hooks.KindClaudeCode && agentsession.HasLinkedWorktrees(repo) {
		// ${CLAUDE_PROJECT_DIR} stays on the main checkout after Claude enters
		// a worktree; cwd follows the session, so its linked worktree is the
		// checkout the policy must describe, provided that worktree's policy
		// keeps every project rule. Without a registered worktree the payload
		// is not decoded for it.
		var location struct {
			Cwd string `json:"cwd"`
		}
		if json.Unmarshal(payload, &location) == nil {
			worktree, worktreeErr := agentsession.ClaudeWorktreeRoot(repo, location.Cwd)
			if worktreeErr == nil && worktree != "" {
				root, worktreeErr = resolveRoot(worktree)
			}
			if worktreeErr != nil {
				exitCode, err = emitHookRuntimeFailure(adaptHookRuntimeFailure(route, hookRuntimeFailureRootResolve, worktreeErr), stdout, stderr)
				return err
			}
			repo = root.Path()
		}
	}
	readiness := newFirstClassRouteReadiness()
	if route.PlatformKind != hooks.KindCursor && agentsession.PayloadLooksLikeCursor(payload) {
		if dedupToFirstClassRoute(readiness, root, route, payload, hooks.KindCursor, event, stderr) {
			return nil
		}
	}
	if route.PlatformKind != hooks.KindDevinCLI && devinOwnsEvent(route, payload, repo) {
		if dedupToFirstClassRoute(readiness, root, route, payload, hooks.KindDevinCLI, event, stderr) {
			return nil
		}
	}
	if route.PlatformKind != hooks.KindGrok && agentsession.PayloadLooksLikeGrok(payload) {
		if dedupToFirstClassRoute(readiness, root, route, payload, hooks.KindGrok, event, stderr) {
			return nil
		}
	}
	if route.PlatformKind != hooks.KindGitHubCopilot && agentsession.PayloadLooksLikeGitHubCopilot(payload) {
		if dedupToFirstClassRoute(readiness, root, route, payload, hooks.KindGitHubCopilot, event, stderr) {
			return nil
		}
	}
	parentSession := ""
	if route.PlatformKind == hooks.KindCodex {
		parentSession = agentsession.CodexParentSession(payload)
		payload, err = agentsession.NormalizeCodexPayload(event, payload)
		if err != nil {
			exitCode, err = emitHookRuntimeFailure(adaptHookRuntimeFailure(route, hookRuntimeFailurePayloadValidate, err), stdout, stderr)
			return err
		}
	}
	if platform, namespaced := namespacedMCPPlatform(route); namespaced {
		// Claude Code and Codex route their `mcp__<server>__<tool>` namespace
		// into the MCP path on generic tool events. Every other event on those
		// hosts keeps the host payload untouched.
		payload, err = agentsession.NormalizeNamespacedMCPPayload(platform, route.Event == hooks.EventMCPBefore, payload)
		timing.mark("namespaced_mcp_normalize")
	}
	switch route.PlatformKind {
	case hooks.KindCursor:
		payload, err = agentsession.NormalizeCursorPayload(event, payload)
		timing.mark("cursor_normalize")
	case hooks.KindDevinCLI:
		payload, err = agentsession.NormalizeDevinPayload(event, payload, repo)
		timing.mark("devin_normalize")
	case hooks.KindGitHubCopilot:
		payload, err = agentsession.NormalizeGitHubCopilotPayload(event, payload, repo)
		timing.mark("copilot_normalize")
	case hooks.KindGrok:
		payload, err = agentsession.NormalizeGrokPayload(event, payload, repo)
		timing.mark("grok_normalize")
	case hooks.KindKimiCode:
		payload, err = agentsession.NormalizeKimiCodePayload(event, payload, repo)
		timing.mark("kimi_code_normalize")
	case hooks.KindOMP:
		payload, err = agentsession.NormalizeOMPPayload(event, payload, repo)
		timing.mark("omp_normalize")
	case hooks.KindDSH:
		payload, err = agentsession.NormalizeDSHPayload(event, payload, repo)
		timing.mark("dsh_normalize")
	case hooks.KindPi:
		payload, err = agentsession.NormalizePiPayload(event, payload, repo)
		timing.mark("pi_normalize")
	case hooks.KindZCode:
		payload, err = agentsession.NormalizeZCodePayload(event, payload, repo)
		timing.mark("zcode_normalize")
	}
	if err != nil {
		exitCode, err = emitHookRuntimeFailure(adaptHookRuntimeFailure(route, hookRuntimeFailurePayloadValidate, err), stdout, stderr)
		return err
	}
	grokPrepareWarning := ""
	if route.PlatformKind == hooks.KindGrok && event == "grok-stop" {
		prepared, _, prepareErr := grokacp.PrepareStrictTUIStop(payload)
		if prepareErr != nil {
			grokPrepareWarning = "reconc grok strict stop (warn): " + prepareErr.Error()
		} else {
			payload = prepared
		}
		timing.mark("grok_strict_prepare")
	}

	handler, executable := hookHandlerForRoute(event, route)
	if !executable {
		exitCode = 1
		return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc hook runtime: event %q is not executable", event)}
	}
	request := agentsession.HookRequest{
		Root: root, Handler: handler, RuntimeEvent: event, Payload: payload, ParentSession: parentSession, Evaluator: evaluator, StopCache: stopCache,
	}
	if handler == agentsession.HookHandlerStop || handler == agentsession.HookHandlerClaudeSubagentStop {
		if route.PlatformKind == hooks.KindClaudeCode || route.PlatformKind == hooks.KindCodex {
			request.CheckExcuse = checkExcuse
			if request.AnswerBy, err = takeHookLimit(started); err != nil {
				return err
			}
		}
	}
	result := request.Run()
	if route.PlatformKind == hooks.KindClaudeCode && route.Event == hooks.EventStop {
		result = coverClaudeSessionCheckouts(project, root, handler, event, payload, resolveRoot, evaluator, stopCache, result)
	}
	if route.Event == hooks.EventConfigChange && result.ExitCode == 0 && result.Err == nil {
		result = decideConfigChange(repo, payload, result)
	}
	if result.ExitCode != 0 && strings.Contains(result.Stderr, runtime.ErrNotSetUp.Error()) {
		result.Stderr += "; this hook stops you until then, so ask the user to run it in a terminal"
	}
	timing.recordPolicyDecision(result)
	timing.mark("handler")
	if result.Err != nil {
		if result.ExitCode == 0 {
			result.ExitCode = 2
		}
		if !strings.Contains(result.Stderr, result.Err.Error()) {
			if result.Stderr != "" {
				result.Stderr += "; "
			}
			result.Stderr += "reconc hook encoding failure: " + result.Err.Error()
		}
	}
	if result.Err == nil && result.ExitCode != 0 && route.ErrorPolicy == hooks.FailureAllow {
		result.ExitCode = 0
	}
	if grokPrepareWarning != "" {
		if result.Stderr != "" {
			result.Stderr += "; "
		}
		result.Stderr += grokPrepareWarning
	}
	if err := agentsession.RecordHookLivenessResolved(root, route.PlatformKind, event); err != nil {
		if result.Stderr != "" {
			result.Stderr += "; "
		}
		result.Stderr += "reconc hook liveness (warn): " + err.Error()
	}
	switch route.PlatformKind {
	case hooks.KindClaudeCode:
		result = agentsession.AdaptNotice(result)
		if route.Event == hooks.EventStop {
			result = agentsession.AdaptClaudeStopResult(result)
		}
		if route.Event == hooks.EventPostCompaction {
			hookEventName := "PostCompact"
			if event == "claude-compaction-recovery" {
				hookEventName = "SessionStart"
			}
			result = agentsession.AdaptPostCompactionResult(result, hookEventName)
			timing.mark("claude_compaction_adapt")
		}
	case hooks.KindCodex:
		result = agentsession.AdaptNotice(result)
		if route.Event == hooks.EventPostCompaction {
			if event == "codex-compaction-recovery" {
				result = agentsession.AdaptPostCompactionResult(result, "SessionStart")
			} else {
				result = agentsession.AdaptCodexCompactionResult(result)
			}
			timing.mark("codex_compaction_adapt")
		}
	case hooks.KindCursor:
		result = agentsession.AdaptCursorResult(event, result)
		timing.mark("cursor_adapt")
	case hooks.KindDevinCLI:
		result = agentsession.AdaptDevinResult(event, result)
		timing.mark("devin_adapt")
	case hooks.KindGitHubCopilot:
		result = agentsession.AdaptGitHubCopilotResult(event, result)
		timing.mark("copilot_adapt")
	case hooks.KindGrok:
		if event == "grok-stop" {
			if note := grokacp.SteerTUIStop(repo, payload, result); note != "" {
				if result.Stderr != "" {
					result.Stderr += "; "
				}
				result.Stderr += note
			}
			timing.mark("grok_steer")
		}
		result = agentsession.AdaptGrokResult(event, result)
		timing.mark("grok_adapt")
	case hooks.KindKimiCode:
		result = agentsession.AdaptKimiCodeResult(event, result)
		timing.mark("kimi_code_adapt")
	}
	if result.Err != nil {
		if !strings.Contains(result.Stderr, result.Err.Error()) {
			if result.Stderr != "" {
				result.Stderr += "; "
			}
			result.Stderr += "reconc hook encoding failure: " + result.Err.Error()
		}
		if result.Stdout == "" {
			result.ExitCode = 2
		}
	}
	result = boundHookResult(result, route)
	if result.Err != nil {
		timing.policyDecision = ""
	}

	result.ExitCode = emitHookRuntimeDecision(route, result, stdout, stderr)
	if result.ExitCode != 0 {
		exitCode = result.ExitCode
		return &CLIError{ExitCode: result.ExitCode, Message: ""}
	}
	return nil
}

// checkExcuse compares the failing tests with the start of the session, as reconc handoff
// does.
func checkExcuse(ctx context.Context, asked agentsession.ExcuseCheck) error {
	_, err := challengerun.Handoff(ctx, challengerun.HandoffOptions{
		Repo: asked.Root, Rule: asked.Rule, Contradicts: asked.Contradicts, Quote: asked.Quote, Flaky: asked.Flaky, NotRun: asked.NotRun, Budget: asked.Budget,
	})
	return err
}

// coverClaudeSessionCheckouts extends a passing Claude Code Stop to every
// other checkout of the project in which the session recorded evidence, so a
// `cd` between the project and its linked worktrees never drops a Stop gate.
// The first checkout that does not pass decides the Stop.
func coverClaudeSessionCheckouts(
	project, evaluated agentsession.ResolvedRepoRoot,
	handler agentsession.HookHandler,
	event string,
	payload []byte,
	resolveRoot func(string) (agentsession.ResolvedRepoRoot, error),
	evaluator *runtime.Evaluator,
	stopCache *agentsession.StopDecisionCache,
	result agentsession.Result,
) agentsession.Result {
	if result.ExitCode != 0 || result.Stdout != "" || result.Err != nil {
		return result
	}
	checkouts, err := agentsession.OtherSessionCheckouts(project.Path(), evaluated.Path(), payload)
	if err != nil {
		return agentsession.Result{ExitCode: 2, Stderr: "reconc hook (stop): find the checkouts this session changed: " + err.Error()}
	}
	for _, checkout := range checkouts {
		root, err := resolveRoot(checkout.Root)
		if err != nil {
			return agentsession.Result{ExitCode: 2, Stderr: fmt.Sprintf("reconc hook (stop): resolve the checkout %s this session changed: %s", checkout.Root, err)}
		}
		if checkout.PolicyGap != "" {
			// The state there counts the held Stops. This checkout passed, which
			// ended its own count.
			return agentsession.HoldStop(root, payload, fmt.Sprintf(
				"reconc hook (stop): this session changed the linked worktree %s and did not prove that work, and the policy there lacks rules of the project: %s. Merge the branch of the project into that worktree, so its work can be judged.",
				checkout.Root, checkout.PolicyGap))
		}
		other := agentsession.HookRequest{
			Root: root, Handler: handler, RuntimeEvent: event, Payload: payload, Evaluator: evaluator, StopCache: stopCache,
		}.Run()
		if other.ExitCode != 0 || other.Stdout != "" || other.Err != nil {
			return agentsession.InOtherCheckout(other, checkout.Root)
		}
		if other.Stderr != "" {
			if result.Stderr != "" {
				result.Stderr += "; "
			}
			result.Stderr += other.Stderr
			if result.Notice == "" {
				result.Notice = other.Notice
			}
		}
	}
	return result
}

// decideConfigChange blocks a Claude Code settings change that would stop
// Reconc's hooks; exit 2 keeps the running session on its current settings.
// A change Reconc cannot evaluate is blocked as well (fail closed).
func decideConfigChange(repo string, payload []byte, observed agentsession.Result) agentsession.Result {
	var change struct {
		Source string `json:"source"`
	}
	if err := json.Unmarshal(payload, &change); err != nil {
		return agentsession.Result{ExitCode: 2, Stderr: "reconc hook: ConfigChange payload is not a JSON object: " + err.Error()}
	}
	reason, err := hooks.ClaudeConfigChangeBlockReason(repo, change.Source)
	if err != nil {
		return agentsession.Result{ExitCode: 2, Stderr: "reconc hook: evaluate ConfigChange: " + err.Error()}
	}
	if reason != "" {
		return agentsession.Result{ExitCode: 2, Stderr: reason}
	}
	return observed
}

// emitHookRuntimeDecision writes the result and returns the exit code to
// report. Several hosts read a deny from stdout with exit 0, so a blocking
// route whose stdout never reached the host must not exit 0, which those hosts
// read as allow.
func emitHookRuntimeDecision(route hooks.RuntimeRoute, result agentsession.Result, stdout, stderr io.Writer) int {
	if err := emitHookRuntimeResult(result, stdout, stderr); err != nil && result.ExitCode == 0 && route.ErrorPolicy == hooks.FailureBlock {
		fmt.Fprintln(stderr, "reconc hook runtime: write hook decision: "+err.Error())
		return 2
	}
	return result.ExitCode
}

// emitHookRuntimeResult owns the one-byte terminal framing included by every
// non-empty stdout or stderr stream in the route output budget. It reports a
// failed stdout write, which may have carried the host decision.
func emitHookRuntimeResult(result agentsession.Result, stdout, stderr io.Writer) error {
	var stdoutErr error
	if result.Stdout != "" {
		_, stdoutErr = fmt.Fprintln(stdout, result.Stdout)
	}
	if result.Stderr != "" {
		fmt.Fprintln(stderr, result.Stderr)
	}
	return stdoutErr
}

type hookRuntimeFailureStage string

const (
	hookRuntimeFailurePayloadRead     hookRuntimeFailureStage = "read the hook payload"
	hookRuntimeFailureRootResolve     hookRuntimeFailureStage = "resolve the repository root"
	hookRuntimeFailurePayloadValidate hookRuntimeFailureStage = "validate the hook payload"
)

type hookRuntimeFailureAdaptation struct {
	exitCode          int
	stdout            string
	stderr            string
	cliError          string
	stdoutWriteAction string
}

// adaptHookRuntimeFailure is the side-effect-free owner of host transport
// behavior for failures before handler execution.
func adaptHookRuntimeFailure(route hooks.RuntimeRoute, stage hookRuntimeFailureStage, err error) hookRuntimeFailureAdaptation {
	diagnostic := hookRuntimeBoundaryDiagnostic(route.PlatformKind, stage, err)
	if route.PlatformKind == hooks.KindClaudeCode && route.Event == hooks.EventStop {
		// A JSON decision keeps the block even when the diagnostic names a
		// missing file, which Claude otherwise treats as non-blocking.
		body, encodeErr := json.Marshal(agentsession.ClaudeStopBlock(diagnostic))
		if encodeErr != nil {
			return hookRuntimeFailureAdaptation{exitCode: 2, cliError: "reconc hook runtime: encode Claude Code block response: " + encodeErr.Error()}
		}
		return hookRuntimeFailureAdaptation{
			exitCode: 2, stdout: string(body), cliError: "reconc hook runtime: " + diagnostic,
			stdoutWriteAction: "write Claude Code block response",
		}
	}
	if decision := hooks.FailureDecision(route, strings.TrimSpace(diagnostic)); decision != nil {
		body, encodeErr := json.Marshal(decision)
		if encodeErr != nil {
			return hookRuntimeFailureAdaptation{exitCode: 2, cliError: "reconc hook runtime: encode failure decision: " + encodeErr.Error()}
		}
		return hookRuntimeFailureAdaptation{stdout: string(body), stdoutWriteAction: "write failure decision"}
	}
	if route.ErrorPolicy == hooks.FailureBlock {
		return hookRuntimeFailureAdaptation{exitCode: 2, cliError: "reconc hook runtime: " + diagnostic}
	}
	return hookRuntimeFailureAdaptation{stderr: "reconc hook runtime warning: " + diagnostic}
}

func emitHookRuntimeFailure(adaptation hookRuntimeFailureAdaptation, stdout, stderr io.Writer) (int, error) {
	if adaptation.stdout != "" {
		if _, err := fmt.Fprintln(stdout, adaptation.stdout); err != nil {
			return 2, &CLIError{ExitCode: 2, Message: "reconc hook runtime: " + adaptation.stdoutWriteAction + ": " + err.Error()}
		}
	}
	if adaptation.stderr != "" {
		fmt.Fprintln(stderr, adaptation.stderr)
	}
	if adaptation.exitCode != 0 {
		return adaptation.exitCode, &CLIError{ExitCode: adaptation.exitCode, Message: adaptation.cliError}
	}
	return 0, nil
}

func hookRuntimeBoundaryDiagnostic(platformKind string, operation hookRuntimeFailureStage, err error) string {
	if platformKind == hooks.KindDevinCLI && errors.Is(err, agentsession.ErrDevinUnsupportedTool) {
		return "Reconc blocked an unsupported Devin tool; process input and MCP dispatch need a verified native envelope."
	}
	displayName := map[string]string{
		hooks.KindCursor:        "Cursor",
		hooks.KindDevinCLI:      "Devin CLI",
		hooks.KindGitHubCopilot: "GitHub Copilot",
		hooks.KindGrok:          "Grok",
		hooks.KindAntigravity:   "Antigravity",
	}[platformKind]
	if displayName != "" {
		return fmt.Sprintf("Reconc could not safely %s for %s.", operation, displayName)
	}
	if err == nil {
		return "Reconc hook runtime failed without a diagnostic."
	}
	return err.Error()
}

// namespacedMCPPlatform reports the MCP policy platform for hosts that publish
// MCP calls as namespaced generic tool calls instead of a dedicated host event.
func namespacedMCPPlatform(route hooks.RuntimeRoute) (policy.MCPPlatform, bool) {
	if route.Event != hooks.EventMCPBefore && route.Event != hooks.EventMCPAfter {
		return "", false
	}
	switch route.PlatformKind {
	case hooks.KindClaudeCode:
		return policy.MCPPlatformClaudeCode, true
	case hooks.KindCodex:
		return policy.MCPPlatformCodex, true
	default:
		return "", false
	}
}

func hookHandlerForRoute(event string, route hooks.RuntimeRoute) (agentsession.HookHandler, bool) {
	if route.PlatformKind == hooks.KindDSH && (route.Event == hooks.EventPostToolUse || route.Event == hooks.EventPostToolUseFailure) {
		// DSH exposes a transformed final result, not tool-body success proof.
		return agentsession.HookHandlerPassive, true
	}
	if route.PlatformKind == hooks.KindAntigravity {
		switch event {
		case "antigravity-pre-invocation":
			return agentsession.HookHandlerAntigravityPreInvoke, true
		case "antigravity-pre-tool-use":
			return agentsession.HookHandlerAntigravityPreTool, true
		case "antigravity-post-tool-use":
			return agentsession.HookHandlerAntigravityPostTool, true
		case "antigravity-post-invocation":
			return agentsession.HookHandlerAntigravityPostInvoke, true
		case "antigravity-stop":
			return agentsession.HookHandlerAntigravityStop, true
		default:
			return "", false
		}
	}
	switch route.Event {
	case hooks.EventSessionStart:
		return agentsession.HookHandlerSessionStart, true
	case hooks.EventUserPromptSubmit:
		return agentsession.HookHandlerUserPrompt, true
	case hooks.EventPermissionDenied, hooks.EventPermissionResult,
		hooks.EventStopFailure, hooks.EventInterrupt, hooks.EventToolObservation,
		hooks.EventNotification, hooks.EventContinuation, hooks.EventSubagentStart,
		hooks.EventConfigChange:
		if route.PlatformKind == hooks.KindCursor && route.Event == hooks.EventSubagentStart {
			return agentsession.HookHandlerSessionStart, true
		}
		if route.PlatformKind == hooks.KindClaudeCode && route.Event == hooks.EventSubagentStart {
			return agentsession.HookHandlerClaudeSubagentStart, true
		}
		return agentsession.HookHandlerPassive, true
	case hooks.EventWorkspaceOpen:
		return agentsession.HookHandlerWorkspaceOpen, true
	case hooks.EventSubagentStop:
		if route.PlatformKind == hooks.KindClaudeCode {
			return agentsession.HookHandlerClaudeSubagentStop, true
		}
		if route.PlatformKind == hooks.KindCodex {
			return agentsession.HookHandlerCodexSubagentStop, true
		}
		if route.PlatformKind == hooks.KindGitHubCopilot || route.PlatformKind == hooks.KindCursor {
			return agentsession.HookHandlerStop, true
		}
		return agentsession.HookHandlerPassive, true
	case hooks.EventPreCompaction:
		if route.PlatformKind == hooks.KindOpenCode || route.PlatformKind == hooks.KindKilo {
			return agentsession.HookHandlerPostCompaction, true
		}
		return agentsession.HookHandlerPassive, true
	case hooks.EventPreToolUse:
		if route.PlatformKind == hooks.KindDevinCLI {
			return agentsession.HookHandlerDevinPreToolUse, true
		}
		if route.PlatformKind == hooks.KindOpenCode || route.PlatformKind == hooks.KindKilo || route.PlatformKind == hooks.KindOMP || route.PlatformKind == hooks.KindDSH || route.PlatformKind == hooks.KindPi || route.PlatformKind == hooks.KindZCode {
			return agentsession.HookHandlerMCPAwarePreToolUse, true
		}
		return agentsession.HookHandlerPreToolUse, true
	case hooks.EventPermissionRequest:
		if route.PlatformKind == hooks.KindOMP {
			return agentsession.HookHandlerPassive, true
		}
		if route.PlatformKind == hooks.KindCodex {
			return agentsession.HookHandlerCodexPermission, true
		}
		return agentsession.HookHandlerPermissionRequest, true
	case hooks.EventPostToolUse:
		if event == "cursor-post-tool-use" {
			return agentsession.HookHandlerPostToolUseStrict, true
		}
		if event == "opencode-post-tool-use" || event == "kilo-post-tool-use" || event == "omp-post-tool-use" || event == "pi-post-tool-use" || event == "zcode-post-tool-use" {
			return agentsession.HookHandlerMCPAwarePostToolUse, true
		}
		if event == "codex-post-tool-use" {
			return agentsession.HookHandlerCodexPostToolUse, true
		}
		if event == "devin-post-tool-use" {
			return agentsession.HookHandlerDevinPostToolUse, true
		}
		return agentsession.HookHandlerPostToolUse, true
	case hooks.EventPostToolUseFailure:
		if route.PlatformKind == hooks.KindOpenCode || route.PlatformKind == hooks.KindKilo || route.PlatformKind == hooks.KindOMP || route.PlatformKind == hooks.KindPi || route.PlatformKind == hooks.KindZCode {
			return agentsession.HookHandlerMCPAwarePostToolUse, true
		}
		return agentsession.HookHandlerPostToolUseFailure, true
	case hooks.EventMCPBefore:
		return agentsession.HookHandlerMCPBefore, true
	case hooks.EventMCPAfter:
		return agentsession.HookHandlerMCPAfter, true
	case hooks.EventStop:
		return agentsession.HookHandlerStop, true
	case hooks.EventSessionEnd:
		return agentsession.HookHandlerSessionEnd, true
	case hooks.EventPostCompaction:
		if route.PlatformKind == hooks.KindOpenCode || route.PlatformKind == hooks.KindKilo {
			return agentsession.HookHandlerPassive, true
		}
		return agentsession.HookHandlerPostCompaction, true
	default:
		return "", false
	}
}
