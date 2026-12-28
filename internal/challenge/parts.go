package challenge

import (
	"fmt"
	"slices"
)

// MaxParts bounds the parts of one challenge. Smaller ones beyond it only count
// as lines that were not checked.
const MaxParts = 1000

const (
	// MaxDecidingParts bounds the parts that are run to confirm a supported
	// change. It counts parts and not seconds, so a busy machine gives the
	// same answer.
	MaxDecidingParts = 6
	// maxDecidingAttempts also counts parts that do not build.
	maxDecidingAttempts = 12
	// MaxDecidingFunctions bounds the added functions that are switched off.
	MaxDecidingFunctions = 20
)

// PartKind is the size of one piece of the code change.
type PartKind string

const (
	// PartFile is a whole added, removed or binary file.
	PartFile PartKind = "file"
	// PartHunk is one run of changed lines.
	PartHunk PartKind = "hunk"
	// PartFunction is an added function that returns zero values at once.
	PartFunction PartKind = "function"
	// PartStatement is an added statement that is not executed.
	PartStatement PartKind = "statement"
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
	// Function encloses the first line, where its head is easy to see.
	Function string `json:"function,omitempty"`
	// Beyond marks a part behind the limit. It is shown but decides nothing.
	Beyond bool `json:"beyond,omitempty"`
	// Switch numbers the part in the switched build of this run.
	Switch int `json:"-"`
	// Dropped is a removed file of a dropped dependency.
	Dropped bool `json:"-"`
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

// Place adds the function to the location.
func (part Part) Place() string {
	if part.Function == "" {
		return part.Location()
	}
	return part.Location() + " in " + part.Function
}

// Limited reports whether parts that could still count were left out.
func (detail *Detail) Limited() bool {
	return detail != nil && slices.ContainsFunc(detail.Parts, func(part Part) bool { return part.Beyond })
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
		// With a dropped dependency its files go as well. Nothing uses them any
		// more, so no test can miss them.
		if !part.Beyond && (part.State == Noticed || !part.Dropped || whole != Red) {
			count[part.State]++
		}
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
// new code with the new tests. With limited, the parts behind the limit decide
// nothing, and only all asks for them.
func (e *examination) examineParts(detail *Detail, limited, all bool) error {
	loaded := map[string]bool{}
	tested := 0
	for index := range detail.Parts {
		part := &detail.Parts[index]
		if limited && (tested >= MaxDecidingParts || index >= maxDecidingAttempts) {
			part.Beyond = true
			if !all {
				continue
			}
		}
		if e.ctx.Err() != nil {
			// The rest of the loop only marks what lies behind the limit.
			continue
		}
		state, err := e.partState(part, loaded)
		if err != nil {
			return err
		}
		part.State = state
		if state != NotCheckable {
			tested++
		}
	}
	return nil
}

// examineSwitches asks about added functions, and on demand about every added
// statement, in one build for all of them.
func (e *examination) examineSwitches(detail *Detail, all bool) error {
	if e.ctx.Err() != nil || !slices.ContainsFunc(detail.Parts, func(part Part) bool { return part.State == NotCheckable }) {
		return nil
	}
	return e.workspace.Switches(e.ctx, detail, all)
}

// narrowState asks only the tests that notice the whole change. An empty state
// means that they pass without this part, so all tests have to answer.
func (e *examination) narrowState(part *Part) (PartState, error) {
	without := Arrangement{Without: part, First: true, Narrow: true}
	built, known, err := e.workspace.Builds(e.ctx, without)
	switch {
	case err != nil:
		return "", err
	case e.ctx.Err() != nil:
		return NotTried, nil
	case !known:
		return "", nil
	case !built:
		return NotCheckable, nil
	}
	before := e.red
	cell := Cell{Outcome: NotRun}
	if err := e.repeated(&cell, without); err != nil {
		return "", err
	}
	switch cell.Outcome {
	case NoBuild:
		return NotCheckable, nil
	case Unstable:
		return PartUnstable, nil
	case Red:
		if cell.Runs > 1 {
			return Noticed, nil
		}
		return NotTried, nil
	}
	e.red = before
	return "", nil
}

func (e *examination) partState(part *Part, loaded map[string]bool) (PartState, error) {
	removed := part.Kind == PartFile && part.End < part.Start
	without := Arrangement{Without: part, First: true}
	if e.narrow {
		state, err := e.narrowState(part)
		if state != "" || err != nil {
			return state, err
		}
	}
	cell := Cell{Outcome: NotRun}
	testFirst := e.workspace.TestsTellBuild(without)
	if testFirst {
		if err := e.once(&cell, without); err != nil {
			return "", err
		}
	}
	known := true
	if !testFirst || cell.Outcome == Red {
		built, asked, err := e.workspace.Builds(e.ctx, without)
		switch {
		case err != nil:
			return "", err
		case e.ctx.Err() != nil:
			return NotTried, nil
		case asked && !built:
			return NotCheckable, nil
		}
		known = asked
		if testFirst {
			err = e.again(&cell, without)
		} else {
			err = e.repeated(&cell, without)
		}
		if err != nil {
			return "", err
		}
	}
	switch {
	case cell.Outcome == NoBuild:
		return NotCheckable, nil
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
		run, err := e.workspace.Test(e.ctx, Arrangement{Unreadable: part.Path, First: true})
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
