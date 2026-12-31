// Package testresult distinguishes runner evidence from process exit status.
package testresult

import (
	"slices"
	"strings"
	"unicode"

	"reconc.dev/reconc/internal/lazyregexp"
)

type State string

const (
	Passed   State = "passed"
	Failed   State = "failed"
	Skipped  State = "skipped"
	Crashed  State = "crashed"
	TimedOut State = "timed_out"
	NotRun   State = "not_run"
	// NotFailed is a test that a complete list of failures does not name.
	NotFailed State = "not_failed"
	Unknown   State = "unknown"
)

type Case struct {
	ID         string
	State      State
	Diagnostic string
	Caller     Caller
	// Log is what the test prints beside its errors, and Around what its process
	// prints outside of all tests.
	Log, Around string
	// Written is the diagnostic of an earlier run as the runner wrote it, if Diagnostic
	// names lines by their present place. Moved counts those lines.
	Written string
	Moved   int
}

// Shown is the diagnostic as the runner wrote it.
func (c Case) Shown() string {
	if c.Written != "" {
		return c.Written
	}
	return c.Diagnostic
}

// Equal compares what counts as the result.
func (c Case) Equal(other Case) bool {
	return c.ID == other.ID && c.State == other.State && c.Diagnostic == other.Diagnostic
}

// Caller says whose function failed. Most runners leave it empty.
type Caller string

const (
	CalledByTest Caller = "test"
	CalledByHook Caller = "hook"
)

// Report keeps all cases. A gap prevents a complete comparison.
type Report struct {
	Cases map[string]Case
	Gaps  []string
	// Failing is true for a runner that names only its failing tests.
	Failing bool
	// Stopped is the decisive line of a run that ended before its first test.
	Stopped string
	// Parents holds what a failing parent prints beside its failing subtest. It
	// is no case of its own, because nothing says that it failed by itself.
	Parents map[string]string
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

// NoTests is the gap of a run in which no test was found at all.
const NoTests = "no test identified"

// NamesFailures reports whether the runner of a command is one whose failing
// tests can be told apart.
func NamesFailures(command string) bool {
	for _, name := range []string{"go test", "pytest", "py.test", "vitest", "jest", "bun test", "--test", "npm test", "npm t", "npm run test", "pnpm test", "pnpm run test", "yarn test", "yarn run test", "bun run test"} {
		if strings.Contains(command, name) {
			return true
		}
	}
	return false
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
	if !runs[0].Equal(runs[1]) || !runs[2].Equal(runs[3]) {
		return CannotTell
	}
	if !runs[0].Equal(runs[2]) {
		return Different
	}
	return Same
}

// textPlace is a line with an optional column in a file, as Go, Python and the
// JavaScript runners write it.
var textPlace = lazyregexp.New(`(\.[A-Za-z]\w*):\d+(?::\d+)?|(, line )\d+`)

// SameWithoutPlaces compares two diagnostics except for their line and column
// numbers. Empty lines do not count: Vitest leaves one where it cannot show a
// long line of the source.
func SameWithoutPlaces(one, other string) bool {
	plain := func(text string) string {
		return emptyLines.ReplaceAllString(textPlace.ReplaceAllString(text, "$1$2"), "\n")
	}
	return one == other || plain(one) == plain(other)
}

var emptyLines = lazyregexp.New(`\n\s*\n`)

var bareLocation = lazyregexp.New(`^\S+:\d+$`)

// Headlines picks the line of each diagnostic that says most. For two
// different texts that is the first line in which they differ.
func Headlines(before, now string) (string, string) {
	old, current := strings.Split(before, "\n"), strings.Split(now, "\n")
	if before != "" && now != "" && before != now {
		for i := range max(len(old), len(current)) {
			left, right := "", ""
			if i < len(old) {
				left = old[i]
			}
			if i < len(current) {
				right = current[i]
			}
			if left != right {
				return Display(left), Display(right)
			}
		}
	}
	pick := func(lines []string) string {
		for i, line := range lines {
			if text := strings.TrimSpace(line); strings.HasPrefix(line, "E ") {
				return Display(strings.TrimSpace(text[1:]))
			} else if text != "" && !bareLocation.MatchString(text) && !strings.HasPrefix(line, "> ") {
				if strings.HasSuffix(text, ":") {
					for _, next := range lines[i+1:] {
						if strings.TrimSpace(next) != "" {
							return Display(text + " " + strings.TrimSpace(next))
						}
					}
				}
				return Display(line)
			}
		}
		return Display(lines[0])
	}
	return pick(old), pick(current)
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
