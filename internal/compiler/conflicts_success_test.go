package compiler

import (
	"fmt"
	"testing"

	"reconc.dev/reconc/internal/policy"
)

func TestForbiddenTestCommandConflictsWithItsRequiredSuccess(t *testing.T) {
	for _, kind := range []policy.Kind{policy.KindRequireCommand, policy.KindRequireCommandSuccess} {
		found := DetectConflicts([]policy.Rule{
			{ID: "slow", Kind: policy.KindForbidCommand, Commands: []string{"go  test ./..."}},
			{ID: "tests", Kind: kind, WhenPaths: []string{"**/*.go"}, Commands: []string{"go test ./...", "go test ./... "}},
			{ID: "either", Kind: kind, WhenPaths: []string{"**/*.go"}, Commands: []string{"go test ./...", "make test"}},
		})
		if len(found) != 1 || found[0].Kind != ConflictForbidVsRequireCommand || found[0].RuleIDA != "slow" || found[0].RuleIDB != "tests" || fmt.Sprint(found[0].Paths) != "[go test ./...]" {
			t.Errorf("%s: %+v", kind, found)
		}
	}
}

func TestCommandConflictsNormalizeEachRuleOnce(t *testing.T) {
	rules := func(count int) []policy.Rule {
		all := []policy.Rule{}
		for index := range count {
			all = append(all,
				policy.Rule{ID: fmt.Sprint("f", index), Kind: policy.KindForbidCommand, Commands: []string{fmt.Sprint("deploy ", index), "ship it"}},
				policy.Rule{ID: fmt.Sprint("r", index), Kind: policy.KindRequireCommand, WhenPaths: []string{"src/**"}, Commands: []string{fmt.Sprint("make ", index)}})
		}
		return all
	}
	small, large := rules(100), rules(400)
	costs := func(input []policy.Rule) float64 { return testing.AllocsPerRun(3, func() { DetectConflicts(input) }) }
	if few, many := costs(small), costs(large); many > few*6 {
		t.Errorf("four times the rules cost %.0f instead of %.0f allocations", many, few)
	}
}

func TestReadBeforeAForbiddenWriteIsReported(t *testing.T) {
	found := DetectConflicts([]policy.Rule{
		{ID: "deny", Kind: policy.KindDenyWrite, Paths: []string{"gen/**"}},
		{ID: "read", Kind: policy.KindRequireRead, Paths: []string{"gen/**"}, BeforePaths: []string{"docs/gen.md"}},
	})
	if len(found) != 1 || found[0].Kind != ConflictDenyVsRequireRead {
		t.Errorf("%+v", found)
	}
}
