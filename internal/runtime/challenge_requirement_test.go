package runtime

import (
	"strings"
	"testing"

	"reconc.dev/reconc/internal/challenge"
)

// The stop message must not claim that the tests passed on code that never
// built with them.
func TestChallengeAdviceClaimsOnlyWhatWasRun(t *testing.T) {
	for _, test := range []struct {
		result  challenge.Result
		oldNew  challenge.Outcome
		message string
	}{
		{challenge.Unnoticed, challenge.Green, "Your tests also pass without your change."},
		{challenge.Unnoticed, challenge.NoBuild, "No test notices the lines of your change that could be checked."},
		{challenge.NotLoaded, challenge.Green, "The test command does not load the changed files."},
		{challenge.NotLoaded, challenge.NoBuild, "The test command does not load the changed files that could be checked."},
	} {
		message, _, action := challengeAdvice("rule", challenge.Receipt{Result: test.result, Cells: challenge.Cells{OldNew: challenge.Cell{Outcome: test.oldNew}}})
		if message != test.message || !strings.HasPrefix(action, test.message) {
			t.Errorf("%s with old code %s: %q, action %q", test.result, test.oldNew, message, action)
		}
	}
}

// The first sentence is all that done shows, so it names the place.
func TestChallengeAdviceNamesThePlace(t *testing.T) {
	part := func(line int, state challenge.PartState) challenge.Part {
		return challenge.Part{Path: "discount.go", Kind: challenge.PartHunk, Start: line, End: line, Lines: 1, State: state, Function: "Discounted"}
	}
	detail := &challenge.Detail{Parts: []challenge.Part{part(5, challenge.PartUnnoticed), part(9, challenge.Noticed)}}
	message, _, action := challengeAdvice("rule", challenge.Receipt{Result: challenge.PartlyUnnoticed, Detail: detail, Cells: challenge.Cells{OldNew: challenge.Cell{Outcome: challenge.Red}}})
	const want = "Your tests notice only a part of your change. No test notices discount.go:5 in Discounted."
	if message != want || !strings.HasPrefix(action, want+" Add or correct a test") {
		t.Errorf("%q, action %q", message, action)
	}
	for line := range 9 {
		detail.Parts = append(detail.Parts, part(20+line, challenge.PartUnnoticed))
	}
	if message, _, _ = challengeAdvice("rule", challenge.Receipt{Result: challenge.PartlyUnnoticed, Detail: detail}); !strings.HasSuffix(message, "discount.go:21 in Discounted and 7 more.") {
		t.Error(message)
	}
}
