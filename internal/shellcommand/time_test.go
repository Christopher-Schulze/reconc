package shellcommand

import (
	"slices"
	"testing"
)

func TestTimedNegation(t *testing.T) {
	for _, tc := range []struct {
		command string
		words   []string
	}{
		{"time ! sh check.sh", []string{"sh", "check.sh"}},
		{"  time\t !  git clean -fd", []string{"git", "clean", "-fd"}},
		{"time ! false", []string{"false"}},
		{"{ time ! false; }", []string{"false"}},
	} {
		calls, reason := InvocationsWithReason(tc.command, 4)
		if reason != IncompleteNone || len(calls) != 1 || !slices.Equal(calls[0].Words, tc.words) {
			t.Errorf("%s: %v, %v", tc.command, calls, reason)
		}
		if successes := SuccessfulCalls(tc.command); len(successes) > 0 {
			t.Errorf("negation proved %v", successes)
		}
	}
	if calls, reason := InvocationsWithReason("true && time ! false", 4); reason != IncompleteNone || len(calls) != 2 || !slices.Equal(calls[1].Words, []string{"false"}) {
		t.Errorf("conditional negation: %v, %v", calls, reason)
	}
	if _, reason := InvocationsWithReason("time ! sh '", 4); reason != IncompleteUnparsable {
		t.Errorf("malformed timed command: %v", reason)
	}
	if calls, reason := InvocationsWithReason("echo 'time ! false'", 4); reason != IncompleteNone || len(calls) != 1 || !slices.Equal(calls[0].Words, []string{"echo", "time ! false"}) {
		t.Errorf("quoted argument: %v, %v", calls, reason)
	}
}
