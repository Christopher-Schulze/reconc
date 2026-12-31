package agentsession

import (
	"strings"

	"reconc.dev/reconc/internal/excuse"
	"reconc.dev/reconc/internal/runtime"
)

// runClaudeSubagentStart gives a child agent the lines that its parent read at the start.
func runClaudeSubagentStart(root string, body []byte, evaluator *runtime.Evaluator) Result {
	result := runPassiveEventResolved(root, body)
	note := startNotes(root, "claude", evaluator)
	if note == "" || result.Err != nil {
		return result
	}
	output, err := contextOutput("SubagentStart", note)
	if err != nil {
		return resultWithEncodingError(result, err)
	}
	result.Stdout = output
	return result
}

// runClaudeSubagentStop checks a reason that a child agent of Claude Code gives for a failing
// test. A child shares the session of its parent, so its work is judged when the parent ends.
// It is held here once, if its reason does not hold, because it still knows the work.
func runClaudeSubagentStop(root string, body []byte, evaluator *runtime.Evaluator, cache *StopDecisionCache, excuses excuseGate) Result {
	result := runPassiveEventResolved(root, body)
	payload, err := ParsePayload(body)
	if err != nil || excuses.check == nil || payload.StopHookActive {
		return result
	}
	message, sent := lastMessage(payload)
	if !sent || !excuse.Read(message).Has(excuse.Older, excuse.Unrelated, excuse.Environment, excuse.Contradicts) {
		return result
	}
	warn := func(err error) Result {
		result.Stderr = joinStderr(result.Stderr, "reconc subagent stop (warn): "+truncateBytes(err.Error(), stopFailureDetailMaxBytes))
		return result
	}
	state, err := inspectSessionStateResolved(root, payload.SessionID)
	if err != nil {
		return warn(err)
	}
	if state, err = loadCompleteSessionEvidence(root, state); err != nil {
		return warn(err)
	}
	checked, err := checkStopPolicy(root, state, evaluator, cache, nil, nil)
	if err != nil {
		return warn(err)
	}
	var held []string
	for _, violation := range blockingViolations(checked.Report) {
		points, refused := handoffResult(root, state.SessionID, violation)
		if len(points) > 0 {
			continue
		}
		if _, reason := excuses.answer(root, state, message, violation, refused); reason != "" {
			held = append(held, reason)
		}
	}
	if len(held) == 0 {
		return result
	}
	return resultWithHookJSON(result, map[string]string{"decision": "block", "reason": boundHostReason(
		"reconc: " + strings.Join(held, " ") + " Repair it and run the tests again, or report what stands in the way.")})
}
