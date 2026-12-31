package agentsession

import (
	"encoding/json"
	"fmt"
	"strings"

	"reconc.dev/reconc/internal/runtime"
)

// maxStopBlocksPerPrompt bounds how often Stop holds one user turn. It stays
// below the continuation caps of the hosts, so no host has to end the loop.
const maxStopBlocksPerPrompt = 3

// ReleaseNoticePrefix starts the line a person sees when a session ends with
// unmet requirements. Host adapters recognize the notice by it.
const ReleaseNoticePrefix = "Reconc: finished without proof."

const (
	stopFeedbackOpening         = "reconc: blocking workflow requirements still remain before this session can stop."
	stopFeedbackRepeatedOpening = "reconc: same blocking workflow report still prevents this session from stopping."
	unverifiableStopOpening     = "reconc hook (stop):"
)

// stopBlockKey identifies what a blocked Stop saw: the violations, the content
// of the paths that triggered them, and how the required commands last ended.
// An equal key means the agent changed nothing that matters since.
func stopBlockKey(root string, state SessionState, violations []runtime.Violation) (string, error) {
	violationHash, err := hashBlockingViolations(violations)
	if err != nil {
		return "", err
	}
	content := map[string]string{}
	outcomes := map[string]string{}
	for _, violation := range violations {
		for _, path := range violation.MatchedPaths {
			if _, known := content[path]; !known {
				content[path] = contentIdentity(root, path, nil)
			}
		}
		for _, command := range violation.RequiredCommands {
			outcomes[strings.TrimSpace(command)] = ""
		}
	}
	for _, result := range state.CommandResults {
		if _, required := outcomes[strings.TrimSpace(result.Command)]; required {
			outcomes[strings.TrimSpace(result.Command)] = string(result.Outcome)
		}
	}
	body, err := json.Marshal([]any{violationHash, content, outcomes})
	if err != nil {
		return "", fmt.Errorf("marshal stop block identity: %w", err)
	}
	return hashBytes(body), nil
}

// settleStop decides whether a Stop with the given key is held or released, and
// records the decision. The same key is held once, and one user turn is held at
// most maxStopBlocksPerPrompt times. answered marks a Stop that has just checked a reason: the
// agent has not read the answer yet.
func settleStop(root, sessionID, key string, answered bool) (release bool, err error) {
	_, err = mutateSessionStateResolved(root, sessionID, func(state SessionState) SessionState {
		release = !answered && state.StopBlockKey == key || state.StopBlocks >= maxStopBlocksPerPrompt
		if !release {
			state.StopBlockKey = key
			state.StopBlocks++
			return state
		}
		state.UncertifiedTermination = true
		if !state.UserPromptSeen {
			// This host reports no prompts. A release ends the turn.
			state.StopBlocks = 0
		}
		return state
	})
	return release, err
}

// markUncertified records that the session was let go without the proof it lacks.
func markUncertified(root, sessionID string) error {
	_, err := mutateSessionStateResolved(root, sessionID, func(state SessionState) SessionState {
		state.UncertifiedTermination = true
		return state
	})
	return err
}

// clearStopBlocks forgets every held Stop.
func clearStopBlocks(state *SessionState) {
	state.LastStopBlockViolationHash, state.StopBlockKey, state.StopBlocks = "", "", 0
}

func runUserPromptResolved(root string, payloadBytes []byte) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		return Result{ExitCode: 0, Stderr: fmt.Sprintf("reconc hook (passive, warn): %s", err)}
	}
	state, result := observePassiveEvent(root, payload)
	if state == nil || injectedStopFeedback(payload.Prompt) {
		return result
	}
	var windows []string
	text := ""
	if acceptsConflictQuotes(root) {
		text = userText(payload.Prompt)
		windows = quoteDigests(text)
	}
	here, head := notesHere(root)
	if !state.UserPromptSeen || state.StopBlocks != 0 || text != "" || len(here) != 0 || len(state.NotesHere) != 0 {
		_, err = mutateSessionStateResolved(root, payload.SessionID, func(state SessionState) SessionState {
			state.UserPromptSeen, state.StopBlocks = true, 0
			state.rememberNames(text)
			state.NotesHere, state.NotesHead = here, head
			state.PromptDigests = rememberPrompt(state.PromptDigests, windows)
			return state
		})
	}
	if err != nil {
		result.Stderr = fmt.Sprintf("reconc hook (user prompt, warn): %s", err)
	}
	return result
}

// injectedStopFeedback reports whether a host delivered Reconc's own Stop
// feedback as the next prompt. No person asked for that turn.
func injectedStopFeedback(prompt string) bool {
	return strings.Contains(prompt, stopFeedbackOpening) || strings.Contains(prompt, stopFeedbackRepeatedOpening) ||
		strings.Contains(prompt, unverifiableStopOpening)
}

// releaseNotice names in one line what the finished session leaves unproven.
func releaseNotice(violations []runtime.Violation) string {
	if len(violations) == 0 {
		return ReleaseNoticePrefix
	}
	first := violations[0]
	if first.FailingTests != "" {
		line := "Reconc: not finished. Failing: " + first.FailingTests
		if len(violations) > 1 {
			line += fmt.Sprintf(", and %d more requirements", len(violations)-1)
		}
		return line + "."
	}
	missing := "rule " + first.RuleID
	switch {
	case len(first.RequiredCommands) > 0:
		missing = first.RequiredCommands[0]
	case len(first.RequiredClaims) > 0:
		missing = "claim " + first.RequiredClaims[0]
	}
	missing = truncateBytes(strings.Join(strings.Fields(missing), " "), stopFeedbackLineMaxRunes)
	line := ReleaseNoticePrefix + " Missing: " + missing
	switch changed := len(first.MatchedPaths); {
	case changed == 1:
		line += " for 1 changed file"
	case changed > 1:
		line += fmt.Sprintf(" for %d changed files", changed)
	}
	if more := len(violations) - 1; more > 0 {
		line += fmt.Sprintf(", and %d more", more)
	}
	return line + "."
}

// warningNotice tells the person once per session that a passing Stop left
// warnings open.
func warningNotice(root string, state SessionState, report *runtime.CheckReport) (string, error) {
	if len(report.Violations) == 0 || state.WarningsShown {
		return "", nil
	}
	if _, err := mutateSessionStateResolved(root, state.SessionID, func(state SessionState) SessionState {
		state.WarningsShown = true
		return state
	}); err != nil {
		return "", fmt.Errorf("record shown warnings: %w", err)
	}
	return fmt.Sprintf("Reconc: %d open warning(s). `reconc done .` lists them.", len(report.Violations)), nil
}
