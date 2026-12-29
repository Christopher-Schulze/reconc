package challenge

import (
	"context"
	"fmt"
	"slices"
	"testing"
)

// scripted answers with a fixed list of outcomes per combination and records
// the order of the calls.
type scripted struct {
	runs    map[string][]Outcome
	noBuild map[string]bool
	unknown bool
	// testsTell lets a run of the tests answer for the build check.
	testsTell bool
	// narrows lets the known tests run alone, as calls with the word known.
	narrows bool
	parts   []string
	// switches are appended for parts that do not build alone.
	switches []Part
	calls    []string
	cancel   context.CancelFunc
	stopAt   string
	// behavior is what OldBehavior returns.
	behavior *OldBehavior
}

func (s *scripted) OldBehavior(context.Context, bool) (*OldBehavior, error) { return s.behavior, nil }

func (s *scripted) Narrow([]string) (bool, bool) { return s.narrows, s.narrows }

func (s *scripted) TestsTellBuild(Arrangement) bool { return s.testsTell }

func name(arrangement Arrangement) string {
	if arrangement.Narrow {
		arrangement.Narrow = false
		return "known " + name(arrangement)
	}
	switch {
	case arrangement.Unreadable == AllCode:
		return "canary"
	case arrangement.Unreadable != "":
		return "unreadable " + arrangement.Unreadable
	case arrangement.Without != nil:
		return fmt.Sprint("without ", arrangement.Without.Start)
	case arrangement.OldTest != "":
		return "old " + arrangement.OldTest
	}
	return [...]string{"new", "old", "behavior"}[arrangement.Code] + "/" + [...]string{"new", "old", "", "absent"}[arrangement.Tests]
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

func (s *scripted) Test(_ context.Context, arrangement Arrangement) (Run, error) {
	return s.next(name(arrangement)), nil
}

func (s *scripted) Builds(_ context.Context, arrangement Arrangement) (bool, bool, error) {
	return !s.noBuild[name(arrangement)], !s.unknown, nil
}

func (s *scripted) Switches(_ context.Context, detail *Detail, statements bool) error {
	for _, one := range s.switches {
		if one.Kind == PartFunction || statements {
			detail.Parts = append(detail.Parts, one)
		}
	}
	return nil
}

func (s *scripted) Apart(*Detail) ([]Part, error) { return nil, nil }

// Detail gives one part of ten lines per entry of parts.
func (s *scripted) Detail(context.Context) (*Detail, error) {
	detail := &Detail{CodeLines: 10 * len(s.parts)}
	for index, path := range s.parts {
		detail.Parts = append(detail.Parts, Part{Path: path, Kind: PartHunk, Start: index + 1, End: index + 10, Lines: 10, State: NotTried})
	}
	return detail, nil
}

func TestExamine(t *testing.T) {
	green, red := []Outcome{Green}, []Outcome{Red}
	edited := Change{CodeFiles: 1, PresentCodeFiles: 1, EditedTests: []string{"a_test"}}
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
		{name: "no code", change: Change{EditedTests: []string{"a_test"}}, result: NoCodeChange},
		{name: "noticed, tests only added", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red},
			result: Supported, calls: []string{"new/new", "old/new", "old/new", "new/new"}},
		{name: "noticed, old tests hold", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": red, "new/old": green},
			result: Supported, calls: []string{"new/new", "old/new", "old/new", "new/old"}},
		{name: "unnoticed", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": green, "canary": red},
			result: Unnoticed, calls: []string{"new/new", "old/new", "canary"}},
		{name: "not loaded", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": green, "canary": green}, result: NotLoaded},
		{name: "only comments", change: Change{CodeFiles: 1, PresentCodeFiles: 1, NoCodeLines: true}, runs: map[string][]Outcome{"new/new": green, "old/new": green},
			result: NoCodeChange, calls: []string{"new/new", "old/new"}},
		{name: "a comment that a test reads", change: Change{CodeFiles: 1, PresentCodeFiles: 1, NoCodeLines: true}, runs: map[string][]Outcome{"new/new": green, "old/new": red}, result: Supported},
		{name: "only comments and a changed expectation", change: Change{CodeFiles: 1, PresentCodeFiles: 1, NoCodeLines: true, EditedTests: []string{"a_test"}},
			runs: map[string][]Outcome{"new/new": green, "old/new": green, "new/old": red, "old/old": green}, result: ExpectationsChanged, also: []Result{NoCodeChange}},
		{name: "only deletions", change: Change{CodeFiles: 1}, runs: map[string][]Outcome{"new/new": green, "old/new": green},
			result: Unnoticed, calls: []string{"new/new", "old/new"}},
		{name: "expectation changed", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": red, "new/old": red, "old/old": green},
			result: ExpectationsChanged},
		{name: "expectation changed and unnoticed", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": green, "canary": red, "new/old": red, "old/old": green},
			result: ExpectationsChanged, also: []Result{Unnoticed}},
		{name: "baseline red", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": red, "new/old": red, "old/old": red}, result: BaselineRed},
		{name: "unnoticed on a red baseline", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": green, "canary": red, "new/old": red, "old/old": red},
			result: Unnoticed, also: []Result{BaselineRed}},
		{name: "a failing run spoils the copy", change: plain, runs: map[string][]Outcome{"new/new": {Green, Red}, "old/new": red},
			result: Inconclusive, reason: ReasonUnstable},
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
		{name: "budget during the first run", change: plain, stopAt: "new/new", result: Inconclusive, reason: BudgetReached},
		{name: "budget during the second run", change: plain, runs: map[string][]Outcome{"new/new": green}, stopAt: "old/new", result: Inconclusive, reason: BudgetReached},
		{name: "budget after a finding", change: edited, runs: map[string][]Outcome{"new/new": green, "old/new": green}, stopAt: "canary", result: Unnoticed},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			workspace := &scripted{runs: test.runs, noBuild: test.noBuild, cancel: cancel, stopAt: test.stopAt}
			got, err := Examine(ctx, test.change, workspace, false)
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
		got, err := Examine(context.Background(), Change{CodeFiles: 1, PresentCodeFiles: 1}, workspace, false)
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
		"src/app/app.config.ts": Code, "src/tsconfig.json": Support, "app/jest.config.js": Support,
		"README.md": Documentation, "docs/guide.md": Documentation, ".github/workflows/ci.yml": Support, ".reconc.yml": Support,
		"spec/parse.go": Code, "internal/fixtures/load.go": Code, "src/spec/parse.ts": Code, "spec/cart_spec.rb": Tests,
		"spec/support/helper.rb": Tests, "fixtures/order.json": Tests, "test/spec/order.ts": Tests, "src/spec/parse.test.ts": Tests,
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

func TestExamineParts(t *testing.T) {
	green, red := []Outcome{Green}, []Outcome{Red}
	plain := Change{CodeFiles: 1, PresentCodeFiles: 1}
	mixed := Change{CodeFiles: 1, PresentCodeFiles: 1, Mixed: true}
	two := Change{CodeFiles: 1, PresentCodeFiles: 1, EditedTests: []string{"a_test", "b_test"}}
	for _, test := range []struct {
		name    string
		change  Change
		detail  bool
		runs    map[string][]Outcome
		noBuild map[string]bool
		parts   []string
		stopAt  string
		// behavior prepares the old behavior.
		behavior bool
		result   Result
		also     []Result
		reason   Reason
		states   []PartState
		checked  int
	}{
		{name: "old code does not build, parts noticed", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red, "without 1": red, "without 2": red},
			noBuild: map[string]bool{"old/new": true}, parts: []string{"a", "a"}, result: Supported, states: []PartState{Noticed, Noticed}, checked: 20},
		{name: "one part unnoticed", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red, "without 1": red, "without 2": green, "unreadable b": red},
			noBuild: map[string]bool{"old/new": true}, parts: []string{"a", "b"}, result: PartlyUnnoticed, states: []PartState{Noticed, PartUnnoticed}, checked: 20},
		{name: "partial silence cannot block", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red, "without 1": green, "unreadable a": red},
			noBuild: map[string]bool{"old/new": true, "without 2": true}, parts: []string{"a", "b"}, result: Inconclusive, reason: ChangeNotSeparable, states: []PartState{PartUnnoticed, NotCheckable}, checked: 10},
		{name: "none loaded", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red, "without 1": green, "without 2": green, "unreadable a": green},
			noBuild: map[string]bool{"old/new": true}, parts: []string{"a", "a"}, result: NotLoaded, states: []PartState{PartNotLoaded, PartNotLoaded}, checked: 20},
		{name: "nothing builds", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red},
			noBuild: map[string]bool{"old/new": true, "without 1": true}, parts: []string{"a"}, result: Inconclusive, reason: ChangeNotSeparable, states: []PartState{NotCheckable}},
		{name: "only the whole is noticed", change: plain, detail: true, runs: map[string][]Outcome{"new/new": green, "old/new": red, "without 1": green, "without 2": green, "unreadable a": red},
			parts: []string{"a", "a"}, result: PartlyUnnoticed, states: []PartState{PartUnnoticed, PartUnnoticed}, checked: 20},
		{name: "the only part is the whole", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red}, parts: []string{"a"}, result: Supported, states: []PartState{Noticed}, checked: 10},
		{name: "a silent part without anybody asking", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red, "without 1": green, "without 2": red, "unreadable a": red},
			parts: []string{"a", "b"}, result: PartlyUnnoticed, states: []PartState{PartUnnoticed, Noticed}, checked: 20},
		{name: "wanted detail of an unnoticed change", change: plain, detail: true, runs: map[string][]Outcome{"new/new": green, "old/new": green, "canary": red, "without 1": green, "unreadable a": red},
			parts: []string{"a"}, result: Unnoticed, states: []PartState{PartUnnoticed}, checked: 10},
		{name: "wanted detail of a change that hangs as a whole", change: plain, detail: true, runs: map[string][]Outcome{"new/new": green, "old/new": {Timeout}, "without 1": red, "without 2": red},
			parts: []string{"a", "b"}, result: Inconclusive, reason: ReasonTimeout, states: []PartState{Noticed, Noticed}, checked: 20},
		{name: "unstable and hanging parts", change: mixed, runs: map[string][]Outcome{"new/new": green, "without 1": {Red, Green}, "without 2": {Timeout}, "without 3": red},
			parts: []string{"a", "a", "a"}, result: Supported, states: []PartState{PartUnstable, NotTried, Noticed}, checked: 10},
		{name: "budget between parts", change: mixed, runs: map[string][]Outcome{"new/new": green, "without 1": red}, stopAt: "without 2",
			parts: []string{"a", "a", "a"}, result: Inconclusive, reason: BudgetReached, states: []PartState{Noticed, NotTried, NotTried}, checked: 10},
		{name: "budget during the old behavior", change: plain, runs: map[string][]Outcome{"new/new": green, "old/new": red, "behavior/old": green}, stopAt: "behavior/new", behavior: true,
			result: Inconclusive, reason: BudgetReached},
		{name: "budget before the first part", change: mixed, runs: map[string][]Outcome{"new/new": green}, stopAt: "without 1",
			parts: []string{"a"}, result: Inconclusive, reason: BudgetReached, states: []PartState{NotTried}},
		{name: "one previous test file still builds and fails", change: two, runs: map[string][]Outcome{"new/new": green, "old/new": red, "new/old": red, "old a_test": red, "old b_test": red, "old/old": green},
			noBuild: map[string]bool{"new/old": true, "old a_test": true}, result: ExpectationsChanged, also: []Result{OldTestsDoNotBuild}},
		{name: "one previous test file still builds and holds", change: two, runs: map[string][]Outcome{"new/new": green, "old/new": red, "new/old": red, "old a_test": red, "old b_test": green},
			noBuild: map[string]bool{"new/old": true, "old a_test": true}, result: Supported, also: []Result{OldTestsDoNotBuild}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			workspace := &scripted{runs: test.runs, noBuild: test.noBuild, parts: test.parts, cancel: cancel, stopAt: test.stopAt}
			if test.behavior {
				workspace.behavior = &OldBehavior{}
			}
			got, err := Examine(ctx, test.change, workspace, test.detail)
			if err != nil {
				t.Fatal(err)
			}
			if got.Result != test.result || !slices.Equal(got.Also, test.also) || got.Reason != test.reason {
				t.Fatalf("got %s also %v reason %q, want %s %v %q", got.Result, got.Also, got.Reason, test.result, test.also, test.reason)
			}
			if (got.Detail != nil) != (test.states != nil) {
				t.Fatalf("detail = %+v", got.Detail)
			}
			if got.Detail == nil {
				return
			}
			var states []PartState
			for _, part := range got.Detail.Parts {
				states = append(states, part.State)
			}
			if !slices.Equal(states, test.states) || got.Detail.CheckedLines != test.checked {
				t.Errorf("states %v checked %d, want %v %d", states, got.Detail.CheckedLines, test.states, test.checked)
			}
		})
	}
}

