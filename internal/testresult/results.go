// Package testresult distinguishes runner evidence from process exit status.
package testresult

import (
	"slices"
	"strings"
	"unicode"
)

type State string

const (
	Passed   State = "passed"
	Failed   State = "failed"
	Skipped  State = "skipped"
	Crashed  State = "crashed"
	TimedOut State = "timed_out"
	NotRun   State = "not_run"
	Unknown  State = "unknown"
)

type Case struct {
	ID         string
	State      State
	Diagnostic string
}

// Report keeps all cases. A gap prevents a complete comparison.
type Report struct {
	Cases map[string]Case
	Gaps  []string
}

func (r *Report) gap(reason string) {
	if !slices.Contains(r.Gaps, reason) {
		r.Gaps = append(r.Gaps, reason)
	}
}

func (r Report) Failures() []string {
	var names []string
	for id, c := range r.Cases {
		if c.State == Failed || c.State == Crashed {
			names = append(names, id)
		}
	}
	slices.Sort(names)
	return names
}

type Match string

const (
	Same       Match = "same"
	Different  Match = "different"
	CannotTell Match = "cannot_tell"
)

// Compare takes two baseline cases followed by two current cases. A
// changing value is evidence of uncertainty, never permission to erase it.
func Compare(runs [4]Case) Match {
	for _, c := range runs {
		if c.ID == "" || c.ID != runs[0].ID || c.State != Failed && c.State != Crashed || strings.TrimSpace(c.Diagnostic) == "" {
			return CannotTell
		}
	}
	if runs[0] != runs[1] || runs[2] != runs[3] {
		return CannotTell
	}
	if runs[0] != runs[2] {
		return Different
	}
	return Same
}

// Display is for one-line messages only. Matching always uses the full text.
func Display(s string) string {
	var out strings.Builder
	for _, c := range s {
		if c == '\n' || c == '\r' {
			break
		}
		if out.Len() >= 240 {
			out.WriteString("...")
			break
		}
		if unicode.IsPrint(c) {
			out.WriteRune(c)
		}
	}
	return strings.TrimSpace(out.String())
}
