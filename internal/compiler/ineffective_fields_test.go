package compiler

import (
	"strings"
	"testing"

	"reconc.dev/reconc/internal/policy"
)

func TestFieldsWithoutEffectAreReported(t *testing.T) {
	warnings := ineffectiveFieldWarnings([]policy.Rule{
		{ID: "deny", Kind: policy.KindDenyWrite, Paths: []string{"db/**"}, WhenPaths: []string{"src/**"}},
		{ID: "claim", Kind: policy.KindAllOf, WhenPaths: []string{"src/**"}, Checks: []policy.Check{
			{Kind: policy.KindRequireClaim, Claims: []string{"c"}, Optional: true},
			{Kind: policy.KindRequireFreshFile, Path: "a", Optional: true},
		}},
	})
	if len(warnings) != 2 || !strings.Contains(warnings[0], "when_paths has no effect on deny_write") ||
		!strings.Contains(warnings[1], "check 1 require_claim is not optional") {
		t.Fatalf("warnings = %q", warnings)
	}
}

// Without a comparison of its own a forbidding rule covers less than it seems.
func TestNarrowForbidsAreReported(t *testing.T) {
	rule := func(command string, match policy.CommandMatch, given bool) policy.Rule {
		return policy.Rule{ID: "r", Kind: policy.KindForbidCommand, Commands: []string{command}, CommandMatch: match, CommandMatchGiven: given}
	}
	for _, test := range []struct {
		rule policy.Rule
		want string
	}{
		{rule("git push --force", "", false), `forbids only exactly "git push --force"`},
		{rule("git push --force", policy.CommandMatchPrefix, true), ""},
		{rule("npm install", "", true), ""},
		{rule("sudo", "", false), ""},
		{rule("git push *", policy.CommandMatchPrefix, true), `write "git push" with command_match: prefix`},
		{policy.Rule{ID: "r", Kind: policy.KindAllOf, Checks: []policy.Check{{Kind: policy.KindForbidCommand, Commands: []string{"rm x"}}}}, `forbids only exactly "rm x"`},
		{policy.Rule{ID: "r", Kind: policy.KindRequireCommandSuccess, Commands: []string{"make"}}, ""},
	} {
		warnings := strings.Join(ineffectiveFieldWarnings([]policy.Rule{test.rule}), "\n")
		if test.want == "" && warnings != "" || !strings.Contains(warnings, test.want) {
			t.Errorf("%v: warnings = %q, want %q", test.rule.Commands, warnings, test.want)
		}
	}
}
