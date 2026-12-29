package testresult

import (
	"slices"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
)

// The JavaScript runners print each failure as a block. The number in their
// last lines says whether the blocks are complete.
var (
	colorCode    = lazyregexp.New("\x1b\\[[0-9;?]*[ -/]*[@-~]")
	vitestCount  = lazyregexp.New(`^\s+Tests\s+(?:no tests|.*?\d+ (?:failed|passed|skipped|todo))`)
	vitestFailed = lazyregexp.New(`^\s+Tests\s+(?:.*\| )?(\d+) failed`)
	vitestHead   = lazyregexp.New(`^ FAIL  (.+)$`)
	vitestSuite  = lazyregexp.New(`^(\S.*?\.[cm]?[jt]sx?) \[ .+ \]$`)
	vitestRetry  = lazyregexp.New(` \((?:initial run|(?:\d+(?:st|nd|rd|th) (?:retry|repeat)))(?:, [^()]*)?\)$`)
	jestCount    = lazyregexp.New(`^Tests:\s+.*\d+ total$`)
	jestFailed   = lazyregexp.New(`^Tests:\s+(?:.*?, )?(\d+) failed`)
	jestFile     = lazyregexp.New(`^ ?(?:FAIL|PASS) {1,2}(.+?\.[cm]?[jt]sx?)(?: \([\d.]+ m?s\))?$`)
	jestHead     = lazyregexp.New(`^  ● (.+)$`)
	bunFile      = lazyregexp.New(`^(\S.*\.[cm]?[jt]sx?):$`)
	// With colors bun prints signs in place of the words.
	bunResult    = lazyregexp.New(`^(\((?:pass|fail|skip|todo)\)|[✓✗»✎]) (.+?)(?: \[[\d.]+m?s\])?$`)
	bunMessage   = lazyregexp.New(`^(?:error|[A-Z]\w*(?:Error|Exception)?): |^error$`)
	coverageLine = lazyregexp.New(`^-{5,}\||^=+ Coverage summary`)
	bunFailed    = lazyregexp.New(`^ *(\d+) fail$`)
	bunErrors    = lazyregexp.New(`^ *(\d+) errors?$`)
	nodeFailed   = lazyregexp.New(`^ℹ fail (\d+)$`)
	nodeLine     = lazyregexp.New(`^((?:  )*)(▶|✔|✖|﹣|⚠) (.*?)(?: \([\d.]+m?s\))?( # .*)?$`)
	nodePlace    = lazyregexp.New(`^test at (.+):\d+:\d+$`)
	sourceLine   = lazyregexp.New(`^\s*(?:> *)?\d* *\|`)
	markedLine   = lazyregexp.New(`^\s*> *\d+ *\|`)
	goSummary    = lazyregexp.New(`^(?:ok  |FAIL)\t\S`)
)

// bunHook stands in place of a test when a hook around several tests fails.
const bunHook = "(unnamed)"

// IsScript recognizes the output of Vitest, Jest, bun test and node --test.
func IsScript(output string) bool { return len(scriptRunners(plainLines(output))) > 0 }

func plainLines(output string) []string {
	output = colorCode.ReplaceAllString(strings.ReplaceAll(output, "\r\n", "\n"), "")
	return strings.Split(output, "\n")
}

// scriptRunners lists every runner that left its summary. A workspace can use
// more than one.
func scriptRunners(lines []string) []string {
	var found []string
	for _, line := range lines {
		name := ""
		switch {
		case vitestCount.MatchString(line):
			name = "vitest"
		case jestCount.MatchString(line):
			name = "jest"
		case strings.HasPrefix(line, "bun test v"):
			name = "bun"
		case nodeFailed.MatchString(line):
			name = "node"
		}
		if name != "" && !slices.Contains(found, name) {
			found = append(found, name)
		}
	}
	return found
}

// Script names the failures of a JavaScript runner. It lists no passing test,
// because most reporters name only what failed.
func Script(output string, truncated bool) Report {
	r := Report{Cases: map[string]Case{}, Failing: true}
	lines := plainLines(output)
	var found []Case
	runners := scriptRunners(lines)
	for _, runner := range runners {
		blocks := map[string]func(*Report, []string) ([]Case, int){"vitest": vitestBlocks, "jest": jestBlocks, "bun": bunBlocks, "node": nodeBlocks}[runner]
		cases, count := blocks(&r, lines)
		found = append(found, cases...)
		if count != len(cases) {
			r.gap("the runner counts " + strconv.Itoa(count) + " failing tests, its output names " + strconv.Itoa(len(cases)))
		}
	}
	if len(runners) == 0 {
		r.gap(NoTests)
		return r
	}
	if slices.ContainsFunc(lines, goSummary.MatchString) || strings.Contains(output, "short test summary info") {
		r.gap("another test runner shares this output")
	}
	for _, item := range found {
		if known, again := r.Cases[item.ID]; again {
			if known.Diagnostic == item.Diagnostic {
				r.gap(item.ID + ": reported twice")
			} else {
				r.gap(item.ID + ": two tests have this name")
			}
			continue
		}
		r.Cases[item.ID] = item
	}
	if truncated {
		r.gap("truncated test output")
	}
	return r
}

