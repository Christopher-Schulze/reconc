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
	// PartFunction is an added function that does nothing and returns zero values.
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
	// NotCheckable: the code does not build without the part, or a program runs it
	// that no switch reaches.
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
	// With lists more lines of the same part. What stands between was changed as
	// well and is a part of its own.
	With *[]Lines `json:"with,omitempty"`
	// Beyond marks a part behind the limit. It is shown but decides nothing.
	Beyond bool `json:"beyond,omitempty"`
	// Switch numbers the part in the switched build of this run.
	Switch int `json:"-"`
	// Several marks added Go code with more than one function. Tests that miss it
	// as a whole say nothing about each of them.
	Several bool `json:"-"`
	// Dropped is a removed file of a dropped dependency.
	Dropped bool `json:"-"`
}

// Lines are lines of the new and the old file, counted as in Part.
type Lines struct {
	Start    int `json:"start"`
	End      int `json:"end"`
	OldStart int `json:"old_start"`
	OldEnd   int `json:"old_end"`
}

// Ranges lists all lines of the part from top to bottom.
func (part Part) Ranges() []Lines {
	ranges := []Lines{{Start: part.Start, End: part.End, OldStart: part.OldStart, OldEnd: part.OldEnd}}
	if part.With != nil {
		ranges = append(ranges, *part.With...)
	}
	return ranges
}

// Location names the part for a reader.
func (part Part) Location() string {
	text := part.first()
	for _, more := range part.Ranges()[1:] {
		switch {
		case more.End <= more.Start:
			text += fmt.Sprintf(", %d", max(1, min(more.Start, more.End+1)))
		default:
			text += fmt.Sprintf(", %d-%d", more.Start, more.End)
		}
	}
	return text
}

func (part Part) first() string {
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

// NeedsSwitches reports whether taking the part back says too little.
func (part Part) NeedsSwitches() bool {
	return part.State == NotCheckable || part.State == Noticed && part.Several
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
	// Spoiled is true if the tests fail on the complete change once a switched
	// run has failed.
	Spoiled bool `json:"-"`
	// Settled is true once every added function that decides was asked.
	Settled bool `json:"-"`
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
	if !slices.ContainsFunc(detail.Parts, Part.NeedsSwitches) {
		detail.Settled = true
		return nil
	}
	if e.ctx.Err() != nil {
		return nil
	}
	err := e.workspace.Switches(e.ctx, detail, all)
	detail.Settled = detail.Settled || e.ctx.Err() == nil
	if detail.Spoiled {
		// The same as for any other failing run: nothing after it counts.
		e.statement.Cells.NewNew.Outcome = Unstable
	}
	return err
}

// examineApart takes back alone the added functions that no switch asked about.
func (e *examination) examineApart(detail *Detail, all bool) error {
	if detail.Spoiled || e.ctx.Err() != nil {
		return nil
	}
	pieces, err := e.workspace.Apart(detail)
	if err != nil {
		return err
	}
	deciding, shown := &Detail{}, &Detail{}
	for _, piece := range pieces {
		if piece.Beyond {
			shown.Parts = append(shown.Parts, piece)
		} else {
			deciding.Parts = append(deciding.Parts, piece)
		}
	}
	err = e.examineParts(deciding, true, all)
	if err == nil && all {
		err = e.examineParts(shown, false, all)
	}
	detail.Parts = slices.DeleteFunc(detail.Parts, func(part Part) bool { return part.State == NotCheckable && part.Lines == 0 })
	detail.Parts = slices.Concat(detail.Parts, deciding.Parts, shown.Parts)
	return err
}

// narrowState first asks the tests that notice the whole change. An empty state
// means that all tests have to answer.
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
	if err := e.once(&cell, without); err != nil {
		return "", err
	}
	if cell.Outcome == NoBuild {
		return NotCheckable, nil
	}
	if cell.Outcome != Red {
		e.red = before
		return "", nil
	}
	// The second run confirms the first. Tests that lost what ran before them
	// can fail for that reason alone, so there all tests have to confirm it.
	confirming := without
	confirming.Narrow = e.narrowWhole
	second, err := e.test(&cell, confirming)
	switch {
	case err != nil:
		return "", err
	case second == Red:
		return Noticed, nil
	case second == Timeout || e.ctx.Err() != nil:
		return NotTried, nil
	case e.narrowWhole:
		return PartUnstable, nil
	}
	// All tests decide.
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
