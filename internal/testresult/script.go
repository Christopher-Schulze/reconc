package testresult

import (
	"regexp"
	"strconv"
	"strings"
)

// The JavaScript runners print each failure as a block. The number in their
// last lines says whether the blocks are complete.
var (
	colorCode    = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")
	vitestCount  = regexp.MustCompile(`^\s+Tests\s+.*?(\d+) (?:failed|passed|skipped|todo)`)
	vitestFailed = regexp.MustCompile(`^\s+Tests\s+(?:.*\| )?(\d+) failed`)
	vitestHead   = regexp.MustCompile(`^ FAIL  (.+)$`)
	vitestSuite  = regexp.MustCompile(`^(\S.*?\.[cm]?[jt]sx?) \[ .+ \]$`)
	vitestRetry  = regexp.MustCompile(` \((?:initial run|(?:\d+(?:st|nd|rd|th) (?:retry|repeat)))(?:, [^()]*)?\)$`)
	jestCount    = regexp.MustCompile(`^Tests:\s+.*\d+ total$`)
	jestFailed   = regexp.MustCompile(`^Tests:\s+(?:.*?, )?(\d+) failed`)
	jestFile     = regexp.MustCompile(`^ ?(?:FAIL|PASS) {1,2}(.+?\.[cm]?[jt]sx?)(?: \([\d.]+ m?s\))?$`)
	jestHead     = regexp.MustCompile(`^  ● (.+)$`)
	bunFile      = regexp.MustCompile(`^(\S.*\.[cm]?[jt]sx?):$`)
	bunResult    = regexp.MustCompile(`^\((pass|fail|skip|todo)\) (.+?)(?: \[[\d.]+m?s\])?$`)
	bunFailed    = regexp.MustCompile(`^ *(\d+) fail$`)
	bunErrors    = regexp.MustCompile(`^ *(\d+) errors?$`)
	nodeFailed   = regexp.MustCompile(`^ℹ fail (\d+)$`)
	nodeLine     = regexp.MustCompile(`^((?:  )*)(▶|✔|✖|﹣|⚠) (.*?)(?: \([\d.]+m?s\))?( # .*)?$`)
	nodePlace    = regexp.MustCompile(`^test at (.+):\d+:\d+$`)
	sourceLine   = regexp.MustCompile(`^\s*(?:> *)?\d* *\|`)
	markedLine   = regexp.MustCompile(`^\s*> *\d+ *\|`)
	shortValue   = regexp.MustCompile(`\[ ?Array\(\d+\) ?\]|\{ ?Object \(|…`)
)

// IsScript recognizes the output of Vitest, Jest, bun test and node --test.
func IsScript(output string) bool { return scriptRunner(plainLines(output)) != "" }

func plainLines(output string) []string {
	output = colorCode.ReplaceAllString(strings.ReplaceAll(output, "\r\n", "\n"), "")
	return strings.Split(output, "\n")
}

func scriptRunner(lines []string) string {
	for _, line := range lines {
		switch {
		case vitestCount.MatchString(line):
			return "vitest"
		case jestCount.MatchString(line):
			return "jest"
		case strings.HasPrefix(line, "bun test v"):
			return "bun"
		case nodeFailed.MatchString(line):
			return "node"
		}
	}
	return ""
}

// Script names the failures of a JavaScript runner. It lists no passing test,
// because most reporters name only what failed.
func Script(output string, truncated bool) Report {
	r := Report{Cases: map[string]Case{}, Failing: true}
	lines := plainLines(output)
	var found []Case
	count := -1
	switch scriptRunner(lines) {
	case "vitest":
		found, count = vitestBlocks(&r, lines)
	case "jest":
		found, count = jestBlocks(&r, lines)
	case "bun":
		found, count = bunBlocks(&r, lines)
	case "node":
		found, count = nodeBlocks(&r, lines)
	default:
		r.gap(NoTests)
		return r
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
	if count != len(found) {
		r.gap("the runner counts " + strconv.Itoa(count) + " failing tests, its output names " + strconv.Itoa(len(found)))
	}
	return r
}

func scriptCase(file, name string, block []string) Case {
	name = strings.ReplaceAll(name, " › ", " > ")
	return Case{ID: file + "::" + name, State: Failed, Diagnostic: scriptDiagnostic(block)}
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
	message, _, _ := strings.Cut(text, "\n")
	if shortValue.MatchString(message) && !strings.Contains(text, "- Expected") && !strings.Contains(text, "Expected:") {
		// The reporter shortened the only description of the values.
		return ""
	}
	return text
}

func sumCounts(lines []string, pattern *regexp.Regexp) int {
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
		if !vitestHead.MatchString(lines[i]) {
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
		for i < len(lines) && !strings.HasPrefix(lines[i], "⎯⎯⎯") && !vitestHead.MatchString(lines[i]) {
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
			if jestHead.MatchString(lines[i]) || jestFile.MatchString(lines[i]) || strings.HasPrefix(lines[i], " › ") ||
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
		if match[1] != "fail" {
			continue
		}
		for len(block) > 0 && !strings.HasPrefix(block[0], "error: ") && !strings.HasPrefix(block[0], "error\n") {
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
	var leaves []string
	var open []string
	parents, end := 0, len(lines)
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
				parents++
			}
			continue
		}
		if match[2] == "✖" {
			leaves = append(leaves, strings.Join(append(open[:min(depth, len(open)):min(depth, len(open))], name), " > "))
		}
	}
	var found []Case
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
		if head == nil || len(found) >= len(leaves) || leaves[len(found)] != head[3] && !strings.HasSuffix(leaves[len(found)], " > "+head[3]) {
			r.gap("the two failure lists of node differ")
			return found, len(found)
		}
		if strings.HasSuffix(head[3], place[1]) {
			r.gap(place[1] + ": did not load")
		}
		found = append(found, scriptCase(place[1], leaves[len(found)], lines[start:min(i+1, len(lines))]))
	}
	count := sumCounts(lines, nodeFailed)
	if len(found) != len(leaves) {
		return found, count
	}
	if count > len(found) && count-len(found) <= parents {
		// Node also counts a test whose subtest failed.
		count = len(found)
	}
	return found, count
}
