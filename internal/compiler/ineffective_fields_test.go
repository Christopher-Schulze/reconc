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
