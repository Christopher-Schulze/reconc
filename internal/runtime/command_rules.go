package runtime

import (
	"slices"

	"reconc.dev/reconc/internal/policy"
)

// CommandSuccessRules returns the rules that a passing command proves.
func (e *CompiledPolicyEvaluator) CommandSuccessRules() []policy.Rule {
	if e == nil || e.plan == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(e.plan.rules), func(rule policy.Rule) bool {
		return rule.Kind != policy.KindRequireCommandSuccess
	})
}

// ProvesCommandRule reports whether a success of command proves the rule,
// exactly as the evaluation decides it.
func ProvesCommandRule(repoRoot string, rule policy.Rule, command string) bool {
	expected := normalizeExpectedCommands(rule.Commands, repoRoot)
	normalized := normalizeCommandSemantics(command, repoRoot)
	return normalized != "" && (successfulCommandMatchesExpected(normalized, expected, rule.CommandMatch) ||
		successfulCommandMatchesExpected(stripTrailingRedirects(normalized), expected, rule.CommandMatch))
}

// RunnableCommand returns the command relative to the repository root, without
// a proxy prefix and without redirects of its output.
func RunnableCommand(repoRoot, command string) string {
	return stripTrailingRedirects(normalizeCommandSemantics(command, repoRoot))
}

// CommandRulePaths returns the paths whose change asks for the rule's command.
func (e *CompiledPolicyEvaluator) CommandRulePaths(rule policy.Rule, paths []string) ([]string, error) {
	scope := contentScope{matchers: e.plan.pathMatchers, patterns: rule.WhenPaths}
	relevant, err := scope.relevant(paths)
	if err != nil || len(rule.ScopePaths) == 0 {
		return relevant, err
	}
	return matchingPathsWithMatchers(e.plan.pathMatchers, relevant, rule.ScopePaths)
}
