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
