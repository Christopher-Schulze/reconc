package testresult

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
)

type goEvent struct{ Action, Package, Test, Output, OutputType string }
type goCase struct {
	state                          State
	active, parent, marked, broken bool
	message                        strings.Builder
}
type goPackage struct {
	tests         map[string]*goCase
	trace         strings.Builder
	ended, failed bool
}

// Go consumes go test -json. A package failure cannot stand in for a test.
func Go(output string, truncated bool) Report {
	r := Report{Cases: make(map[string]Case)}
	packages := map[string]*goPackage{}
	for line := range strings.Lines(output) {
		var e goEvent
		if json.Unmarshal([]byte(line), &e) != nil || e.Package == "" {
			if strings.TrimSpace(line) != "" {
				r.gap("unrecognized Go event")
			}
			continue
		}
		pkg := packages[e.Package]
		if pkg == nil {
			pkg = &goPackage{tests: make(map[string]*goCase)}
			packages[e.Package] = pkg
		}
		if e.Action == "output" {
			if pkg.trace.Len() != 0 || strings.HasPrefix(e.Output, "panic: ") || strings.HasPrefix(e.Output, "fatal error: ") {
				pkg.trace.WriteString(e.Output)
			}
		}
		if e.Test == "" {
			switch e.Action {
			case "pass", "fail", "skip":
				pkg.ended = true
				pkg.failed = e.Action == "fail"
			}
			continue
		}
		test := pkg.tests[e.Test]
		if test == nil {
			test = &goCase{state: Unknown}
			pkg.tests[e.Test] = test
			if parent, _, ok := strings.Cut(e.Test, "/"); ok {
				if p := pkg.tests[parent]; p != nil {
					p.parent = true
				}
				if p := pkg.tests[e.Test[:strings.LastIndexByte(e.Test, '/')]]; p != nil {
					p.parent = true
				}
			}
		}
		switch e.Action {
		case "run", "cont":
			test.active = true
		case "pause":
			test.active = false
		case "pass", "skip", "fail":
			test.active = false
			switch e.Action {
			case "pass":
				test.state = Passed
			case "skip":
				test.state = Skipped
			case "fail":
				test.state = Failed
			}
		case "output":
			switch e.OutputType {
			case "error":
				test.marked = true
				test.message.WriteString(e.Output)
			case "error-continue":
				if !test.marked {
					test.broken = true
				}
				test.message.WriteString(e.Output)
			default:
				test.marked = false
			}
		}
	}
	if truncated {
		r.gap("truncated test output")
	}
	for _, name := range slices.Sorted(maps.Keys(packages)) {
		pkg := packages[name]
		if !pkg.ended {
			r.gap(name + ": incomplete Go event stream")
		}
		if pkg.failed && pkg.trace.Len() > 0 && !truncated {
			pkg.crash(name, &r)
		}
		failed := false
		for _, id := range slices.Sorted(maps.Keys(pkg.tests)) {
			test := pkg.tests[id]
			if test.parent && test.message.Len() == 0 && test.state != Crashed && test.state != TimedOut {
				continue
			}
			key := name + "::" + id
			c := Case{ID: key, State: test.state}
			if !test.broken && !truncated {
				c.Diagnostic = test.message.String()
			}
			r.Cases[key] = c
			failed = failed || c.State == Failed || c.State == Crashed
			if c.State == Unknown {
				r.gap(key + ": interrupted")
			}
		}
		if pkg.failed && !failed {
			r.gap(name + ": process failed without an identified test failure")
		}
	}
	if len(r.Cases) == 0 {
		r.gap("no Go test identified")
	}
	return r
}

var runningTest = regexp.MustCompile(`(?m)^\s+(Test\S*) \([^)]+\)$`)
var stackTest = regexp.MustCompile(`(?m)^(?:created by )?[^\s]+?\.(Test[[:alnum:]_]+)((?:\.func\d+|\.\d+)*)(?:\(| in goroutine )`)

func (pkg *goPackage) crash(name string, r *Report) {
	trace := pkg.trace.String()
	header, _, _ := strings.Cut(trace, "\n")
	if strings.HasPrefix(header, "panic: test timed out") {
		r.gap(name + ": package timed out")
		listed := runningTest.FindAllStringSubmatch(trace, -1)
		if len(listed) == 1 {
			if test := pkg.tests[listed[0][1]]; test != nil {
				test.state = TimedOut
			}
		}
		return
	}
	panicText, goroutines, found := strings.Cut(trace, "\n\ngoroutine ")
	_, stack, ok := strings.Cut(goroutines, "[running]:\n")
	stack, _, _ = strings.Cut(stack, "\n\ngoroutine ")
	frame := stackTest.FindStringSubmatchIndex(stack)
	if !found || !ok || frame == nil {
		r.gap(name + ": crash without an attributable stack")
		return
	}
	owner := stack[frame[2]:frame[3]]
	nested := frame[4] != frame[5]
	if nested && strings.Contains(stack, "testing.tRunner(") {
		var candidates []string
		for id, test := range pkg.tests {
			if !strings.HasPrefix(id, owner+"/") || test.parent {
				continue
			}
			if test.state == Failed && test.message.Len() == 0 || test.active && strings.HasPrefix(header, "fatal error: stack overflow") {
				candidates = append(candidates, id)
			}
		}
		if len(candidates) != 1 {
			r.gap(name + ": ambiguous subtest crash")
			return
		}
		owner = candidates[0]
	}
	test := pkg.tests[owner]
	if test == nil {
		r.gap(name + ": unknown crashing test")
		return
	}
	test.state = Crashed
	test.message.Reset()
	// A helper can be the first project frame even though only its
	// caller establishes ownership. Retain the actual panic site.
	site := frame[0]
	if prefix, _, ok := strings.Cut(stack[site:], "."+owner); ok {
		prefix = strings.TrimPrefix(prefix, "created by ")
		if at := strings.Index("\n"+stack, "\n"+prefix+"."); at >= 0 {
			site = at
		}
	}
	_, file, ok := strings.Cut(stack[site:], "\n")
	if ok && strings.HasPrefix(file, "\t") {
		location, _, _ := strings.Cut(file, "\n")
		location, _, _ = strings.Cut(location, " +0x")
		test.message.WriteString(panicText + "\n" + location)
	}
}
