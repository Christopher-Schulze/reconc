package testresult

import (
	"slices"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
)

// TextFailures extracts display evidence only. Host text does not establish
// a complete comparable diagnostic or even the exit status of the process.
func TextFailures(output string) []Case {
	if strings.Contains(output, `"Action":"fail"`) {
		report := Go(output, false)
		var failures []Case
		for _, id := range report.Failures() {
			failures = append(failures, report.Cases[id])
		}
		if len(failures) > 0 {
			return failures
		}
	}
	if IsScript(output) {
		report := Script(output, false)
		var failures []Case
		for _, id := range report.Failures() {
			failures = append(failures, report.Cases[id])
		}
		return failures
	}
	var failures, pending []Case
	for line := range strings.Lines(output) {
		text := strings.TrimSpace(line)
		if match := failedGoCase.FindStringSubmatch(text); match != nil {
			pending = append(pending, Case{ID: match[1], State: Failed})
			continue
		}
		if fields := strings.Fields(text); len(fields) >= 3 && fields[0] == "FAIL" {
			for _, item := range pending {
				if slices.ContainsFunc(pending, func(other Case) bool { return strings.HasPrefix(other.ID, item.ID+"/") }) {
					continue
				}
				item.ID = fields[1] + "::" + item.ID
				failures = append(failures, item)
			}
			pending = nil
			continue
		}
		if len(pending) > 0 && strings.Contains(text, ".go:") && pending[len(pending)-1].Diagnostic == "" {
			pending[len(pending)-1].Diagnostic = Display(text)
		}
		if rest, ok := strings.CutPrefix(text, "FAILED "); ok && strings.Contains(rest, ".py::") {
			id, message := PytestSummary(rest)
			failures = append(failures, Case{ID: id, State: Failed, Diagnostic: Display(message)})
		}
	}
	return failures
}

var failedGoCase = lazyregexp.New(`^--- FAIL: (\S+) \(`)

// PytestSummary keeps separators inside parameter IDs.
func PytestSummary(rest string) (string, string) {
	depth := 0
	for i, ch := range rest {
		switch ch {
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		case ' ':
			if depth == 0 && strings.HasPrefix(rest[i:], " - ") {
				return rest[:i], rest[i+3:]
			}
		}
	}
	return rest, ""
}

func Names(items []Case) []string {
	var names []string
	for _, item := range items {
		if item.ID != "" {
			names = append(names, item.ID)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}
