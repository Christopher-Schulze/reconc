package testresult

import (
	"regexp"
	"strings"
)

var packageResult = regexp.MustCompile(`^(ok|FAIL)\s+(\S+)\s+`)
var verboseTest = regexp.MustCompile(`^\s*--- (PASS|FAIL|SKIP): (\S+) \(`)

// GoText is the unmarked selection control. Only independently marked
// replays can later establish equality of diagnostic text.
func GoText(output string) Report {
	report := Report{Cases: map[string]Case{}}
	pending := map[string]State{}
	parents := map[string]bool{}
	active := map[string]bool{}
	var trace strings.Builder
	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, "=== RUN ") || strings.HasPrefix(line, "=== CONT ") || strings.HasPrefix(line, "=== PAUSE ") {
			if fields := strings.Fields(line); len(fields) == 3 {
				active[fields[2]] = fields[1] != "PAUSE"
			}
		}
		if match := verboseTest.FindStringSubmatch(line); match != nil {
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
		if trace.Len() > 0 || strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: ") {
			trace.WriteString(line)
		}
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
		if trace.Len() != 0 && match[1] == "FAIL" {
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
			if parents[name] && state != Crashed && state != TimedOut {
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
			if state == Skipped {
				report.gap("skipped test during discovery")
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
	if len(pending) > 0 || len(active) > 0 || len(report.Cases) == 0 {
		report.gap("incomplete or missing Go test results")
	}
	return report
}
