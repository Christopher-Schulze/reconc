package challenge

import (
	"context"
	"slices"
	"testing"
	"time"

	"reconc.dev/reconc/internal/workstate"
)

func TestOldBehaviorDecidesOnlyWhenItIsConfirmed(t *testing.T) {
	green, red := []Outcome{Green}, []Outcome{Red}
	outside := func(paths ...string) func() *Detail {
		return func() *Detail {
			detail := &Detail{CodeLines: 10 * len(paths)}
			for index, path := range paths {
				detail.Parts = append(detail.Parts, Part{Path: path, Kind: PartHunk, Start: index + 1, End: index + 10, Lines: 10, State: NotTried})
			}
			return detail
		}
	}
	none := func() *Detail { return nil }
	for _, test := range []struct {
		name    string
		old     Outcome
		noBuild map[string]bool
		runs    map[string][]Outcome
		outside func() *Detail
		prepare BehaviorState
		result  Result
		state   BehaviorState
		calls   []string
	}{
		{name: "the tests show the new behavior", old: NoBuild, outside: outside("a"), runs: map[string][]Outcome{"behavior/old": green, "behavior/new": red, "without 1": red},
			result: Supported, state: BehaviorConfirmed, calls: []string{"new/new", "old/new", "behavior/old", "behavior/new", "behavior/new", "without 1", "without 1", "new/new"}},
		{name: "a part of the new behavior is not noticed", old: NoBuild, outside: outside("a"), runs: map[string][]Outcome{"behavior/old": green, "behavior/new": red, "without 1": green, "unreadable part": red},
			result: PartlyUnnoticed, state: BehaviorConfirmed},
		{name: "the old code only lacked the names", old: NoBuild, outside: none, runs: map[string][]Outcome{"behavior/old": green, "behavior/new": green},
			result: Unnoticed, state: BehaviorConfirmed, calls: []string{"new/new", "old/new", "behavior/old", "behavior/new"}},
		{name: "the same without a build check", old: Red, outside: none, runs: map[string][]Outcome{"behavior/old": green, "behavior/new": green}, result: Unnoticed, state: BehaviorConfirmed},
		{name: "a line outside is noticed", old: Red, outside: outside("a"), runs: map[string][]Outcome{"behavior/old": green, "behavior/new": green, "without 1": red},
			result: PartlyUnnoticed, state: BehaviorConfirmed},
		{name: "a line outside is not noticed", old: Red, outside: outside("a"), runs: map[string][]Outcome{"behavior/old": green, "behavior/new": green, "without 1": green, "unreadable a": red},
			result: Unnoticed, state: BehaviorConfirmed},
		{name: "what was not checked can explain the red", old: Red, outside: outside("a"), noBuild: map[string]bool{"without 1": true}, runs: map[string][]Outcome{"behavior/old": green, "behavior/new": green},
			result: PartlyUnnoticed, state: BehaviorConfirmed},
		{name: "a missing build explains itself", old: NoBuild, outside: outside("a"), noBuild: map[string]bool{"without 1": true}, runs: map[string][]Outcome{"behavior/old": green, "behavior/new": green},
			result: Unnoticed, state: BehaviorConfirmed},
		{name: "old tests break, so the lines answer", old: NoBuild, outside: none, runs: map[string][]Outcome{"behavior/old": red, "without 1": green, "unreadable part": red}, result: Unnoticed, state: BehaviorOldTestsFail},
		{name: "old tests break, so a red stays", old: Red, outside: none, runs: map[string][]Outcome{"behavior/old": red}, result: Supported, state: BehaviorOldTestsFail},
		{name: "unchanged tests confirm", old: NoBuild, outside: none, noBuild: map[string]bool{"behavior/old": true}, runs: map[string][]Outcome{"behavior/old": red, "behavior/absent": green, "behavior/new": red, "without 1": red},
			result: Supported, state: BehaviorConfirmed},
		{name: "no old test runs", old: NoBuild, outside: none, runs: map[string][]Outcome{"behavior/old": {NoTests}, "without 1": red}, result: Supported, state: BehaviorUnconfirmed},
		{name: "a new test is unstable", old: NoBuild, outside: none, runs: map[string][]Outcome{"behavior/old": green, "behavior/new": {Red, Green}, "without 1": red}, result: Supported, state: BehaviorNotSettled},
		{name: "prepared without a build", old: NoBuild, outside: none, prepare: BehaviorNoBuild, runs: map[string][]Outcome{"without 1": red}, result: Supported, state: BehaviorNoBuild},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := &scripted{runs: map[string][]Outcome{"new/new": green, "old/new": red}, noBuild: map[string]bool{"old/new": test.old == NoBuild}, parts: []string{"part"},
				behavior: &OldBehavior{State: test.prepare, Outside: test.outside(), Restored: []Function{{Path: "a", Name: "F"}}, Emptied: []Function{}}}
			for key, outcomes := range test.runs {
				workspace.runs[key] = outcomes
			}
			for key, broken := range test.noBuild {
				workspace.noBuild[key] = broken
			}
			got, err := Examine(context.Background(), Change{CodeFiles: 1, PresentCodeFiles: 1}, workspace, false)
			if err != nil {
				t.Fatal(err)
			}
			if got.Result != test.result || got.OldBehavior == nil || got.OldBehavior.State != test.state {
				t.Fatalf("result %s behavior %+v, want %s %s\nruns %v", got.Result, got.OldBehavior, test.result, test.state, workspace.calls)
			}
			if test.calls != nil && !slices.Equal(workspace.calls, test.calls) {
				t.Fatalf("runs %v, want %v", workspace.calls, test.calls)
			}
			if (got.Detail != nil) != (test.old == NoBuild && test.state != BehaviorConfirmed || test.state == BehaviorConfirmed && got.OldBehavior.NewTests.Outcome == Red || test.state == BehaviorOldTestsFail) {
				t.Errorf("detail = %+v", got.Detail)
			}
		})
	}
}

func TestReceiptKeepsTheOldBehavior(t *testing.T) {
	now := time.Now().UTC()
	none := Cell{Outcome: NotRun}
	receipt := Receipt{RepoRoot: "/r", Base: workstate.Unborn, State: workstate.State{Head: workstate.Unborn, Paths: map[string]string{}}, RuleID: "r", RuleDigest: "d", Command: "c",
		Cells: Cells{OldOld: none, OldNew: none, NewOld: none, NewNew: none}, Canary: CanaryNotRun, Result: Supported, Also: []Result{}, StartedAt: now, CompletedAt: now, ChangedLines: 3,
		OldBehavior: &OldBehavior{State: BehaviorConfirmed, OldTests: none, NewTests: none, Restored: []Function{}, Emptied: []Function{}}}
	if _, err := receipt.Seal(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*OldBehavior){
		"state":   func(b *OldBehavior) { b.State = "guessed" },
		"label":   func(b *OldBehavior) { b.Tests = []TestLabel{{Shows: "both"}} },
		"names":   func(b *OldBehavior) { b.Emptied = make([]Function, MaxNames+1) },
		"outside": func(b *OldBehavior) { b.Outside = &Detail{CodeLines: 4} },
	} {
		broken := *receipt.OldBehavior
		change(&broken)
		copied := receipt
		copied.OldBehavior = &broken
		if _, err := copied.Seal(); err == nil {
			t.Errorf("an invalid %s was sealed", name)
		}
	}
}