// What lies behind the limit is shown on demand and never changes the answer.
func TestDepthNeverChangesTheAnswer(t *testing.T) {
	green, red := []Outcome{Green}, []Outcome{Red}
	runs := map[string][]Outcome{"new/new": green, "old/new": red, "unreadable a": red}
	var parts []string
	for index := range MaxDecidingParts + 3 {
		parts = append(parts, "a")
		runs[fmt.Sprint("without ", index+1)] = red
	}
	last := fmt.Sprint("without ", len(parts))
	runs[last] = green
	for _, detail := range []bool{false, true} {
		workspace := &scripted{runs: runs, parts: parts}
		got, err := Examine(context.Background(), Change{CodeFiles: 1, PresentCodeFiles: 1}, workspace, detail)
		if err != nil || got.Result != Supported || !got.Detail.Limited() {
			t.Fatalf("detail %v: %s %v", detail, got.Result, err)
		}
		if state := got.Detail.Parts[len(parts)-1].State; (state == PartUnnoticed) != detail || slices.Contains(workspace.calls, last) != detail {
			t.Errorf("detail %v: %s %v", detail, state, workspace.calls)
		}
		if want := 10 * MaxDecidingParts; !detail && got.Detail.CheckedLines != want {
			t.Errorf("checked %d, want %d", got.Detail.CheckedLines, want)
		}
	}
}

