// Package challenge asks whether a passing test run depends on a change. It
// splits the change into code and tests and judges the test command on the
// combinations of old and new. It holds the rules and the receipt; processes
// and files are behind Workspace.
package challenge

import "slices"

// Side selects the old or the new version of one half of the change.
type Side uint8

const (
	New Side = iota
	Old
	// Behavior is the new code with the behavior of the old one: every name of
	// the new code is there, but no change of a function works. Only code has it.
	Behavior
	// Absent leaves the changed files out. Only tests have it.
	Absent
)

// Outcome is what one combination showed.
type Outcome string

const (
	NotRun Outcome = "not_run"
	Green  Outcome = "green"
	Red    Outcome = "red"
	// NoBuild means the combination does not compile, so it says nothing about
	// the tests.
	NoBuild Outcome = "no_build"
	Timeout Outcome = "timeout"
	// Unstable means a repetition gave another outcome.
	Unstable Outcome = "unstable"
	// NoTests means the runner reported that it executed nothing.
	NoTests Outcome = "no_tests"
)

// Result is the statement about the whole change.
type Result string

const (
	ExpectationsChanged Result = "expectations_changed"
	NotLoaded           Result = "not_loaded"
	Unnoticed           Result = "unnoticed"
	PartlyUnnoticed     Result = "partly_unnoticed"
	Supported           Result = "supported"
	BaselineRed         Result = "baseline_red"
	NoCodeChange        Result = "no_code_change"
	Inconclusive        Result = "inconclusive"
	// OldTestsDoNotBuild is information beside a result, because a changed
	// interface causes it as well.
	OldTestsDoNotBuild Result = "old_tests_do_not_build"
)

// Results lists every result in order of precedence.
func Results() []Result {
	return []Result{ExpectationsChanged, NotLoaded, Unnoticed, PartlyUnnoticed, Supported, BaselineRed, NoCodeChange, Inconclusive}
}

// Finding reports whether the result asks the author to do something.
func (result Result) Finding() bool {
	return slices.Contains([]Result{ExpectationsChanged, NotLoaded, Unnoticed}, result)
}

// Reason says why a challenge is inconclusive.
type Reason string

const (
	NotReproduced      Reason = "not_reproduced"
	ReasonUnstable     Reason = "unstable"
	ReasonTimeout      Reason = "timeout"
	BudgetReached      Reason = "budget"
	NoTestsRan         Reason = "no_tests_ran"
	ChangeNotSeparable Reason = "change_not_separable"
	CopyUnavailable    Reason = "copy_unavailable"
	RepositoryChanged  Reason = "repository_changed"
)

func reasons() []Reason {
	return []Reason{NotReproduced, ReasonUnstable, ReasonTimeout, BudgetReached, NoTestsRan, ChangeNotSeparable, CopyUnavailable, RepositoryChanged}
}

// CanaryState says whether the test command reads the changed code at all.
type CanaryState string

const (
	CanaryNotRun    CanaryState = "not_run"
	CanaryLoaded    CanaryState = "loaded"
	CanaryNotLoaded CanaryState = "not_loaded"
)

// Cell is one combination of old and new.
type Cell struct {
	Outcome  Outcome  `json:"outcome"`
	Runs     int      `json:"runs"`
	Millis   int64    `json:"ms"`
	Failures []string `json:"failures,omitempty"`
	// FirstDiagnostic is for the live answer only. It never enters a receipt.
	FirstDiagnostic string `json:"-"`
}

// Cells holds the four combinations. The first word of each comment is the
// code, the second the tests.
type Cells struct {
	// OldOld was green before the change or not.
	OldOld Cell `json:"old_code_old_tests"`
	// OldNew shows whether the tests notice the change.
	OldNew Cell `json:"old_code_new_tests"`
	// MixedBuild runs old code and new tests with the new build inputs.
	MixedBuild *Cell `json:"old_code_new_build,omitempty"`
	// NewOld shows whether the previous expectations still hold.
	NewOld Cell `json:"new_code_old_tests"`
	// NewNew is the run the author reported.
	NewNew Cell `json:"new_code_new_tests"`
}

// Change describes what the procedure needs to know about the change.
type Change struct {
	BuildChanged bool
	// CodeFiles counts the changed code files.
	CodeFiles int
	// PresentCodeFiles counts those that still exist after the change.
	PresentCodeFiles int
	// EditedTests names the existing test files that changed or disappeared.
	// New test files alone cannot take back an old expectation.
	EditedTests []string
	// Mixed is true when a file holds code and tests, so the halves cannot be
	// separated by file. Only its parts can be taken back then.
	Mixed bool
	// NoCodeLines is true when only comments, blank lines, layout and what no running
	// program reads changed.
	NoCodeLines bool
}

