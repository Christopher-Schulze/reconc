package testresult

import (
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
)

var packageResult = lazyregexp.New(`^(ok|FAIL)\s+(\S+)\s+`)
var verboseTest = lazyregexp.New(`^\s*--- (PASS|FAIL|SKIP): (\S+) \(`)

// A test that ends its output without a newline shares the line with its result.
var gluedTest = lazyregexp.New(`--- (PASS|FAIL|SKIP): (\S+) \(\d+\.\d+s\)\n$`)

// GoText is the unmarked selection control. Only independently marked
// replays can later establish equality of diagnostic text.
func GoText(output string) Report {
	report := Report{Cases: map[string]Case{}}
	pending := map[string]State{}
	parents := map[string]bool{}
	active := map[string]bool{}
	var trace strings.Builder
	ran := false
	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, "=== RUN ") || strings.HasPrefix(line, "=== CONT ") || strings.HasPrefix(line, "=== PAUSE ") {
			if fields := strings.Fields(line); len(fields) == 3 {
				active[fields[2]] = fields[1] != "PAUSE"
			}
		}
		result := verboseTest.FindStringSubmatch(line)
		if result == nil {
			if glued := gluedTest.FindStringSubmatch(line); glued != nil && active[glued[2]] {
				result = glued
			}
		}
		if match := result; match != nil {
			id := match[2]
			delete(active, id)
			if _, duplicate := pending[id]; duplicate {
				report.gap("duplicate Go test result")
			}
			switch match[1] {
			case "PASS":
				pending[id] = Passed
			case "FAIL":
				pending[id] = Failed
			case "SKIP":
				pending[id] = Skipped
			}
			for i := strings.LastIndexByte(id, '/'); i >= 0; i = strings.LastIndexByte(id[:i], '/') {
				parents[id[:i]] = true
			}
			continue
		}
		collectTrace(&trace, line)
		match := packageResult.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		failed := false
		for id := range active {
			pending[id] = Unknown
			for i := strings.LastIndexByte(id, '/'); i >= 0; i = strings.LastIndexByte(id[:i], '/') {
				parents[id[:i]] = true
			}
		}
		if strings.Contains(line, "[build failed]") || strings.Contains(line, "[setup failed]") {
			report.gap(match[2] + ": build failed")
			ran = true
			trace.Reset()
			continue
		}
		if crashed(trace.String()) && match[1] == "FAIL" {
			pkg := goPackage{tests: make(map[string]*goCase)}
			pkg.trace.WriteString(trace.String())
			for id, state := range pending {
				pkg.tests[id] = &goCase{state: state, active: active[id], parent: parents[id]}
			}
			pkg.crash(match[2], &report)
			for id, test := range pkg.tests {
				pending[id] = test.state
			}
		}
		for name, state := range pending {
			if parents[name] && state != Crashed && state != TimedOut && state != Passed && (state != Failed || failedBelow(pending, name)) {
				continue
			}
			key := match[2] + "::" + name
			if _, seen := report.Cases[key]; seen {
				report.gap("duplicate Go test result")
			}
			report.Cases[key] = Case{ID: key, State: state}
			failed = failed || state == Failed || state == Crashed
			if state == Unknown {
				report.gap(key + ": interrupted")
			}
		}
		if match[1] == "FAIL" && !failed {
			report.gap(match[2] + ": failed without an identified test")
		}
		clear(pending)
		clear(parents)
		clear(active)
		trace.Reset()
	}
	if len(pending) > 0 || len(active) > 0 {
		report.gap("incomplete Go test results")
	} else if len(report.Cases) == 0 && !ran {
		report.gap(NoTests)
	}
	return report
}

func failedBelow(states map[string]State, id string) bool {
	for name, state := range states {
		if strings.HasPrefix(name, id+"/") && (state == Failed || state == Crashed || state == TimedOut) {
			return true
		}
	}
	return false
}
