package testresult

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
)

type goEvent struct{ Action, Package, Test, Output, OutputType, FailedBuild string }
type goCase struct {
	state                          State
	active, parent, marked, broken bool
	message                        strings.Builder
	// log is what the test prints beside its errors.
	log strings.Builder
	// earlier holds the results of this test from the same run, with -count.
	earlier []Case
}
type goPackage struct {
	tests         map[string]*goCase
	trace         strings.Builder
	ended, failed bool
	// unbuilt is true if the package or one that it needs did not compile.
	unbuilt bool
	// around is what the process prints outside of its tests.
	around strings.Builder
}

var vetFinding = lazyregexp.New(`^\s*"posn": "[^"]+:\d+:\d+",?\s*$`)

// Go consumes go test -json. A package failure cannot stand in for a test.
func Go(output string, truncated bool) Report {
	r := Report{Cases: make(map[string]Case), Parents: make(map[string]string)}
	packages := map[string]*goPackage{}
	unbuilt := false
	for line := range strings.Lines(output) {
		var e goEvent
		if json.Unmarshal([]byte(line), &e) != nil || e.Package == "" {
			// The command may also run a vet, a script or make. Only a
			// broken or foreign event of go test itself leaves a gap.
			if strings.Contains(line, `"Action":"build-fail"`) {
				unbuilt = true
			} else if vetFinding.MatchString(line) {
				// With -json go vet ends without an error.
				r.gap("go vet reports a problem")
			} else if strings.HasPrefix(line, `{"Time":`) || strings.HasPrefix(line, `{"Action":`) {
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
			collectTrace(&pkg.trace, e.Output)
		}
		if e.Test == "" {
			switch e.Action {
			case "output":
				if e.OutputType == "" {
					pkg.around.WriteString(e.Output)
				}
			case "pass", "fail", "skip":
				pkg.ended = true
				pkg.failed = e.Action == "fail"
				pkg.unbuilt = e.FailedBuild != ""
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
			if e.Action == "run" && test.state != Unknown {
				test.earlier = append(test.earlier, Case{State: test.state, Diagnostic: test.message.String()})
				test.state, test.marked = Unknown, false
				test.message.Reset()
				test.log.Reset()
			}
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
				if e.OutputType == "" {
					test.log.WriteString(e.Output)
				}
			}
		}
	}
	if truncated {
		r.gap("truncated test output")
	}
	named := false
	for _, name := range slices.Sorted(maps.Keys(packages)) {
		pkg := packages[name]
		if pkg.unbuilt {
			named = true
			r.gap(name + ": build failed")
			continue
		}
		if !pkg.ended {
			r.gap(name + ": incomplete Go event stream")
		}
		if pkg.failed && crashed(pkg.trace.String()) && !truncated {
			pkg.crash(name, &r)
		}
		failed := false
		for _, id := range slices.Sorted(maps.Keys(pkg.tests)) {
			test := pkg.tests[id]
			if slices.ContainsFunc(test.earlier, func(one Case) bool { return one.State != test.state || one.Diagnostic != test.message.String() }) {
				r.gap(name + "::" + id + ": ended in different ways in one run")
			}
			if test.parent && test.message.Len() == 0 && test.state != Crashed && test.state != TimedOut &&
				test.state != Passed && (test.state != Failed || pkg.failedBelow(id)) {
				if test.log.Len() > 0 {
					r.Parents[name+"::"+id] = test.log.String()
				}
				continue
			}
			if strings.Contains(test.message.String(), "race detected during execution of test") {
				// The message is always the same. The report beside it is not marked.
				test.broken = true
			}
			key := name + "::" + id
			c := Case{ID: key, State: test.state, Log: test.log.String()}
			if trace := pkg.trace.String(); !crashed(trace) {
				// The trace of a crash has addresses of this one process.
				c.Around = pkg.around.String()
			} else if header, _, _ := strings.Cut(trace, "\n"); header != "" {
				c.Log, _, _ = strings.Cut(c.Log, header)
			}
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
	if unbuilt && !named {
		r.gap("build failed")
	}
	if len(r.Cases) == 0 && !unbuilt {
		r.gap(NoTests)
	}
	return r
}

var runningTest = lazyregexp.New(`(?m)^\s+(Test\S*) \([^)]+\)$`)
var stackTest = lazyregexp.New(`(?m)^(?:created by )?[^\s()]+?\.(Test[[:alnum:]_]+)((?:\.func\d+|\.\d+)*)(?:\(| in goroutine )`)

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
		var candidates, reported []string
		for id, test := range pkg.tests {
			if !strings.HasPrefix(id, owner+"/") || test.parent {
				continue
			}
			if test.state == Failed && test.message.Len() == 0 || test.active && strings.HasPrefix(header, "fatal error: stack overflow") {
				candidates = append(candidates, id)
			} else if test.state == Failed {
				reported = append(reported, id)
			}
		}
		if len(candidates) == 0 {
			candidates = reported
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
	// A failure reported before the crash belongs to the same diagnostic.
	places := projectFrames(stack[:frame[0]])
	if len(places) == 0 {
		places = []string{location(stack, frame[0], owner)}
	}
	// The same helper can panic for another line of the test.
	if _, file, found := strings.Cut(stack[frame[0]:], "\n"); found && withoutOffset(file) != places[len(places)-1] {
		places = append(places, withoutOffset(file))
	}
	test.message.WriteString(withoutProgramCounter(panicText) + "\n" + strings.Join(places, "\n"))
}

// maxFrames bounds the frames of one diagnostic, as in an endless recursion.
const maxFrames = 32

// projectFrames lists the places of a stack outside of the standard library and of
// downloaded modules.
func projectFrames(stack string) []string {
	var places []string
	lines := strings.Split(stack, "\n")
	for i := 0; len(places) < maxFrames && i+1 < len(lines); i += 2 {
		name, file := strings.TrimPrefix(lines[i], "created by "), lines[i+1]
		if !strings.HasPrefix(file, "\t") {
			break
		}
		call := name[strings.LastIndexByte(name[:max(0, strings.IndexByte(name+"(", '('))], '/')+1:]
		pkg := strings.TrimSuffix(name, call) + call[:max(0, strings.IndexByte(call+".", '.'))]
		if strings.HasPrefix(name, "panic(") || strings.Contains(file, "/src/"+pkg+"/") && !strings.Contains(strings.Split(pkg, "/")[0], ".") ||
			strings.Contains(file, "@v") || strings.Contains(file, "/vendor/") {
			continue
		}
		places = append(places, withoutOffset(file))
	}
	return places
}

// location is the frame from which the test calls into the project.
func location(stack string, fallback int, owner string) string {
	if places := projectFrames(stack); len(places) > 0 {
		return places[0]
	}
	site := fallback
	if prefix, _, ok := strings.Cut(stack[site:], "."+owner); ok {
		prefix = strings.TrimPrefix(prefix, "created by ")
		if at := strings.Index("\n"+stack, "\n"+prefix+"."); at >= 0 {
			site = at
		}
	}
	_, file, _ := strings.Cut(stack[site:], "\n")
	return withoutOffset(file)
}

func withoutOffset(file string) string {
	line, _, _ := strings.Cut(file, "\n")
	line, _, _ = strings.Cut(line, " +0x")
	return line
}

// The Go runtime writes the program counter into its own signal line. It
// names a place in this one binary, and the frame names the same place.
var signalLine = lazyregexp.New(`(?m)^(\[signal .*) pc=0x[0-9a-f]+\]$`)

func withoutProgramCounter(text string) string {
	return signalLine.ReplaceAllString(text, "$1]")
}

// collectTrace keeps everything from the last line that starts a crash. An
// earlier such line was printed by a test that went on.
func collectTrace(trace *strings.Builder, line string) {
	if strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: ") {
		trace.Reset()
		trace.WriteString(line)
	} else if trace.Len() != 0 {
		trace.WriteString(line)
	}
}

// crashed tells a crash of the process from a printed line that looks like one.
func crashed(trace string) bool {
	return trace != "" && !strings.Contains(trace, "\nexit status 1\n") &&
		(strings.Contains(trace, "\ngoroutine ") || strings.HasPrefix(trace, "panic: test timed out"))
}

func (pkg *goPackage) failedBelow(id string) bool {
	for name, test := range pkg.tests {
		if strings.HasPrefix(name, id+"/") && (test.state == Failed || test.state == Crashed || test.state == TimedOut) {
			return true
		}
	}
	return false
}
