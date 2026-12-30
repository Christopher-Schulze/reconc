package runtime

import (
	"testing"

	"reconc.dev/reconc/internal/policy"
)

// A rule that only asks for a run is not stricter than one that asks for a success.
func TestARequiredRunMayBeSpelledInEveryUsualWay(t *testing.T) {
	proven := func(outcome string) []CommandResult {
		return []CommandResult{{Command: "go test ./...", Outcome: outcome, Content: &ContentBinding{}}}
	}
	for _, test := range []struct {
		name     string
		expected string
		inputs   ExecutionInputs
		want     bool
	}{
		{"as written", "go test ./...", ExecutionInputs{Commands: []string{"go test ./..."}}, true},
		{"harmless flags", "go test ./...", ExecutionInputs{Commands: []string{"go test -v -race ./..."}}, true},
		{"another spelling", "npm test", ExecutionInputs{Commands: []string{"npm run test"}}, true},
		{"output in a file", "go test ./...", ExecutionInputs{Commands: []string{"go test ./... > out.log 2>&1"}}, true},
		{"one test", "go test ./...", ExecutionInputs{Commands: []string{"go test ./... -run One"}}, false},
		{"another program", "npm test", ExecutionInputs{Commands: []string{"npm run build"}}, false},
		{"a chain without a result", "go test ./...", ExecutionInputs{Commands: []string{"go vet ./... && go test ./..."}}, false},
		{
			"a chain that failed", "go test ./...", ExecutionInputs{
				Commands:       []string{"go vet ./... && go test ./..."},
				CommandResults: []CommandResult{{Command: "go vet ./... && go test ./...", Outcome: CommandOutcomeFailure}},
			}, false,
		},
		{
			"a chain that succeeded", "go test ./...", ExecutionInputs{
				Commands:       []string{"go vet ./... && go test ./..."},
				CommandResults: []CommandResult{{Command: "go vet ./... && go test ./...", Outcome: CommandOutcomeSuccess}},
			}, true,
		},
		{"a success outside of a session", "go test ./...", ExecutionInputs{CommandResults: proven(CommandOutcomeSuccess)}, true},
		{"a failure outside of a session", "go test ./...", ExecutionInputs{CommandResults: proven(CommandOutcomeFailure)}, true},
		{
			"another session on other content", "go test ./...",
			ExecutionInputs{CommandResults: []CommandResult{{Command: "go test ./...", Outcome: CommandOutcomeSuccess}}}, false,
		},
	} {
		ctx := &evalContext{repoRoot: "/workspace/project"}
		if got := len(ranCommands(ctx, test.inputs, []string{test.expected}, policy.CommandMatchExact)) > 0; got != test.want {
			t.Errorf("%s: ran = %t, want %t", test.name, got, test.want)
		}
		composite, _, err := evalCheckRequireCommand(ctx, policy.Check{Kind: policy.KindRequireCommand, Commands: []string{test.expected}}, test.inputs, false, 0)
		if err != nil || composite != test.want {
			t.Errorf("%s: in a composite rule ran = %t, %v, want %t", test.name, composite, err, test.want)
		}
	}
}
