package agentsession

import (
	stderrors "errors"
	"fmt"
	"strings"

	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/filelock"
)

// errStopInputsUnstable marks a Stop whose inputs kept changing across the
// bounded evaluation retries. A concurrent process can cause that, and so can a
// check that rewrites its own inputs.
var errStopInputsUnstable = stderrors.New("stop inputs changed")

// errStopTerminalStateMoved marks a Stop whose terminal repository state changed
// after its clean evaluation.
var errStopTerminalStateMoved = stderrors.New("terminal repository state changed during Stop evaluation")

// errStopGitUnverified marks a Stop that cannot see what changed.
var errStopGitUnverified = stderrors.New("the Git status could not be verified")

const (
	// unverifiableStopMarker is the block key of every unverifiable Stop.
	unverifiableStopMarker = "unverifiable-stop"

	policySourceRepairHint = "Commands and other edits stay blocked while a policy source is invalid. Correct that file with your edit tool, then run `reconc refresh .` on its own. If the policy protects the file, ask the operator."

	movingInputsHint = "A concurrent process or a check that rewrites its own inputs can cause this. Wait until other work finishes, or ask the operator to fix the check, then stop again."

	gitUnverifiedHint = "Changes would pass unseen. Make `git status` answer without a warning, for example by adding a directory it cannot read to .gitignore, then stop again."

	// gitOwnerHint follows the command that Git itself names for a repository of another
	// user, as in a container.
	gitOwnerHint = "Changes would pass unseen. That command changes the Git configuration of the user, so ask them to run it, then stop again."

	hostLimitHint = "Reconc stopped it when its host time budget ran out: a policy script, Git, or a session lock needed longer. `reconc done .` checks without that limit; if a policy script is too slow, ask the operator to shorten it."

	// stopFailureDetailMaxBytes bounds one failure detail that reaches the agent.
	stopFailureDetailMaxBytes = 1024

	// unverifiableStopReleaseBranch names the release in the repository run log.
	unverifiableStopReleaseBranch = "unverifiable_released_uncertified"
)

// boundStopResult keeps a Stop diagnostic within what the host route delivers
// on stderr, whichever path produced it.
func boundStopResult(result Result) Result {
	result.Stderr = truncateBytes(result.Stderr, stopFeedbackMaxBytes)
	return result
}

func isPolicySourceError(err error) bool {
	var sourceErr *rerrors.PolicySourceError
	var ruleErr *rerrors.RuleValidationError
	return stderrors.As(err, &sourceErr) || stderrors.As(err, &ruleErr)
}

func policySourceBlockMessage(surface string, err error) string {
	return "reconc hook (" + surface + "): " + truncateBytes(err.Error(), stopFailureDetailMaxBytes) + ". " + policySourceRepairHint
}

// preCheckFailureMessage names the reachable repair when a pre-tool check failed
// on an invalid policy source. Everything stays blocked in that state.
func preCheckFailureMessage(surface, check string, err error) string {
	if isPolicySourceError(err) {
		return policySourceBlockMessage(surface, err)
	}
	return fmt.Sprintf("reconc hook (%s): %s failed: %s", surface, check, truncateBytes(err.Error(), stopFailureDetailMaxBytes))
}

// unverifiableStopResult decides a Stop whose policy cannot be evaluated. The
// first Stop holds the session so the agent sees why and can repair what it is
// able to. Holding it again would only loop, so the next one ends the session as uncertified: it
// is never reported as clean, and the commit gate still evaluates the
// repository. With repository run enabled the release enters the run log.
// Strict continuation hosts keep their no-release contract.
func unverifiableStopResult(root string, payload *HookPayload, runtimeName, message string) Result {
	held := Result{ExitCode: 2, Stderr: message}
	if payload.StrictContinuation {
		return held
	}
	release := false
	_, err := ensureSessionStateResolved(root, payload.SessionID)
	if err == nil {
		release, err = settleStop(root, payload.SessionID, unverifiableStopMarker, false)
	}
	// Without durable state only the host knows that it already continued.
	if !release && (err == nil || !payload.StopHookActive) {
		return held
	}
	notice := ReleaseNoticePrefix + " Reconc could not evaluate the policy."
	released := joinStderr(notice, message+" Stop released as uncertified.")
	run, err := loadRepositoryRunStateResolved(root)
	if err == nil && repositoryRunEnabled(run) {
		err = logRunStopDecision(root, unverifiableStopReleaseBranch, payload, runtimeName, run, run, false, 0)
	}
	return Result{ExitCode: 0, Notice: notice, Stderr: joinStderr(released, bestEffortStopDecisionDiagnostic(err))}
}

func stopInputsMoving(err error) bool {
	return stderrors.Is(err, errStopInputsUnstable) || stderrors.Is(err, errStopTerminalStateMoved)
}

// stopFinalizeFailureResult maps a failed terminal check to its host response.
func stopFinalizeFailureResult(root string, payload *HookPayload, runtimeName string, backgroundWork int, err error) Result {
	if stopInputsMoving(err) {
		return stopCheckFailureResult(root, payload, runtimeName, backgroundWork, err)
	}
	return Result{ExitCode: 2, Stderr: "reconc hook (stop): finalize clean Stop: " + truncateBytes(err.Error(), stopFailureDetailMaxBytes)}
}

// stopCheckFailureResult maps a failed Stop policy check to its host response.
func stopCheckFailureResult(root string, payload *HookPayload, runtimeName string, backgroundWork int, err error) Result {
	detail := truncateBytes(err.Error(), stopFailureDetailMaxBytes)
	switch {
	case isLockfileError(err):
		// The pre-tool route admits the repair this message names. An agent that
		// cannot complete it, because the policy itself does not compile, must
		// still be able to end.
		return unverifiableStopResult(root, payload, runtimeName, lockfileBlockMessage("stop", err))
	case isPolicySourceError(err):
		return unverifiableStopResult(root, payload, runtimeName, policySourceBlockMessage("stop", err))
	case stderrors.Is(err, errStopGitUnverified):
		hint := gitUnverifiedHint
		if strings.Contains(detail, "safe.directory") {
			hint = gitOwnerHint
		}
		return unverifiableStopResult(root, payload, runtimeName, "reconc hook (stop): "+detail+". "+hint)
	case stopInputsMoving(err) && backgroundWork > 0:
		// Such a Stop pauses the session; the host fires another Stop after that
		// work settles, and that Stop evaluates the settled repository.
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (stop): %s while %d background task(s) or wakeup(s) run; verification waits for the Stop after that work settles", detail, backgroundWork)}
	case stopInputsMoving(err):
		return unverifiableStopResult(root, payload, runtimeName, fmt.Sprintf("reconc hook (stop): %s. %s", detail, movingInputsHint))
	}
	return stopFailureResult(root, payload, runtimeName, "check failed", err)
}

// stopFailureResult holds a Stop that failed. Damaged state stays closed until
// someone repairs it. A machine that is too slow, too busy, or out of space is
// nothing the agent can answer for, so that hold ends like every other one.
func stopFailureResult(root string, payload *HookPayload, runtimeName, step string, err error) Result {
	message := "reconc hook (stop): " + step + ": " + truncateBytes(err.Error(), stopFailureDetailMaxBytes)
	if hookRequestBudgetElapsed() {
		return unverifiableStopResult(root, payload, runtimeName, message+". "+hostLimitHint)
	}
	for _, cause := range append([]error{filelock.ErrLockTimeout}, noSpaceErrors...) {
		if stderrors.Is(err, cause) {
			return unverifiableStopResult(root, payload, runtimeName, message)
		}
	}
	return Result{ExitCode: 2, Stderr: message}
}
