package agentsession

import (
	"encoding/json"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"reconc.dev/reconc/internal/lazyregexp"
)

// repositoryHere is the repository argument of a Reconc command in an advice.
var repositoryHere = lazyregexp.New("(\\breconc [^\\n`;|&]*?) \\.( |`|,|;|\\n|$)")

// InOtherCheckout makes a held Stop name the checkout it is about. Its commands count
// from there, but the agent works somewhere else by now.
func InOtherCheckout(result Result, checkout string) Result {
	place := "This concerns the checkout " + checkout + ", which this session also changed."
	quoted, err := syntax.Quote(checkout, syntax.LangPOSIX)
	if err != nil {
		quoted = checkout
	}
	rewrite := func(text string) string {
		return place + "\n" + repositoryHere.ReplaceAllString(text, "$1 "+strings.ReplaceAll(quoted, "$", "$$")+"$2")
	}
	if result.Stdout != "" {
		var response map[string]string
		if json.Unmarshal([]byte(result.Stdout), &response) == nil && response["reason"] != "" {
			reason := rewrite(response["reason"])
			if encodedJSONStringBytes(reason) > stopFeedbackReasonMaxBytes {
				// The place is worth more than the last lines of a long feedback.
				reason = place + " Run its commands there.\n" + response["reason"]
				for encodedJSONStringBytes(reason) > stopFeedbackReasonMaxBytes && strings.Contains(reason, "\n") {
					reason = reason[:strings.LastIndexByte(reason, '\n')]
				}
			}
			response["reason"] = reason
			if body, err := json.Marshal(response); err == nil {
				result.Stdout = string(body)
			}
		}
	}
	if result.Stderr != "" {
		result.Stderr = truncateBytes(rewrite(result.Stderr), stopFeedbackMaxBytes)
	}
	return result
}

// HoldStop holds a Stop that cannot be judged and releases it like every other one of
// its kind, so a problem that the agent cannot solve never keeps it forever.
func HoldStop(root ResolvedRepoRoot, payloadBytes []byte, message string) Result {
	payload, err := ParsePayload(payloadBytes)
	if err != nil {
		return Result{ExitCode: 2, Stderr: message}
	}
	return unverifiableStopResult(root.path, payload, runtimeFromPayload(payload), message)
}
