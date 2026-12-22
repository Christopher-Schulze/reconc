package challenge

import (
	"context"
	"slices"
	"testing"
)

// scripted answers with a fixed list of outcomes per combination and records
// the order of the calls.
type scripted struct {
	runs    map[string][]Outcome
	noBuild map[string]bool
	unknown bool
	calls   []string
	cancel  context.CancelFunc
	stopAt  string
}

func name(code, tests Side) string {
	return [...]string{"new", "old"}[code] + "/" + [...]string{"new", "old"}[tests]
}

func (s *scripted) next(key string) Run {
	s.calls = append(s.calls, key)
	if key == s.stopAt {
		s.cancel()
		return Run{Outcome: Timeout}
	}
	outcomes := s.runs[key]
	if len(outcomes) == 0 {
		panic("unexpected run " + key)
	}
	if len(outcomes) > 1 {
		s.runs[key] = outcomes[1:]
	}
	return Run{Outcome: outcomes[0]}
}

func (s *scripted) Test(_ context.Context, code, tests Side) (Run, error) {
	return s.next(name(code, tests)), nil
}

func (s *scripted) Builds(_ context.Context, code, tests Side) (bool, bool, error) {
	return !s.noBuild[name(code, tests)], !s.unknown, nil
}

func (s *scripted) TestWithoutContent(context.Context) (Run, error) { return s.next("canary"), nil }

func TestExamine(t *testing.T) {
	green, red := []Outcome{Green}, []Outcome{Red}
	edited := Change{CodeFiles: 1, PresentCodeFiles: 1, TestsEdited: true}
	plain := Change{CodeFiles: 1, PresentCodeFiles: 1}
	for _, test := range []struct {
		name    string
		change  Change
		runs    map[string][]Outcome
		noBuild map[string]bool
		stopAt  string
		result  Result
		also    []Result
		reason  Reason
		calls   []string
	}{
		{name: "no code", change: Change{TestsEdited: true}, result: NoCodeChange},
		{name: "noticed, tests only added", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red},
			result: Supported, calls: []string{"new/new", "old/new", "old/new"}},
		{name: "noticed, old tests hold", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": red, "new/old": green},
			result: Supported, calls: []string{"new/new", "old/new", "old/new", "new/old"}},
		{name: "unnoticed", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": green, "canary": red},
			result: Unnoticed, calls: []string{"new/new", "old/new", "canary"}},
		{name: "not loaded", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": green, "canary": green}, result: NotLoaded},
		{name: "only deletions", change: Change{CodeFiles: 1}, runs: map[string][]Outcome{"new/new": green, "old/new": green},
			result: Unnoticed, calls: []string{"new/new", "old/new"}},
		{name: "expectation changed", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": red, "new/old": red, "old/old": green},
			result: ExpectationsChanged},
		{name: "expectation changed and unnoticed", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": green, "canary": red, "new/old": red, "old/old": green},
			result: ExpectationsChanged, also: []Result{Unnoticed}},
		{name: "baseline red", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": red, "new/old": red, "old/old": red}, result: BaselineRed},
		{name: "unnoticed on a red baseline", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": green, "canary": red, "new/old": red, "old/old": red},
			result: Unnoticed, also: []Result{BaselineRed}},
		{name: "copy is red", change: plain, runs: map[string][]Outcome{"new/new": red}, result: Inconclusive, reason: NotReproduced, calls: []string{"new/new", "new/new"}},
		{name: "flaky report", change: plain, runs: map[string][]Outcome{"new/new": {Red, Green}}, result: Inconclusive, reason: ReasonUnstable},
		{name: "flaky with the old code", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": {Red, Green}}, result: Inconclusive, reason: ReasonUnstable},
		{name: "old code does not build", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red}, noBuild: map[string]bool{"old/new": true},
			result: Inconclusive, reason: ChangeNotSeparable, calls: []string{"new/new", "old/new"}},
		{name: "old tests do not build", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": red, "new/old": red}, noBuild: map[string]bool{"new/old": true},
			result: Supported, also: []Result{OldTestsDoNotBuild}},
		{name: "hanging old code", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": {Timeout}}, result: Inconclusive, reason: ReasonTimeout},
		{name: "no tests", change: plain, runs: map[string][]Outcome{"new/new": {NoTests}}, result: Inconclusive, reason: NoTestsRan},
		{name: "mixed file", change: Change{CodeFiles: 1, PresentCodeFiles: 1, Mixed: true}, runs: map[string][]Outcome{"new/new": green},
			result: Inconclusive, reason: ChangeNotSeparable, calls: []string{"new/new"}},
		{name: "budget during the old tests", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": red}, stopAt: "new/old",
			result: Inconclusive, reason: BudgetReached},
		{name: "budget after a finding", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": green}, stopAt: "canary", result: Unnoticed},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			workspace := &scripted{runs: test.runs, noBuild: test.noBuild, cancel: cancel, stopAt: test.stopAt}
			got, err := Examine(ctx, test.change, workspace)
			if err != nil {
				t.Fatal(err)
			}
			if got.Result != test.result || !slices.Equal(got.Also, test.also) || got.Reason != test.reason {
				t.Fatalf("got %s also %v reason %q, want %s %v %q", got.Result, got.Also, got.Reason, test.result, test.also, test.reason)
			}
			if test.calls != nil && !slices.Equal(workspace.calls, test.calls) {
				t.Fatalf("runs = %v, want %v", workspace.calls, test.calls)
			}
		})
	}
}

func TestExamineSaysWhenABuildCheckIsMissing(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		workspace := &scripted{unknown: unknown, runs: map[string][]Outcome{"new/new": {Green}, "old/new": {Red}}}
		got, err := Examine(context.Background(), Change{CodeFiles: 1, PresentCodeFiles: 1}, workspace)
		if err != nil || got.Result != Supported || got.Unclassified != unknown {
			t.Fatalf("unknown=%t: %+v, %v", unknown, got, err)
		}
	}
}

func TestGroupOf(t *testing.T) {
	for path, want := range map[string]Group{
		"price/price.go": Code, "price/price_test.go": Tests, "price/testdata/a.json": Tests, "src/test/java/ATest.java": Tests,
		"app/test_total.py": Tests, "app/contest.py": Code, "app/total.py": Code, "conftest.py": Tests, "web/cart.test.tsx": Tests,
		"web/__snapshots__/a.snap": Tests, "web/cart.tsx": Code, "package.json": Support, "web/vite.config.ts": Support, "go.sum": Support,
		"README.md": Documentation, "docs/guide.md": Documentation, ".github/workflows/ci.yml": Support, ".reconc.yml": Support,
		"tests/helper.sh": Tests, "test.sh": Tests, "bin/run.sh": Code, "latest/latest.go": Code, "setup.py": Support,
	} {
		if got := GroupOf(path); got != want {
			t.Errorf("GroupOf(%q) = %d, want %d", path, got, want)
		}
	}
	if got := GroupOf("src/lib.rs", nil, []byte("fn a() {}\n#[cfg(test)]\nmod tests {}\n")); got != Mixed {
		t.Errorf("Rust file with a test module = %d", got)
	}
	if got := GroupOf("src/lib.rs", []byte("fn a() {}\n")); got != Code {
		t.Errorf("Rust file without tests = %d", got)
	}
}