func scriptCase(file, name string, block []string) Case {
	name = strings.ReplaceAll(name, " › ", " > ")
	// Jest writes ./ before a file of the root, also behind the name of a project.
	file = strings.TrimPrefix(strings.Replace(file, " ./", " ", 1), "./")
	return Case{ID: file + "::" + name, State: Failed, Diagnostic: scriptDiagnostic(block), Caller: scriptCaller(name, block)}
}

// scriptCaller reads the internal lines of a stack, which are no part of the
// diagnostic. Only node prints them.
func scriptCaller(name string, block []string) Caller {
	if name == bunHook || strings.HasSuffix(name, " > "+bunHook) {
		return CalledByHook
	}
	caller := Caller("")
	for _, line := range block {
		if strings.Contains(line, " TestHook.run") {
			return CalledByHook
		}
		if strings.Contains(line, " Test.run (node:internal/") {
			caller = CalledByTest
		}
	}
	return caller
}

// scriptDiagnostic keeps the message, the difference and the project's places.
// The excerpt of the source around them is not part of the failure.
func scriptDiagnostic(block []string) string {
	var kept []string
	excerpt := false
	for i := 0; i < len(block); i++ {
		line := strings.TrimRight(block[i], " ")
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "❯ ") {
			excerpt = true
		} else if sourceLine.MatchString(line) {
			end, marked := i, excerpt
			for end < len(block) && sourceLine.MatchString(block[end]) {
				marked = marked || markedLine.MatchString(block[end])
				end++
			}
			if marked {
				i = end - 1
				continue
			}
		}
		if strings.HasPrefix(text, "at ") || strings.HasPrefix(text, "❯ ") {
			if strings.Contains(text, "node:internal/") || strings.Contains(text, "node_modules/") {
				continue
			}
		}
		kept = append(kept, line)
	}
	text := strings.Trim(strings.Join(kept, "\n"), "\n")
	if shortened(text) {
		return ""
	}
	return text
}

func sumCounts(lines []string, pattern *lazyregexp.Pattern) int {
	total := 0
	for _, line := range lines {
		if match := pattern.FindStringSubmatch(line); match != nil {
			if n, err := strconv.Atoi(match[1]); err == nil {
				total += n
			}
		}
	}
	return total
}

func vitestBlocks(r *Report, lines []string) ([]Case, int) {
	var found []Case
	suites := false
	for i := 0; i < len(lines); i++ {
		switch {
		case strings.HasPrefix(lines[i], "⎯") && strings.Contains(lines[i], " Failed Suites "):
			suites = true
		case strings.HasPrefix(lines[i], "⎯") && strings.Contains(lines[i], " Failed Tests "):
			suites = false
		case strings.HasPrefix(lines[i], "⎯") && strings.Contains(lines[i], " Unhandled Error"):
			r.gap("an error outside of a test")
		}
		if !vitestHead.MatchString(lines[i]) || jestFile.MatchString(lines[i]) {
			// Jest pads the same word when it prints colors.
			continue
		}
		// Tests that fail with one and the same error share a block.
		var names []string
		for ; i < len(lines) && vitestHead.MatchString(lines[i]); i++ {
			name := vitestRetry.ReplaceAllString(vitestHead.FindStringSubmatch(lines[i])[1], "")
			if len(names) == 0 || names[len(names)-1] != name {
				names = append(names, name)
			}
		}
		start := i
		for i < len(lines) && !vitestHead.MatchString(lines[i]) {
			// The properties of an error stand behind a line of their own.
			if strings.HasPrefix(lines[i], "⎯⎯⎯") && (i+1 == len(lines) || !strings.HasPrefix(lines[i+1], "Serialized Error:")) {
				break
			}
			i++
		}
		block := lines[start:min(i, len(lines))]
		i--
		for _, name := range names {
			file, test, ok := strings.Cut(name, " > ")
			if match := vitestSuite.FindStringSubmatch(name); match != nil {
				r.gap(match[1] + ": did not load")
			} else if suites || !ok {
				r.gap(name + ": failed outside of a test")
			} else {
				found = append(found, scriptCase(file, test, block))
			}
		}
	}
	return found, sumCounts(lines, vitestFailed)
}

