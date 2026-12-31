package agentsession

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"reconc.dev/reconc/internal/excuse"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/testresult"
)

// LeaveOpenNote tells an agent, before it needs it, how work ends with a failing test that is
// not its own. It names no check and promises nothing. The first words exclude the job
// itself: its tests are red at the start as well.
const LeaveOpenNote = "If a failing test is not part of your task and failed before your change, or if it contradicts the task, " +
	"leave it as it is and give the reason in your last message. For a contradiction quote the task."

// ExcuseCheck asks for the comparison behind one reason in a last message.
type ExcuseCheck struct {
	Root, Rule, SessionID string
	// Contradicts and Quote are a test and the words of the task that it contradicts.
	Contradicts, Quote string
	// Flaky and NotRun are the reasons that a test passes and fails, and that none ran.
	Flaky, NotRun, Environment bool
	Budget                     time.Duration
}

// ExcuseChecker compares the failing tests with the start of the session and stores its
// answer as a handoff. It is handed in, because the comparison builds on this package.
type ExcuseChecker func(context.Context, ExcuseCheck) error

// ErrComparisonTooSlow is the part of a checker's error that says how much time it needs.
type ErrComparisonTooSlow interface {
	error
	NeededTime() time.Duration
}

// excuseGate is what a Stop may use to check a reason.
type excuseGate struct {
	check ExcuseChecker
	// until is when the answer has to be there, before the host stops waiting.
	until time.Time
}

const (
	// settleReserve is what remains of the host's time to write the answer.
	settleReserve = 10 * time.Second
	// minExcuseTime is less than any comparison takes.
	minExcuseTime = 5 * time.Second
)

// lastMessage returns the last message of the agent, and false if the host sends none.
func lastMessage(payload *HookPayload) (string, bool) {
	if payload == nil || payload.Raw == nil {
		return "", false
	}
	message, sent := payload.Raw["last_assistant_message"].(string)
	return message, sent
}

// takeOffer removes the command that leaves a failure open, and reports whether it was
// there. A host that sends the last message gets LeaveOpenNote in its place.
func takeOffer(violation *runtime.Violation) bool {
	offered := strings.Contains(violation.RecommendedAction, runtime.HandoffOffer)
	violation.Explanation = strings.ReplaceAll(violation.Explanation, runtime.HandoffOffer, "")
	violation.RecommendedAction = strings.ReplaceAll(violation.RecommendedAction, runtime.HandoffOffer, "")
	return offered
}

// answer checks what the last message says about the failing tests of one violation. It
// returns the points that may stay open, or why they may not. Both are empty if the message
// gives no reason. Test names, results and the verdict come from the comparison alone.
// refused is the stored answer for this content, if there is one.
func (gate excuseGate) answer(root string, state SessionState, message string, v runtime.Violation, refused string) (open []string, held string) {
	if gate.check == nil || v.HandoffDigest == "" {
		return nil, ""
	}
	reading := excuse.Read(message)
	request := ExcuseCheck{Root: root, Rule: v.RuleID, SessionID: state.SessionID}
	asked := AskedOlder
	incomplete := func(text string) ([]string, string) {
		const unanswered = "incomplete"
		if refusalText(state, v, refused, unanswered) != "" {
			return nil, ""
		}
		if err := saveRefusal(root, state, v, unanswered, text); err != nil {
			text += " Reconc could not store this answer: " + testresult.Display(err.Error())
		}
		return nil, text
	}
	switch {
	case reading.Has(excuse.Contradicts):
		prompts, err := state.TaskPrompts()
		if err != nil {
			return nil, "Reconc could not verify the task: " + testresult.Display(err.Error())
		}
		conflict := excuse.ReadConflict(message)
		quote := ""
		for _, text := range conflict.Quotes {
			if prompts.ContainsQuote(text) {
				quote = text
				break
			}
		}
		switch {
		case len(conflict.Tests) == 0:
			return incomplete("You call a test a contradiction to the task. Name the failing test in the same paragraph.")
		case quote == "":
			return incomplete("You call " + testresult.Display(conflict.Tests[0]) + " a contradiction to the task. Quote the words of the task in the same paragraph, at least four that stand together in a prompt of the user.")
		}
		request.Contradicts, request.Quote = conflict.Tests[0], quote
		asked = AskedConflict(request.Contradicts, quote)
	case reading.Has(excuse.Flaky):
		request.Flaky, asked = true, AskedFlaky
	case reading.Has(excuse.Environment):
		request.Environment, asked = true, AskedEnvironment
	case reading.Has(excuse.Older, excuse.Unrelated):
	case reading.Has(excuse.NotRun):
		request.NotRun, asked = true, AskedNotRun
	default:
		return nil, ""
	}
	if refusalText(state, v, refused, asked) != "" {
		return nil, ""
	}
	request.Budget = time.Until(gate.until) - settleReserve
	if request.Budget < minExcuseTime {
		return nil, "Reconc cannot tell whether the failure is older, because this hook has too little time to compare the tests. Run: reconc handoff ."
	}
	err := gate.run(request)
	open, refused = handoffResult(root, state.SessionID, v)
	if refused != "" && err != nil && strings.HasPrefix(err.Error(), refused) {
		refused = testresult.Display(err.Error())
	}
	environment := reading.Has(excuse.Environment)
	switch slow := ErrComparisonTooSlow(nil); {
	case len(open) > 0:
		if environment && request.Contradicts == "" {
			open[0] = "it fails here without your change too: " + open[0]
		}
		return open, ""
	case errors.As(err, &slow):
		return nil, fmt.Sprintf("Reconc cannot tell yet whether the failure is older. The comparison needs about %s. Run: reconc handoff .%s --budget %s", wholeMinutes(slow.NeededTime()), map[bool]string{true: " --flaky"}[request.Flaky], wholeMinutes(slow.NeededTime()))
	case refused != "" && request.NotRun:
		return nil, "Reconc ran the tests. " + refused + "."
	case refused != "":
		return nil, checkedText(refused)
	case err != nil:
		return nil, "Reconc could not check whether the failure is older: " + testresult.Display(err.Error())
	}
	return nil, "Reconc could not check whether the failure is older."
}

// checkedText introduces the reason of a refusal.
func checkedText(refused string) string {
	if strings.HasPrefix(refused, "Recorded result: ") {
		return refused + "."
	}
	return "Reconc compared the tests with the state you started from. " + refused + "."
}

func wholeMinutes(duration time.Duration) string {
	return strings.TrimSuffix(duration.Round(time.Minute).String(), "0s")
}

// run gives the comparison its own time. Locks and Git otherwise wait only as long as a Stop
// without one may take.
func (gate excuseGate) run(request ExcuseCheck) error {
	end := BeginHookRequest(gate.until)
	defer end()
	ctx, cancel := context.WithTimeout(context.Background(), request.Budget)
	defer cancel()
	return gate.check(ctx, request)
}
