package compiler

import (
	"fmt"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/shellcommand"
)

// linter is a command that reads the code and runs no test.
var linter = lazyregexp.New(`(?:^|[\s:/-])(?:lint|vet|clippy|fmt|gofmt|format|prettier|eslint|tsc|type-?check|mypy|pyright|ruff|flake8|pylint|staticcheck|golangci-lint|shellcheck|biome|rustfmt|black|isort)(?:$|[\s:-])`)

// looseAlternativeWarnings flags a rule that names the tests and a linter: its commands
// are alternatives, so the linter alone meets it.
func looseAlternativeWarnings(rules []policy.Rule) []string {
	warnings := []string{}
	flag := func(rule policy.Rule, kind policy.Kind, commands []string) {
		if kind != policy.KindRequireCommand && kind != policy.KindRequireCommandSuccess {
			return
		}
		tests := slices.IndexFunc(commands, func(command string) bool { return shellcommand.RunsSameTests(command, command) })
		lint := slices.IndexFunc(commands, func(command string) bool {
			return linter.MatchString(command) && !strings.Contains(command, "test")
		})
		if tests >= 0 && lint >= 0 {
			warnings = append(warnings, fmt.Sprintf(
				"rule '%s': one of its commands is enough, so %q alone meets it without %q; if both have to pass, give each its own rule",
				rule.ID, commands[lint], commands[tests]))
		}
	}
	for _, rule := range rules {
		flag(rule, rule.Kind, rule.Commands)
		for _, check := range rule.Checks {
			flag(rule, check.Kind, check.Commands)
		}
	}
	return warnings
}
