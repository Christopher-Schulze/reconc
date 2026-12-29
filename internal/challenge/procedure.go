package challenge

import (
	"context"
	"slices"
	"time"
)

// Run is one execution of the test command.
type Run struct {
	Outcome  Outcome
	Duration time.Duration
	// NoBuild is true if the output of a red run says that a test did not
	// compile. A build check does not always see the same files.
	NoBuild bool
	// Tests holds the changed tests, if the arrangement asked for them and the
	// runner names what it executed.
	Tests           []TestLabel
	Failures        []string
	FirstDiagnostic string
}

// AllCode makes every changed code file unreadable.
const AllCode = "*"

// Arrangement says what the private copy holds. The zero value is the new code
// with the new tests.
type Arrangement struct {
	Build       Side
	Code, Tests Side
	// Without is the part to take back.
	Without *Part
	// Unreadable names one changed code file, or AllCode, whose content is
	// replaced by text that no language accepts.
	Unreadable string
	// OldTest names the only test file to take back.
	OldTest string
	// Labels asks which of the changed tests failed.
	Labels bool
	// First ends a run at its first failing test, because nobody asks for the
	// others.
	First bool
	// Narrow is the shorter run that Workspace.Narrow prepared.
	Narrow bool
}

// Workspace is the private copy a challenge works in.
type Workspace interface {
	// Test arranges the copy and runs the command. Its outcome is Green, Red,
	// NoTests or Timeout.
	Test(ctx context.Context, arrangement Arrangement) (Run, error)
	// Builds reports whether the arrangement compiles. known is false when no
	// build check exists or the check fails on the unchanged new state.
	Builds(ctx context.Context, arrangement Arrangement) (built, known bool, err error)
	// TestsTellBuild is true if a run of the tests is short and says by itself
	// whether the arrangement compiled.
	TestsTellBuild(arrangement Arrangement) bool
	// Narrow prepares shorter runs that hold these tests. limited is false if the
	// command cannot be shortened. whole is true if the tests keep everything
	// that ran before them in their process.
	Narrow(failures []string) (limited, whole bool)
	// Detail splits the code change into parts, the largest first.
	Detail(ctx context.Context) (*Detail, error)
	// Switches appends the settled parts of added code that cannot be taken
	// back alone: functions, and with statements also every statement.
	Switches(ctx context.Context, detail *Detail, statements bool) error
	// Apart cuts the added functions out of a noticed part that Switches did not
	// ask about.
	Apart(detail *Detail) ([]Part, error)
	// OldBehavior prepares the side Behavior. It returns nil if that side would
	// say nothing new. noBuild is true when the old code does not build with the
	// new tests; otherwise only names that no build check looks for can be missing.
	OldBehavior(ctx context.Context, noBuild bool) (*OldBehavior, error)
}

// Examine runs the procedure: each combination only if an earlier answer needs
// it, and every red that decides something twice. The change is split into
// parts if its halves cannot be separated, if the tests notice it as a whole,
// or if detail is wanted.
func Examine(ctx context.Context, change Change, workspace Workspace, detail bool) (Statement, error) {
	statement := Statement{Canary: CanaryNotRun, Cells: Cells{
		OldOld: Cell{Outcome: NotRun}, OldNew: Cell{Outcome: NotRun}, NewOld: Cell{Outcome: NotRun}, NewNew: Cell{Outcome: NotRun},
	}}
	if change.CodeFiles == 0 {
		statement.Result = NoCodeChange
		return statement, nil
	}
	examination := &examination{ctx: ctx, workspace: workspace, statement: &statement}
	if err := examination.run(change, detail); err != nil {
		return Statement{}, err
	}
	if err := examination.control(); err != nil {
		return Statement{}, err
	}
	if ctx.Err() == nil {
		return decide(change, statement), nil
	}
	statement.Reason = BudgetReached
	answer := decide(change, statement)
	if answer.Result == Supported && !examination.settled {
		// What was not asked yet can be silent.
		answer.Result = Inconclusive
	}
	if answer.Result == Inconclusive && answer.Reason != ReasonUnstable {
		// Whatever the last run looks like, the budget ended it.
		answer.Reason = BudgetReached
	}
	return answer, nil
}

type examination struct {
	ctx       context.Context
	workspace Workspace
	statement *Statement
	// red is true while no green run followed the last red one.
	red bool
	// narrow is true if the tests that notice the change as a whole can answer in
	// a shorter run, and narrowWhole if that run needs no confirmation.
	narrow, narrowWhole bool
	// settled is true once nothing that decides is open.
	settled bool
	// noBuild is that of the last run.
	noBuild bool
	// labels are those of the last run.
	labels []TestLabel
}