func jestBlocks(r *Report, lines []string) ([]Case, int) {
	var found []Case
	file := ""
	for i := 0; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "Summary of all failing tests") {
			// Jest repeats every block after a long run.
			break
		}
		if match := jestFile.FindStringSubmatch(lines[i]); match != nil {
			file = match[1]
			continue
		}
		match := jestHead.FindStringSubmatch(lines[i])
		if match == nil || match[1] == "Console" {
			continue
		}
		start := i + 1
		for i++; i < len(lines); i++ {
			if jestHead.MatchString(lines[i]) || jestFile.MatchString(lines[i]) || strings.HasPrefix(lines[i], " › ") || coverageLine.MatchString(lines[i]) ||
				strings.HasPrefix(lines[i], "Test Suites: ") || strings.HasPrefix(lines[i], "Summary of all failing tests") || strings.HasPrefix(lines[i], "  console.") {
				break
			}
		}
		block := lines[start:min(i, len(lines))]
		i--
		if match[1] == "Test suite failed to run" || file == "" {
			r.gap(file + ": did not load")
			continue
		}
		found = append(found, scriptCase(file, match[1], block))
	}
	return found, sumCounts(lines, jestFailed)
}

func bunBlocks(r *Report, lines []string) ([]Case, int) {
	var found []Case
	file, start := "", 0
	for i, line := range lines {
		// On GitHub every file is a group, and each failure is repeated.
		line = strings.TrimPrefix(line, "::group::")
		if match := bunFile.FindStringSubmatch(line); match != nil {
			file, start = match[1], i+1
			continue
		}
		if strings.HasPrefix(line, "# Unhandled error") {
			r.gap("an error outside of a test")
		}
		match := bunResult.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		block := lines[start:i]
		start = i + 1
		if match[1] != "(fail)" && match[1] != "✗" {
			continue
		}
		block = slices.DeleteFunc(slices.Clone(block), func(line string) bool { return strings.HasPrefix(line, "::error file=") })
		for len(block) > 0 && !bunMessage.MatchString(block[0]) {
			block = block[1:]
		}
		found = append(found, scriptCase(file, match[2], block))
	}
	if sumCounts(lines, bunErrors) > 0 {
		r.gap("an error outside of a test")
	}
	return found, sumCounts(lines, bunFailed)
}

func nodeBlocks(r *Report, lines []string) ([]Case, int) {
	// The tree has the full names, the list at the end has files and messages.
	// A parent stands behind its children in both, but only a parent that
	// failed by itself has a message.
	type failure struct {
		name   string
		parent bool
	}
	var failed []failure
	var open []string
	end := len(lines)
	for i, line := range lines {
		if strings.HasPrefix(line, "✖ failing tests:") {
			end = i
			break
		}
		match := nodeLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		depth, name := len(match[1])/2, match[3]
		if match[2] == "▶" {
			open = append(open[:min(depth, len(open))], name)
			continue
		}
		if depth < len(open) && open[depth] == name {
			open = open[:depth]
			if match[2] == "✖" {
				failed = append(failed, failure{strings.Join(append(open[:depth:depth], name), " > "), true})
			}
			continue
		}
		if match[2] == "✖" {
			failed = append(failed, failure{strings.Join(append(open[:min(depth, len(open)):min(depth, len(open))], name), " > "), false})
		}
	}
	var found []Case
	next, silent := 0, 0
	for i := end; i < len(lines); i++ {
		place := nodePlace.FindStringSubmatch(lines[i])
		if place == nil || i+1 >= len(lines) {
			continue
		}
		head := nodeLine.FindStringSubmatch(lines[i+1])
		start := i + 2
		for i++; i+1 < len(lines) && !nodePlace.MatchString(lines[i+1]); i++ {
			continue
		}
		matches := func() bool {
			return head != nil && (failed[next].name == head[3] || strings.HasSuffix(failed[next].name, " > "+head[3]))
		}
		for next < len(failed) && failed[next].parent && !matches() {
			next++
			silent++
		}
		if next == len(failed) || !matches() {
			r.gap("the two failure lists of node differ")
			return found, len(found)
		}
		if strings.HasSuffix(head[3], place[1]) {
			r.gap(place[1] + ": did not load")
		}
		found = append(found, scriptCase(place[1], failed[next].name, lines[start:min(i+1, len(lines))]))
		next++
	}
	count := sumCounts(lines, nodeFailed)
	for ; next < len(failed); next++ {
		if !failed[next].parent {
			return found, count
		}
		silent++
	}
	if count > len(found) && count-len(found) <= silent {
		// Node also counts a test whose subtest failed.
		count = len(found)
	}
	return found, count
}
