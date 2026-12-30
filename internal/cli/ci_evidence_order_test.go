package cli

import (
	"testing"

	"reconc.dev/reconc/internal/runtime"
)

// The latest result of a command decides. What the caller of ci states is later
// than everything that was recorded before.
func TestStatedResultsFollowTheRecordedOnes(t *testing.T) {
	recorded := runtime.ExecutionInputs{CommandResults: []runtime.CommandResult{{Command: "make test", Outcome: runtime.CommandOutcomeSuccess}}}
	inputs := runtime.ExecutionInputs{CommandResults: []runtime.CommandResult{{Command: "make test", Outcome: runtime.CommandOutcomeFailure}}}
	mergeCIActiveEvidence(false, recorded, &inputs)
	if results := inputs.CommandResults; len(results) != 2 || results[1].Outcome != runtime.CommandOutcomeFailure {
		t.Errorf("results: %+v", inputs.CommandResults)
	}
}