// control runs the unchanged state again if the last run was red. A failing
// run can leave something behind that makes every later one fail; then none of
// them says anything about the change.
func (e *examination) control() error {
	if !e.red || e.statement.Cells.NewNew.Outcome != Green || e.ctx.Err() != nil {
		return nil
	}
	run, err := e.workspace.Test(e.ctx, Arrangement{})
	if err != nil {
		return err
	}
	e.statement.Cells.NewNew.Runs++
	e.statement.Cells.NewNew.Millis += run.Duration.Milliseconds()
	if e.ctx.Err() == nil && run.Outcome != Green {
		e.statement.Cells.NewNew.Outcome = Unstable
	}
	return nil
}

func (e *examination) run(change Change, detail bool) error {
	cells := &e.statement.Cells
	if err := e.repeated(&cells.NewNew, Arrangement{}); err != nil || cells.NewNew.Outcome != Green {
		return err
	}
	if !change.Mixed {
		if change.BuildChanged {
			cells.MixedBuild = &Cell{Outcome: NotRun}
			if err := e.combination(cells.MixedBuild, Arrangement{Code: Old}); err != nil {
				return err
			}
		}
		if err := e.combination(&cells.OldNew, Arrangement{Code: Old, Build: Old}); err != nil {
			return err
		}
	}
	whole, buildOnly := cells.Comparison()
	if whole == Green && !change.NoCodeLines && change.PresentCodeFiles > 0 && e.ctx.Err() == nil {
		run, err := e.workspace.Test(e.ctx, Arrangement{Unreadable: AllCode, First: true})
		if err != nil {
			return err
		}
		switch run.Outcome {
		case Green:
			e.statement.Canary = CanaryNotLoaded
		case Red, NoTests:
			e.statement.Canary = CanaryLoaded
		}
	}
	if err := e.previousTests(change); err != nil {
		return err
	}
	if !change.NoCodeLines && (whole == NoBuild || whole == Red && (cells.MixedBuild == nil || cells.OldNew.Outcome == NoBuild)) && e.ctx.Err() == nil {
		if err := e.oldBehavior(whole == NoBuild); err != nil {
			return err
		}
	}
	split := change.Mixed || buildOnly || whole == NoBuild && !e.statement.OldBehavior.decides()
	// Tests that notice the change as a whole can still miss a part of it. The
	// parts are checked whether or not anybody asks for them, so the depth of the
	// question never changes the answer.
	noticed := whole == Red
	if behavior := e.statement.OldBehavior; behavior.decides() {
		noticed = behavior.NewTests.Outcome == Red
	}
	noticed = noticed && !change.NoCodeLines
	if e.ctx.Err() != nil {
		return nil
	}
	if !detail && !split && !noticed {
		e.settled = true
		return nil
	}
	parts, err := e.workspace.Detail(e.ctx)
	if err != nil {
		return err
	}
	if len(parts.Parts) == 0 && !split && !detail {
		e.settled = true
		return nil
	}
	e.statement.Detail = parts
	if len(parts.Parts) == 1 && parts.Parts[0].Lines == parts.CodeLines && whole == Red && noticed && !split && cells.MixedBuild == nil {
		// The only part is the whole change, and that run is done.
		parts.Parts[0].State, parts.CheckedLines = Noticed, parts.CodeLines
		if !parts.Parts[0].NeedsSwitches() {
			e.settled = true
			return nil
		}
		return e.settle(parts, noticed, detail)
	}
	if whole == Red && len(parts.Parts) > 1 {
		if err := e.narrowTests(cells.OldNew.Failures); err != nil {
			return err
		}
	} else if behavior := e.statement.OldBehavior; behavior.decides() && len(parts.Parts) > 1 {
		if err := e.narrowTests(behavior.NewTests.Failures); err != nil {
			return err
		}
	}
	err = e.examineParts(parts, noticed && !split, detail)
	if err != nil {
		return err
	}
	return e.settle(parts, noticed && !split, detail)
}

// settle asks about added functions and sums up.
func (e *examination) settle(parts *Detail, limited, detail bool) error {
	err := e.examineSwitches(parts, detail)
	if err == nil {
		err = e.examineApart(parts, limited, detail)
	}
	e.settled = parts.Settled && !slices.ContainsFunc(parts.Parts, func(part Part) bool { return !part.Beyond && part.State == NotTried })
	parts.CheckedLines = parts.lines(Noticed, PartUnnoticed, PartNotLoaded)
	return err
}

