package runtime

import (
	"testing"

	"reconc.dev/reconc/internal/policy"
)

// The success of a chain joined by && is the success of each of its calls.
func TestASuccessfulChainProvesEachOfItsCalls(t *testing.T) {
	const repo = "/workspace/project"
	for _, test := range []struct {
		command, expected string
		want              bool
	}{
		{"npm ci && npm run build && npm test", "npm test", true},
		{"npm test -- --ci && npm run build", "npm test", true},
		{"CI=1 npm test", "npm test", true},
		{"CI=true npm test > out.log 2>&1", "npm test", true},
		{"(cd web && npm ci && npm test)", "cd web && npm test", true},
		{"source .venv/bin/activate && pytest -q", "pytest", true},
		{".venv/bin/python -m pytest -q", "python -m pytest", true},
		{"cd web && npm test", "npm test", false},
		{"npm run build && npm test -- one.test.ts", "npm test", false},
		{"npm run build; npm test", "npm test", false},
		{"npm run build || npm test", "npm test", false},
		{"npm run build && npm test || true", "npm test", false},
		{"npm run build && npm test | tail", "npm test", false},
		{"npm run build && ! npm test", "npm test", false},
		{"npm run build && npm test &", "npm test", false},
		{"trap 'exit 0' EXIT && npm test", "npm test", false},
		{"command cd web && npm test", "npm test", false},
		{"source ./env.sh && pytest", "pytest", false},
		{"PATH=/tmp npm test", "npm test", false},
		{"echo 'a && npm test'", "npm test", false},
	} {
		results := []CommandResult{{Command: test.command, Outcome: CommandOutcomeSuccess}}
		if got := len(matchingCommandResults(results, []string{test.expected}, CommandOutcomeSuccess, repo)) == 1; got != test.want {
			t.Errorf("%q proves %q = %t, want %t", test.command, test.expected, got, test.want)
		}
	}
	// A failure of the same chain on the same content ends its success.
	results := []CommandResult{
		{Command: "npm ci && npm test", Outcome: CommandOutcomeSuccess, EvidenceEpoch: 1},
		{Command: "npm ci && npm test", Outcome: CommandOutcomeFailure, EvidenceEpoch: 1},
	}
	if got := matchingCommandResultsSince(results, []string{"npm test"}, CommandOutcomeSuccess, repo, 0, policy.CommandMatchExact); len(got) != 0 {
		t.Errorf("a failed chain still counts: %v", got)
	}
}
