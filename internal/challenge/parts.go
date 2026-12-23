package challenge

import (
	"fmt"
	"slices"
)

// MaxParts bounds the parts of one challenge. Smaller ones beyond it only count
// as lines that were not checked.
const MaxParts = 1000

// PartKind is the size of one piece of the code change.
type PartKind string

const (
	// PartFile is a whole added, removed or binary file.
	PartFile PartKind = "file"
	// PartHunk is one run of changed lines.
	PartHunk PartKind = "hunk"
)

// PartState is what taking one part back showed.
type PartState string

const (
	// Noticed: without the part the tests fail, twice.
	Noticed PartState = "noticed"
	// PartUnnoticed: the tests pass without the part.
	PartUnnoticed PartState = "unnoticed"
	// PartNotLoaded: unnoticed, and the test command never loads the file.
	PartNotLoaded PartState = "not_loaded"
	// NotCheckable: the code does not build without the part.
	NotCheckable PartState = "not_checkable"
	PartUnstable PartState = "unstable"
	// NotTried: the budget ended first or the run did not end in time.
	NotTried PartState = "not_tried"
)

// Part is one piece of the code change that can be taken back alone.
type Part struct {
	Path string   `json:"path"`
	Kind PartKind `json:"kind"`
	// Start and End are lines of the new file. End is Start-1 where the part
	// only removes lines, which then followed line End.
	Start int `json:"start"`
	End   int `json:"end"`
	// OldStart and OldEnd are the lines of the old file in the same way.
	OldStart int       `json:"old_start"`
	OldEnd   int       `json:"old_end"`
	Lines    int       `json:"lines"`
	State    PartState `json:"state"`
}

// Location names the part for a reader.
func (part Part) Location() string {
	switch {
	case part.End < part.Start && part.Kind == PartFile:
		return part.Path + " (removed)"
	case part.End < part.Start:
		return fmt.Sprintf("%s:%d (removed lines)", part.Path, max(1, part.Start-1))
	case part.Start == part.End:
		return fmt.Sprintf("%s:%d", part.Path, part.Start)
	}
	return fmt.Sprintf("%s:%d-%d", part.Path, part.Start, part.End)
}

// Detail is the answer per changed line.
type Detail struct {
	Parts []Part `json:"parts"`
	// CodeLines counts the changed lines without blank lines, comments and
	// changes of layout only.
	CodeLines int `json:"code_lines"`
	// CheckedLines counts the lines of parts that are noticed or not.
	CheckedLines int `json:"checked_lines"`
}

func (detail *Detail) lines(states ...PartState) int {
	total := 0
	for _, part := range detail.Parts {
		if slices.Contains(states, part.State) {
			total += part.Lines
		}
	}
	return total
}

// result applies the table for parts. whole is what taking back the complete
// change showed.
func (detail *Detail) result(whole Outcome) (Result, bool) {
	count := map[PartState]int{}
	for _, part := range detail.Parts {
		count[part.State]++
	}
	unnoticed := count[PartUnnoticed] + count[PartNotLoaded]
	switch {
	case count[Noticed]+unnoticed == 0:
		return "", false
	case unnoticed == 0:
		return Supported, true
	case count[Noticed] > 0 || whole == Red:
		return PartlyUnnoticed, true
	case count[PartUnnoticed] == 0:
		return NotLoaded, true
	}
	return Unnoticed, true
}

// examineParts takes back one part after the other. Every part starts from the
// new code with the new tests.
func (e *examination) examineParts(detail *Detail) error {
	loaded := map[string]bool{}
	for index := range detail.Parts {
		part := &detail.Parts[index]
		if e.ctx.Err() != nil {
			return nil
		}
		state, err := e.partState(part, loaded)
		if err != nil {
			return err
		}
		part.State = state
	}
	return nil
}

func (e *examination) partState(part *Part, loaded map[string]bool) (PartState, error) {
	removed := part.Kind == PartFile && part.End < part.Start
	if reads, asked := loaded[part.Path]; asked && !reads && !removed {
		return PartNotLoaded, nil
	}
	without := Arrangement{Without: part}
	built, known, err := e.workspace.Builds(e.ctx, without)
	switch {
	case err != nil:
		return "", err
	case e.ctx.Err() != nil:
		return NotTried, nil
	case known && !built:
		return NotCheckable, nil
	}
	cell := Cell{Outcome: NotRun}
	if err := e.repeated(&cell, without); err != nil {
		return "", err
	}
	switch {
	case cell.Outcome == Unstable:
		return PartUnstable, nil
	case cell.Outcome == Red && cell.Runs > 1:
		e.statement.Unclassified = e.statement.Unclassified || !known
		return Noticed, nil
	case cell.Outcome != Green:
		return NotTried, nil
	}
	if removed {
		// A removed file has no content that a command could load.
		return PartUnnoticed, nil
	}
	reads, asked := loaded[part.Path]
	if !asked {
		run, err := e.workspace.Test(e.ctx, Arrangement{Unreadable: part.Path})
		if err != nil {
			return "", err
		}
		reads = run.Outcome != Green
		if e.ctx.Err() == nil {
			loaded[part.Path] = reads
		}
	}
	if !reads {
		return PartNotLoaded, nil
	}
	return PartUnnoticed, nil
}
