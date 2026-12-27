package challenge

import (
	"fmt"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/testresult"
)

// FailingCells returns the decisions that were based on named failures.
func (r Receipt) FailingCells() []Cell {
	cells := []Cell{r.Cells.NewOld, r.Cells.OldNew, r.Cells.OldOld, r.Cells.NewNew}
	if r.Cells.MixedBuild != nil {
		cells = append(cells, *r.Cells.MixedBuild)
	}
	if r.OldBehavior != nil {
		cells = append(cells, r.OldBehavior.NewTests, r.OldBehavior.OldTests)
	}
	return slices.DeleteFunc(cells, func(c Cell) bool { return c.Outcome != Red || len(c.Failures) == 0 })
}

func (r Receipt) FailureSummary() string {
	var names []string
	for _, c := range r.FailingCells() {
		names = append(names, c.Failures...)
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	names = slices.Compact(names)
	shown := names[:min(3, len(names))]
	for i, id := range shown {
		shown[i] = testresult.Display(id)
	}
	text := ". Failing: " + strings.Join(shown, ", ")
	if len(names) > 3 {
		text += fmt.Sprintf(" and %d more", len(names)-3)
	}
	return text
}
