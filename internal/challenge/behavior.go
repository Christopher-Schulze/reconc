package challenge

import (
	"errors"
	"slices"
)

// MaxNames bounds each list of functions and tests of one challenge.
const MaxNames = 500

// BehaviorState says whether the old behavior with new names may decide.
type BehaviorState string

const (
	// BehaviorConfirmed: it builds, and the old tests pass on it.
	BehaviorConfirmed BehaviorState = "confirmed"
	// BehaviorUnsupported: no changed file is in a language that can be taken
	// back this way, or the tool that reads the language is missing.
	BehaviorUnsupported BehaviorState = "unsupported"
	// BehaviorNoBuild: old bodies do not build with the new code.
	BehaviorNoBuild BehaviorState = "no_build"
	// BehaviorOldTestsFail: old tests fail on it, so it is not the old behavior.
	BehaviorOldTestsFail BehaviorState = "old_tests_fail"
	// BehaviorUnconfirmed: no old test could run on it.
	BehaviorUnconfirmed BehaviorState = "unconfirmed"
	// BehaviorNotSettled: a run was unstable or did not end in time.
	BehaviorNotSettled BehaviorState = "not_settled"
)

func behaviorStates() []BehaviorState {
	return []BehaviorState{BehaviorConfirmed, BehaviorUnsupported, BehaviorNoBuild, BehaviorOldTestsFail, BehaviorUnconfirmed, BehaviorNotSettled}
}

// Shows says what a changed test depends on.
type Shows string

const (
	// ShowsNew: the test fails with the old behavior.
	ShowsNew Shows = "new_behavior"
	// ShowsOld: the test passes with the old behavior too, so it guards it.
	ShowsOld Shows = "old_behavior"
)

// Function is one function of the change.
type Function struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// TestLabel says what one changed test showed on the old behavior.
type TestLabel struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Shows Shows  `json:"shows"`
}

// OldBehavior is the answer of the new code in which every changed function has
// its old body and every added one does nothing.
type OldBehavior struct {
	State BehaviorState `json:"state"`
	// OldTests must be green, or the state is not the old behavior.
	OldTests Cell `json:"old_tests"`
	// WithoutChangedTests is true when the old versions of changed tests do not
	// build with the new names, so that only unchanged tests confirmed the state.
	WithoutChangedTests bool `json:"without_changed_tests,omitempty"`
	NewTests            Cell `json:"new_tests"`
	// Restored functions have their old body, Emptied ones return zero values.
	Restored []Function  `json:"restored"`
	Emptied  []Function  `json:"emptied"`
	Tests    []TestLabel `json:"tests,omitempty"`
	// Outside holds the changed lines outside of these functions. They keep their
	// new content, so they are checked alone if the new tests pass.
	Outside *Detail `json:"outside,omitempty"`
}

func (behavior *OldBehavior) decides() bool {
	return behavior != nil && behavior.State == BehaviorConfirmed
}

// noticed applies the rules. whole is what the plain old code showed.
func (behavior *OldBehavior) noticed(whole Outcome) (noticed, partly bool) {
	if behavior.NewTests.Outcome == Red {
		return true, false
	}
	if behavior.Outside == nil {
		return false, false
	}
	for _, part := range behavior.Outside.Parts {
		switch part.State {
		case Noticed:
			return false, true
		case PartUnnoticed, PartNotLoaded:
		default:
			// The old code failed without a missing build, and what was not
			// checked can be the reason.
			partly = partly || whole == Red
		}
	}
	return false, partly
}

func (behavior *OldBehavior) validate(changedLines int) error {
	if behavior == nil {
		return nil
	}
	if !slices.Contains(behaviorStates(), behavior.State) || len(behavior.Restored) > MaxNames || len(behavior.Emptied) > MaxNames || len(behavior.Tests) > MaxNames {
		return errors.New("challenge receipt old behavior is invalid")
	}
	for _, test := range behavior.Tests {
		if test.Shows != ShowsNew && test.Shows != ShowsOld {
			return errors.New("challenge receipt has an unknown test label")
		}
	}
	return behavior.Outside.validate(changedLines)
}

// oldBehavior asks the tests about the old behavior with new names. The old
// tests come first: a state that breaks them is not the old behavior.
func (e *examination) oldBehavior(noBuild bool) error {
	behavior, err := e.workspace.OldBehavior(e.ctx, noBuild)
	if err != nil || behavior == nil {
		return err
	}
	if e.ctx.Err() != nil {
		return nil
	}
	behavior.OldTests, behavior.NewTests = Cell{Outcome: NotRun}, Cell{Outcome: NotRun}
	e.statement.OldBehavior = behavior
	if behavior.State != "" {
		return nil
	}
	unclassified := e.statement.Unclassified
	if err := e.combination(&behavior.OldTests, Arrangement{Code: Behavior, Tests: Old}); err != nil {
		return err
	}
	if behavior.OldTests.Outcome == NoBuild {
		// A changed interface leaves the unchanged tests as witnesses.
		behavior.WithoutChangedTests = true
		if err := e.combination(&behavior.OldTests, Arrangement{Code: Behavior, Tests: Absent}); err != nil {
			return err
		}
	}
	e.statement.Unclassified = unclassified
	switch behavior.OldTests.Outcome {
	case Green:
	case Red:
		behavior.State = BehaviorOldTestsFail
		return nil
	case NoBuild, NoTests:
		behavior.State = BehaviorUnconfirmed
		return nil
	default:
		behavior.State = BehaviorNotSettled
		return nil
	}
	if err := e.repeated(&behavior.NewTests, Arrangement{Code: Behavior, Labels: true}); err != nil {
		return err
	}
	behavior.Tests = e.labels
	if behavior.NewTests.Outcome != Red && behavior.NewTests.Outcome != Green || e.ctx.Err() != nil {
		behavior.State, behavior.Tests = BehaviorNotSettled, nil
		return nil
	}
	behavior.State = BehaviorConfirmed
	if outside := behavior.Outside; outside != nil && behavior.NewTests.Outcome == Green {
		if err := e.examineParts(outside, false, true); err != nil {
			return err
		}
		outside.CheckedLines = outside.lines(Noticed, PartUnnoticed, PartNotLoaded)
	}
	return nil
}
