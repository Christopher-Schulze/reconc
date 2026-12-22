package runtime

import (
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
