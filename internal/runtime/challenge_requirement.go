package runtime

import (
	"fmt"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/policy"
)

// OperatorChallengeClaimPrefix starts the claim by which the user accepts a
// challenge finding of the rule that follows.
const OperatorChallengeClaimPrefix = "operator:challenge-"

// ChallengeEvidence is the newest receipt for the present content of a rule.
type ChallengeEvidence struct {
	Receipt challenge.Receipt
	// Accepted is true when the user accepted this finding on this content.
	Accepted bool
}

// ChallengeSource finds the receipt of a rule. relevant narrows paths to those
// the rule covers. It is asked only for rules that require a challenge.
type ChallengeSource interface {
	Challenge(rule policy.Rule, relevant func([]string) ([]string, error)) (ChallengeEvidence, bool, error)
}

// ChallengeOutcome says how a rule that requires a challenge was decided.
type ChallengeOutcome struct {
	RuleID string
	Passed bool
	Detail string
}

// Challenges returns the outcome of every rule that asked for a challenge. A
// report read back from a file has none.
func (r *CheckReport) Challenges() []ChallengeOutcome {
	if r == nil {
		return nil
	}
	return r.challenges
}

// evalChallenge judges a rule whose command is already proven.
func evalChallenge(ctx *evalContext, rule *policy.Rule, inputs ExecutionInputs, triggered []string) (*Violation, error) {
	if rule.Challenge == nil || inputs.Challenges == nil {
		return nil, nil
	}
	code, err := changedCode(ctx.matchers, rule, triggered)
	if err != nil {
		return nil, err
	}
	pass := func(detail string) (*Violation, error) {
		ctx.challenges = append(ctx.challenges, ChallengeOutcome{RuleID: rule.ID, Passed: true, Detail: detail})
		return nil, nil
	}
	if len(code) == 0 {
		return pass("no code changed that a test could notice")
	}
	evidence, found, err := inputs.Challenges.Challenge(*rule, func(paths []string) ([]string, error) {
		return commandRulePaths(ctx.matchers, rule, paths)
	})
	if err != nil {
		return nil, fmt.Errorf("read challenge of rule %s: %w", rule.ID, err)
	}
	result := evidence.Receipt.Result
	failures := evidence.Receipt.FailureSummary()
	switch {
	case !found:
	case result == challenge.NoCodeChange:
		return pass("no code changed that a test could notice")
	case result == challenge.Inconclusive:
		return pass(fmt.Sprintf("the challenge could not decide (%s), which holds nothing back", evidence.Receipt.Reason))
	case result == challenge.BaselineRed:
		return pass("the previous tests already failed before the change, so the challenge says nothing" + failures)
	case slices.Contains(rule.Challenge.Accept, string(result)):
		return pass("the challenge found: " + string(result) + failures)
	case evidence.Accepted:
		return pass("the user accepted the finding " + string(result) + " for this content")
	}
	violation := buildViolation(rule, rule.Challenge.Mode, code, nil, nil, nil, nil, nil)
	violation.Mode = rule.Challenge.Mode
	if found {
		violation.Message, violation.Explanation, violation.RecommendedAction = challengeAdvice(rule.ID, evidence.Receipt)
		if failures != "" {
			violation.Message = strings.TrimSuffix(violation.Message, ".") + failures
		}
	} else {
		violation.challengeArgv = []string{"reconc", "challenge", ".", "--rule", rule.ID}
		violation.Message = "No challenge shows whether the tests notice this change."
		violation.Explanation = "Rule '" + rule.ID + "' asks for a challenge of the green result. None is recorded for the present code, tests, command and base."
		violation.RecommendedAction = violation.Message + " Run `" + plainCommand(violation.challengeArgv) + "`. It repeats the tests in a private copy and changes nothing here."
	}
	boundViolationText(violation)
	ctx.challenges = append(ctx.challenges, ChallengeOutcome{RuleID: rule.ID, Detail: violation.Message})
	return violation, nil
}

// changedCode returns the paths a challenge can take back.
func changedCode(matchers *runtimePathMatchers, rule *policy.Rule, paths []string) ([]string, error) {
	named, err := matchingPathsWithMatchers(matchers, paths, rule.TestPaths)
	if err != nil {
		return nil, err
	}
	var code []string
	for _, path := range paths {
		if group := challenge.GroupOf(path); (group == challenge.Code || group == challenge.Mixed) && !slices.Contains(named, path) {
			code = append(code, path)
		}
	}
	return code, nil
}

func challengeAdvice(ruleID string, receipt challenge.Receipt) (message, explanation, action string) {
	accept := " Then record it: `" + plainCommand([]string{
		"reconc", "hook", "claim", ".", OperatorChallengeClaimPrefix + ruleID, "--for", "1h", "--user-approved", "--approval-quote", "their words",
	}) + "`."
	// Without a run of the whole old code only parts of the change answered.
	whole, buildOnly := receipt.Cells.Comparison()
	partly := whole != challenge.Green
	switch receipt.Result {
	case challenge.ExpectationsChanged:
		message = "The previous tests fail on your code and only the edited ones pass."
		action = "Restore the expectation, or explain to the user why the required behavior changed and ask them to accept it." + accept
	case challenge.NotLoaded:
		message = "The test command does not load the changed files."
		if partly {
			message = "The test command does not load the changed files that could be checked."
		}
		action = "Run the test that covers them. If none can, say so and ask the user to accept it." + accept
	case challenge.PartlyUnnoticed:
		message = "Your tests notice only a part of your change."
		if buildOnly {
			message = "Your tests notice the build inputs but also pass with the whole code change taken back."
		}
		action = "Add or correct a test that fails without the rest. If the rest is a refactoring with equal behavior, say so and ask the user to accept it." + accept
	case challenge.Supported:
		// Every rule accepts this result.
	default:
		message = "Your tests also pass without your change."
		if partly {
			message = "No test notices the lines of your change that could be checked."
		}
		action = "Add or correct a test that fails without it. If this is a refactoring with equal behavior, say so and ask the user to accept it." + accept
	}
	explanation = fmt.Sprintf("`%s` was repeated with the change taken back, compared with %s. Result: %s.", receipt.Command, receipt.BaseSource, receipt.Result)
	if places := unnoticedPlaces(receipt.Detail); places != "" {
		explanation += " Not noticed: " + places + "."
	}
	return message, explanation, message + " " + action
}

// plainCommand spells a command with quotes only where a shell needs them.
func plainCommand(argv []string) string {
	words := make([]string, len(argv))
	for index, word := range argv {
		quoted, err := syntax.Quote(word, syntax.LangPOSIX)
		if err != nil {
			return renderActionArgv(argv)
		}
		words[index] = quoted
	}
	return strings.Join(words, " ")
}

// unnoticedPlaces names the largest parts that no test notices.
func unnoticedPlaces(detail *challenge.Detail) string {
	if detail == nil {
		return ""
	}
	const shown = 3
	var places []string
	hidden := 0
	for _, part := range detail.Parts {
		switch {
		case part.Beyond || part.State != challenge.PartUnnoticed && part.State != challenge.PartNotLoaded:
		case len(places) == shown:
			hidden++
		default:
			places = append(places, part.Place())
		}
	}
	text := strings.Join(places, ", ")
	if hidden > 0 {
		text += fmt.Sprintf(" and %d more", hidden)
	}
	return text
}