// Statement is everything one challenge found out.
type Statement struct {
	Result Result
	Also   []Result
	Reason Reason
	Cells  Cells
	Canary CanaryState
	// Unclassified is true when a red combination decides the result and no
	// build check could tell a failed build from a failed test.
	Unclassified bool
	// Detail is set when the change was split into parts.
	Detail *Detail
	// OldTestsNotBuilding names previous test files that do not build with the
	// new code.
	OldTestsNotBuilding []string
	// OldBehavior is set when the old code may have failed only because it lacks
	// names of the new one.
	OldBehavior *OldBehavior
}

// Comparison returns the whole-change observation and whether the tests
// distinguish only the build inputs. Never use a mixed state as OldOld.
func (cells Cells) Comparison() (Outcome, bool) {
	old := cells.OldNew.Outcome
	if cells.MixedBuild == nil {
		return old, false
	}
	mixed := cells.MixedBuild.Outcome
	switch {
	case old == NoBuild:
		return mixed, false
	case mixed == NoBuild:
		return old, false
	case old != Green && old != Red:
		return old, false
	case mixed == Green && old == Red:
		return Red, true
	default:
		return mixed, false
	}
}

// decide applies the result table to the cells.
func decide(change Change, statement Statement) Statement {
	cells := statement.Cells
	var found []Result
	add := func(result Result, condition bool) {
		if condition {
			found = append(found, result)
		}
	}
	whole, partly := cells.Comparison()
	unnoticed := whole == Green
	noticed := whole == Red && !partly
	if behavior := statement.OldBehavior; behavior.decides() {
		noticed, partly = behavior.noticed(whole)
		unnoticed = !noticed && !partly
		if noticed {
			whole = Red
		}
	}
	// Parts that only a reader wanted to see decide nothing.
	asked := change.Mixed || whole != Timeout && whole != Unstable && whole != NoTests
	if statement.Detail != nil && asked && !unnoticed && !partly {
		result, checked := statement.Detail.result(whole)
		if whole != Red && !statement.OldBehavior.decides() && statement.Detail.CheckedLines < statement.Detail.CodeLines &&
			(result == Unnoticed || result == NotLoaded) {
			checked = false
			statement.Reason = ChangeNotSeparable
		}
		partly = checked && result == PartlyUnnoticed
		noticed = checked && result == Supported || !checked && noticed
		unnoticed = checked && (result == Unnoticed || result == NotLoaded)
		if checked && result == NotLoaded {
			statement.Canary = CanaryNotLoaded
		}
	}
	if cells.NewNew.Outcome != Green {
		// Nothing holds if the reported state itself does not stay green.
		statement.Result, statement.Reason = Inconclusive, reasonFrom(change, Cells{NewNew: cells.NewNew})
		if cells.NewNew.Outcome == NotRun {
			statement.Reason = BudgetReached
		}
		return statement
	}
	oldTestsLost := len(statement.OldTestsNotBuilding) > 0
	oldTestsHold := len(change.EditedTests) == 0 || cells.NewOld.Outcome == Green || cells.NewOld.Outcome == NoBuild
	add(ExpectationsChanged, cells.NewOld.Outcome == Red && cells.OldOld.Outcome == Green)
	// No test has to notice a comment, so this asks nothing of the author.
	add(NoCodeChange, unnoticed && change.NoCodeLines)
	add(NotLoaded, unnoticed && !change.NoCodeLines && statement.Canary == CanaryNotLoaded)
	add(Unnoticed, unnoticed && !change.NoCodeLines && statement.Canary != CanaryNotLoaded)
	add(PartlyUnnoticed, partly)
	add(Supported, noticed && oldTestsHold)
	add(BaselineRed, cells.NewOld.Outcome == Red && cells.OldOld.Outcome == Red)
	if len(found) == 0 {
		statement.Result = Inconclusive
		if statement.Reason == "" {
			statement.Reason = reasonFrom(change, cells)
		}
	} else {
		statement.Result, statement.Also, statement.Reason = found[0], found[1:], ""
	}
	if oldTestsLost {
		statement.Also = append(statement.Also, OldTestsDoNotBuild)
	}
	return statement
}

func reasonFrom(change Change, cells Cells) Reason {
	if cells.MixedBuild != nil {
		cells.OldNew.Outcome, _ = cells.Comparison()
	}
	for _, cell := range []Cell{cells.NewNew, cells.OldNew, cells.NewOld, cells.OldOld} {
		switch cell.Outcome {
		case Unstable:
			return ReasonUnstable
		case Timeout:
			return ReasonTimeout
		case NoTests:
			return NoTestsRan
		case NoBuild:
			return ChangeNotSeparable
		}
	}
	if change.Mixed && cells.NewNew.Outcome == Green {
		return ChangeNotSeparable
	}
	return NotReproduced
}