// A short run of the tests answers for the build check. Only a red one that
// does not name a failed build is still checked.
func TestShortTestsAnswerForTheBuildCheck(t *testing.T) {
	for _, test := range []struct {
		name    string
		outcome []Outcome
		noBuild bool
		state   PartState
		calls   []string
	}{
		{"green", []Outcome{Green}, false, PartUnnoticed, []string{"without 1", "unreadable a.go"}},
		{"red", []Outcome{Red}, false, Noticed, []string{"without 1", "without 1"}},
		{"red without a build", []Outcome{Red}, true, NotCheckable, []string{"without 1"}},
		{"unstable", []Outcome{Red, Green}, false, PartUnstable, []string{"without 1", "without 1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := &scripted{testsTell: true, runs: map[string][]Outcome{"without 1": test.outcome, "unreadable a.go": {Red}}, noBuild: map[string]bool{"without 1": test.noBuild}}
			e := &examination{ctx: t.Context(), workspace: workspace, statement: &Statement{}}
			state, err := e.partState(&Part{Path: "a.go", Kind: PartHunk, Start: 1, End: 1}, map[string]bool{})
			if err != nil || state != test.state || !slices.Equal(workspace.calls, test.calls) {
				t.Errorf("%s %v, calls %v, want %s %v", state, err, workspace.calls, test.state, test.calls)
			}
		})
	}
}

