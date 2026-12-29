package testresult

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// Pytest reads the private plugin log. Only a failed call with a completed
// setup and teardown identifies a failing test.
func Pytest(data string, exit int) Report {
	r := Report{Cases: make(map[string]Case)}
	phase := make(map[string]string)
	ended := false
	for line := range strings.Lines(data) {
		var e struct {
			Phase, ID, Outcome, Diagnostic, Path string
			Arguments, Output                    string
			IDs                                  []string
			Status                               *int
		}
		if ended || json.Unmarshal([]byte(line), &e) != nil {
			r.gap("invalid pytest record")
			continue
		}
		switch e.Phase {
		case "collect":
			for _, id := range e.IDs {
				if _, seen := r.Cases[id]; id == "" || seen {
					r.gap("duplicate or empty pytest identity")
					phase[id] = "broken"
					continue
				}
				r.Cases[id] = Case{ID: id, State: NotRun}
			}
		case "outside":
			r.gap(e.Path + ": loaded from the original checkout, not from the private copy")
		case "end":
			ended = e.Status != nil && *e.Status == exit
		case "setup", "call", "teardown":
			c, ok := r.Cases[e.ID]
			previous := phase[e.ID]
			valid := ok && ((e.Phase == "setup" && previous == "") || (e.Phase == "call" && previous == "setup") || (e.Phase == "teardown" && (previous == "call" || previous == "setup")))
			if !valid || e.Outcome != "passed" && e.Outcome != "failed" && e.Outcome != "skipped" {
				r.gap(e.ID + ": unexpected pytest phase")
				phase[e.ID] = "broken"
				continue
			}
			phase[e.ID] = e.Phase
			switch {
			case e.Phase == "setup":
				c.State = Unknown
				if e.Outcome == "skipped" {
					c.State = Skipped
				}
				if e.Outcome == "failed" {
					r.gap(e.ID + ": setup failed")
				}
			case e.Phase == "call":
				c.State = State(e.Outcome)
				if c.State == Failed {
					c.Diagnostic, c.Log, c.Around = e.Diagnostic, e.Arguments, e.Output
				}
			case e.Outcome != "passed":
				c.State = Unknown
				c.Diagnostic = ""
				r.gap(e.ID + ": teardown did not pass")
			}
			r.Cases[e.ID] = c
		default:
			r.gap("pytest collection or reporting failure")
		}
	}
	if !ended {
		r.gap("incomplete pytest report")
	} else if len(r.Cases) == 0 {
		r.gap(NoTests)
	}
	for _, id := range slices.Sorted(maps.Keys(r.Cases)) {
		c := r.Cases[id]
		if phase[id] != "" && phase[id] != "teardown" {
			c.State = Unknown
			c.Diagnostic = ""
			r.Cases[id] = c
		}
		if c.State == Unknown || c.State == NotRun {
			r.gap(id + ": no complete result")
		}
	}
	return r
}