// narrowTests lets the parts ask first the tests that notice the whole change.
// They count only if they pass that way on the complete new state.
func (e *examination) narrowTests(failures []string) error {
	if len(failures) == 0 || e.ctx.Err() != nil {
		return nil
	}
	limited, whole := e.workspace.Narrow(failures)
	if !limited {
		return nil
	}
	e.narrowWhole = whole
	run, err := e.workspace.Test(e.ctx, Arrangement{Narrow: true})
	e.narrow = err == nil && run.Outcome == Green
	return err
}

// previousTests asks whether the old expectations hold on the new code. Test
// files that no longer build together are tried one by one.
func (e *examination) previousTests(change Change) error {
	if len(change.EditedTests) == 0 {
		return nil
	}
	cells := &e.statement.Cells
	if err := e.combination(&cells.NewOld, Arrangement{Tests: Old}); err != nil {
		return err
	}
	if cells.NewOld.Outcome == NoBuild {
		if err := e.previousTestsOneByOne(change.EditedTests); err != nil {
			return err
		}
	}
	if cells.NewOld.Outcome != Red {
		return nil
	}
	return e.combination(&cells.OldOld, Arrangement{Code: Old, Tests: Old, Build: Old})
}

func (e *examination) previousTestsOneByOne(tests []string) error {
	cell := &e.statement.Cells.NewOld
	if len(tests) == 1 {
		e.statement.OldTestsNotBuilding = tests
		return nil
	}
	for _, path := range tests {
		if e.ctx.Err() != nil {
			return nil
		}
		one := Cell{Outcome: NotRun}
		if err := e.combination(&one, Arrangement{OldTest: path}); err != nil {
			return err
		}
		cell.Runs += one.Runs
		cell.Millis += one.Millis
		switch one.Outcome {
		case NoBuild:
			e.statement.OldTestsNotBuilding = append(e.statement.OldTestsNotBuilding, path)
		case Red:
			cell.Outcome = Red
			cell.Failures, cell.FirstDiagnostic = one.Failures, one.FirstDiagnostic
			return nil
		}
	}
	return nil
}

// combination runs one combination and tells a failed build from failed tests.
func (e *examination) combination(cell *Cell, arrangement Arrangement) error {
	before := e.red
	if err := e.once(cell, arrangement); err != nil || cell.Outcome != Red || e.ctx.Err() != nil {
		return err
	}
	built, known, err := e.workspace.Builds(e.ctx, arrangement)
	switch {
	case err != nil:
		return err
	case e.ctx.Err() != nil:
		cell.Outcome = Timeout
		return nil
	case known && !built:
		// No test ran, so this red decides nothing.
		cell.Outcome, e.red = NoBuild, before
		return nil
	}
	e.statement.Unclassified = e.statement.Unclassified || !known
	return e.again(cell, arrangement)
}

// repeated runs one arrangement, and once more if it is red.
func (e *examination) repeated(cell *Cell, arrangement Arrangement) error {
	if err := e.once(cell, arrangement); err != nil || cell.Outcome != Red || e.ctx.Err() != nil {
		return err
	}
	return e.again(cell, arrangement)
}

func (e *examination) once(cell *Cell, arrangement Arrangement) error {
	if e.ctx.Err() != nil {
		return nil
	}
	before := e.red
	outcome, err := e.test(cell, arrangement)
	if err != nil {
		return err
	}
	if cell.Outcome = outcome; outcome == Red && e.noBuild && arrangement != (Arrangement{}) {
		cell.Outcome, e.red = NoBuild, before
	}
	return nil
}

func (e *examination) again(cell *Cell, arrangement Arrangement) error {
	// The first run named the failing tests, this one only confirms it.
	failures, diagnostic := cell.Failures, cell.FirstDiagnostic
	arrangement.First = !arrangement.Labels
	second, err := e.test(cell, arrangement)
	if err != nil {
		return err
	}
	if arrangement.First && len(failures) > 0 {
		cell.Failures, cell.FirstDiagnostic = failures, diagnostic
	}
	switch second {
	case Red:
	case Timeout:
		cell.Outcome = Timeout
	default:
		cell.Outcome = Unstable
	}
	return nil
}

func (e *examination) test(cell *Cell, arrangement Arrangement) (Outcome, error) {
	run, err := e.workspace.Test(e.ctx, arrangement)
	if err != nil {
		return "", err
	}
	cell.Runs++
	cell.Millis += run.Duration.Milliseconds()
	e.labels, e.noBuild = run.Tests, run.NoBuild
	if run.Outcome == Red {
		cell.Failures, cell.FirstDiagnostic = run.Failures, run.FirstDiagnostic
	}
	e.red = run.Outcome == Red || e.red && run.Outcome != Green
	return run.Outcome, nil
}
