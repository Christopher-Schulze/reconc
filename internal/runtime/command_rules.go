package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
		singleCommandMatchesExpected(stripTrailingRedirects(normalized), expected, rule.CommandMatch))
}

// WorkspaceTestCommand returns the command that tests the workspace packages
// the paths affect. It returns nothing for a rule without cover and when no
// single command is known.
func WorkspaceTestCommand(repoRoot string, rule policy.Rule, paths []string) string {
	if rule.Cover == "" {
		return ""
	}
	ctx := &evalContext{repoRoot: repoRoot}
	graph, err := ctx.ruleWorkspace(rule.Commands)
	if err != nil {
		return ""
	}
	affected, _ := graph.Affected(paths)
	return graph.TestCommand(affected)
}

// RunnableCommand returns the command relative to the repository root, without
// a proxy prefix and without redirects of its output.
func RunnableCommand(repoRoot, command string) string {
	return stripTrailingRedirects(normalizeCommandSemantics(command, repoRoot))
}

// CommandRulePaths returns the paths whose change asks for the rule's command.
func (e *CompiledPolicyEvaluator) CommandRulePaths(rule policy.Rule, paths []string) ([]string, error) {
	return commandRulePaths(e.plan.pathMatchers, &rule, paths)
}

func commandRulePaths(matchers *runtimePathMatchers, rule *policy.Rule, paths []string) ([]string, error) {
	return contentScope{matchers: matchers, patterns: rule.WhenPaths, ruleScope: rule.ScopePaths}.relevant(paths)
}

// RuleTestPaths returns the paths that the rule itself names as tests.
func (e *CompiledPolicyEvaluator) RuleTestPaths(rule policy.Rule, paths []string) ([]string, error) {
	return matchingPathsWithMatchers(e.plan.pathMatchers, paths, rule.TestPaths)
}

// handoffRevision separates handoffs that were checked by different rules. An
// earlier one does not count, because it may have accepted what is refused now.
const handoffRevision = "handoff 3\n"

// handoffDigest binds a handoff to the rule and to the way it is checked.
func handoffDigest(rule policy.Rule) (string, error) {
	digest, err := CommandRuleDigest(rule)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(handoffRevision + digest))
	return hex.EncodeToString(sum[:]), nil
}

// CommandRuleDigest identifies everything the rule asks for.
func CommandRuleDigest(rule policy.Rule) (string, error) {
	body, err := json.Marshal(rule)
	if err != nil {
		return "", fmt.Errorf("marshal rule %s: %w", rule.ID, err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}
