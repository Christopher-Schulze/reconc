package runtime

import (
	"strings"
	"testing"

	"reconc.dev/reconc/internal/policy"
)

func matchingCommands(commands, expected []string, repoRoot string, match policy.CommandMatch) []string {
	return matchingCommandsWithEvidence(nil, nil, commands, expected, repoRoot, match)
}

func matchingForbiddenCommands(commands, expected []string, repoRoot string, match policy.CommandMatch) []string {
	return matchingForbiddenCommandsWithCache(nil, commands, expected, repoRoot, match)
}

func matchingCommandResults(results []CommandResult, expected []string, outcome string, repoRoot string) []string {
	return matchingCommandResultsSince(results, expected, outcome, repoRoot, 0, policy.CommandMatchExact)
}

func matchingCommandResultsSince(results []CommandResult, expected []string, outcome string, repoRoot string, minimumEpoch uint64, match policy.CommandMatch) []string {
	return matchingCommandResultsWithoutScope(nil, nil, results, expected, outcome, repoRoot, minimumEpoch, match)
}

// matchingCommandResultsWithoutScope matches results that carry no content
// binding, where a scope cannot change the answer or fail.
func matchingCommandResultsWithoutScope(evidence *commandEvidenceIndex, cache *commandInvocationCache, results []CommandResult, expected []string, outcome string, repoRoot string, minimumEpoch uint64, match policy.CommandMatch) []string {
	matched, err := matchingCommandResultsSinceWithEvidence(evidence, cache, results, expected, outcome, repoRoot, minimumEpoch, contentScope{}, match)
	if err != nil {
		panic(err)
	}
	return matched
}

// The refusal names what the agent wrote and what it stands for, and it does not
// claim that a command is forbidden when that is only possible.
func TestAForbiddenCommandIsNamedWithItsReason(t *testing.T) {
	repo := makeRepoWithFiles(t, "rules:\n  - {id: f, kind: forbid_command, mode: block, message: m, command_match: prefix, commands: [make deploy, git push --force, npm publish]}\n", nil)
	for command, want := range map[string]string{
		"echo a && git push origin main --force": `Do not run "git push --force" in this repository;`,
		"make $TARGET":                           `"make $TARGET" may be "make deploy", which is forbidden in this repository: an expansion in it is known only when it runs.`,
		"make $TARGET; npm publish":              `Do not run "npm publish" in this repository;`,
	} {
		report, err := NewEvaluator().CheckRepoPolicyForPreCommand(repo, ExecutionInputs{Commands: []string{command}})
		if err != nil || len(report.Violations) != 1 {
			t.Fatalf("%s: %+v %v", command, report, err)
		}
		if got := report.Violations[0].RecommendedAction; !strings.HasPrefix(got, want) {
			t.Errorf("%s:\n got %s\nwant %s", command, got, want)
		}
	}
	if report, err := NewEvaluator().CheckRepoPolicyForPreCommand(repo, ExecutionInputs{Commands: []string{"make \"$TARGET.o\""}}); err != nil || len(report.Violations) != 0 {
		t.Fatalf("a target that cannot be deploy is refused: %+v %v", report, err)
	}
}