// The tests that notice the whole change answer first for each part.
func TestKnownTestsAnswerFirst(t *testing.T) {
	for _, test := range []struct {
		name    string
		known   []Outcome
		noBuild bool
		state   PartState
		calls   []string
		partly  bool
		all     Outcome
	}{
		{"confirmed by all tests", []Outcome{Red}, false, Noticed, []string{"known without 1", "without 1"}, true, Red},
		{"only without the tests before", []Outcome{Red}, false, PartUnnoticed, []string{"known without 1", "without 1", "without 1", "unreadable a.go"}, true, Green},
		{"noticed", []Outcome{Red}, false, Noticed, []string{"known without 1", "known without 1"}, false, Green},
		{"not by them", []Outcome{Green}, false, PartUnnoticed, []string{"known without 1", "without 1", "unreadable a.go"}, false, Green},
		{"none of them there", []Outcome{NoTests}, false, PartUnnoticed, []string{"known without 1", "without 1", "unreadable a.go"}, false, Green},
		{"unstable", []Outcome{Red, Green}, false, PartUnstable, []string{"known without 1", "known without 1"}, false, Green},
		{"does not build", nil, true, NotCheckable, nil, false, Green},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := &scripted{runs: map[string][]Outcome{"known without 1": test.known, "without 1": {test.all}, "unreadable a.go": {Red}}, noBuild: map[string]bool{"known without 1": test.noBuild}}
			e := &examination{ctx: t.Context(), workspace: workspace, statement: &Statement{}, narrow: true, narrowWhole: !test.partly}
			state, err := e.partState(&Part{Path: "a.go", Kind: PartHunk, Start: 1, End: 1}, map[string]bool{})
			if err != nil || state != test.state || !slices.Equal(workspace.calls, test.calls) {
				t.Errorf("%s %v, calls %v, want %s %v", state, err, workspace.calls, test.state, test.calls)
			}
		})
	}
	// Tests that fail alone on the new state say nothing about a part.
	for outcome, want := range map[Outcome]bool{Green: true, Red: false, NoTests: false} {
		e := &examination{ctx: t.Context(), workspace: &scripted{narrows: true, runs: map[string][]Outcome{"known new/new": {outcome}}}, statement: &Statement{}}
		if err := e.narrowTests([]string{"m/a::TestA"}); err != nil || e.narrow != want {
			t.Errorf("%s: %v %v", outcome, e.narrow, err)
		}
	}
}
