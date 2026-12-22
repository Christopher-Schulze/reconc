package challenge

import (
	"context"
	"time"
)

// Run is one execution of the test command.
type Run struct {
	Outcome  Outcome
	Duration time.Duration
}

// Workspace is the private copy a challenge works in.
type Workspace interface {
	// Test puts the two halves of the change in place and runs the command.
	// Its outcome is Green, Red, NoTests or Timeout.
	Test(ctx context.Context, code, tests Side) (Run, error)
	// Builds reports whether the combination compiles. known is false when no
	// build check exists or the check fails on the unchanged new state.
	Builds(ctx context.Context, code, tests Side) (built, known bool, err error)
	// TestWithoutContent replaces every changed code file with text that no
	// language accepts and runs the command with the new tests.
	TestWithoutContent(ctx context.Context) (Run, error)
}

// Examine runs the procedure: each combination only if an earlier answer needs
// it, and every red that decides something twice.
func Examine(ctx context.Context, change Change, workspace Workspace) (Statement, error) {
	statement := Statement{Canary: CanaryNotRun, Cells: Cells{
		OldOld: Cell{Outcome: NotRun}, OldNew: Cell{Outcome: NotRun}, NewOld: Cell{Outcome: NotRun}, NewNew: Cell{Outcome: NotRun},
	}}
	if change.CodeFiles == 0 {
		statement.Result = NoCodeChange
		return statement, nil
	}
	examination := &examination{ctx: ctx, workspace: workspace, statement: &statement}
	if err := examination.run(change); err != nil {
		return Statement{}, err
	}
	if ctx.Err() != nil {
		statement.Reason = BudgetReached
	}
	return decide(change, statement), nil
}

type examination struct {
	ctx       context.Context
	workspace Workspace
	statement *Statement
}

func (e *examination) run(change Change) error {
	cells := &e.statement.Cells
	if err := e.cell(&cells.NewNew, New, New); err != nil || cells.NewNew.Outcome != Green || change.Mixed {
		return err
	}
	if err := e.cell(&cells.OldNew, Old, New); err != nil {
		return err
	}
	if cells.OldNew.Outcome == Green && change.PresentCodeFiles > 0 && e.ctx.Err() == nil {
		run, err := e.workspace.TestWithoutContent(e.ctx)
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
	if !change.TestsEdited {
		return nil
	}
	if err := e.cell(&cells.NewOld, New, Old); err != nil || cells.NewOld.Outcome != Red {
		return err
	}
	return e.cell(&cells.OldOld, Old, Old)
}

func (e *examination) cell(cell *Cell, code, tests Side) error {
	if e.ctx.Err() != nil {
		return nil
	}
	first, err := e.test(cell, code, tests)
	if err != nil {
		return err
	}
	cell.Outcome = first
	if first != Red || e.ctx.Err() != nil {
		return nil
	}
	if code != New || tests != New {
		built, known, err := e.workspace.Builds(e.ctx, code, tests)
		if err != nil {
			return err
		}
		if e.ctx.Err() != nil {
			cell.Outcome = Timeout
			return nil
		}
		if known && !built {
			cell.Outcome = NoBuild
			return nil
		}
		e.statement.Unclassified = e.statement.Unclassified || !known
	}
	second, err := e.test(cell, code, tests)
	if err != nil {
		return err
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

func (e *examination) test(cell *Cell, code, tests Side) (Outcome, error) {
	run, err := e.workspace.Test(e.ctx, code, tests)
	if err != nil {
		return "", err
	}
	cell.Runs++
	cell.Millis += run.Duration.Milliseconds()
	return run.Outcome, nil
}
