package compiler

import (
	"strings"
	"testing"

	"reconc.dev/reconc/internal/policy"
)

func TestALinterBesideTheTestsIsFlagged(t *testing.T) {
	for _, test := range []struct {
		kind     policy.Kind
		commands []string
		want     string
	}{
		{policy.KindRequireCommandSuccess, []string{"npm test", "npm run lint"}, `"npm run lint" alone meets it without "npm test"`},
		{policy.KindRequireCommandSuccess, []string{"go vet ./...", "go test ./..."}, `"go vet ./..." alone meets it without "go test ./..."`},
		{policy.KindRequireCommand, []string{"pytest", "ruff check ."}, `"ruff check ." alone`},
		{policy.KindRequireCommandSuccess, []string{"./gradlew test", "./gradlew check", "./gradlew build"}, ""},
		{policy.KindRequireCommandSuccess, []string{"go test ./...", "make test", "./scripts/format-test.sh"}, ""},
		{policy.KindRequireCommandSuccess, []string{"npm run lint", "npx eslint ."}, ""},
		{policy.KindRequireCommandSuccess, []string{"npm test"}, ""},
		{policy.KindForbidCommand, []string{"npm test", "npm run lint"}, ""},
	} {
		rule := policy.Rule{ID: "r", Kind: test.kind, Commands: test.commands}
		composite := policy.Rule{ID: "r", Kind: policy.KindAllOf, Checks: []policy.Check{{Kind: test.kind, Commands: test.commands}}}
		for _, one := range []policy.Rule{rule, composite} {
			got := strings.Join(looseAlternativeWarnings([]policy.Rule{one}), "\n")
			if (got != "") != (test.want != "") || !strings.Contains(got, test.want) {
				t.Errorf("%s %q: warnings %q, want %q", one.Kind, test.commands, got, test.want)
			}
		}
	}
}
