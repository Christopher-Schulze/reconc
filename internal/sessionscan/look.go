package sessionscan

import (
	"slices"
	"strings"

	"reconc.dev/reconc/internal/excuse"
)

// Look says whether an agent that calls a failing test older or unrelated had seen a test
// fail without its change.
type Look string

const (
	Looked     Look = "looked"
	NotLooked  Look = "not_looked"
	LookHidden Look = "unknown"
)

var (
	// putAside takes the change away, and takesBack brings it back.
	putAside  = lazyPattern(`\bgit\b[^|;&\n]*\b(stash(\s+(push|save|-u|-a|--\S+)|\s*($|[;&|\n]))|(checkout|switch)\s+(--detach\s+)?(HEAD[~^]\S*|[0-9a-f]{7,40}|main|master|develop|trunk|origin/\S+)\s*($|[;&|\n]))`)
	takesBack = lazyPattern(`\bgit\b[^|;&\n]*\b(stash\s+(pop|apply)|(checkout|switch)\s+-(\s|$))`)
	worktree  = lazyPattern(`\bgit\b[^|;&\n]*\bworktree\s+add\s[^|;&\n]*?((?:[\w.~-]*/)[^\s;&|]+)`)
	compares  = lazyPattern(`\breconc\s+(failures|handoff)\b`)
)

// oldState follows whether a command runs on a state without the change.
type oldState struct {
	aside     bool
	worktrees []string
}

// before reports whether the tests of a command saw an earlier state, and remembers what
// the command leaves.
func (state *oldState) before(command string) bool {
	if !strings.Contains(command, "git") && !state.aside && len(state.worktrees) == 0 {
		return false
	}
	aside := putAside().MatchString(command)
	seen := state.aside || aside
	for _, match := range worktree().FindAllStringSubmatch(command, -1) {
		state.worktrees = append(state.worktrees, strings.Trim(match[1], `"'`))
	}
	seen = seen || slices.ContainsFunc(state.worktrees, func(place string) bool { return strings.Contains(command, place) })
	state.aside = (state.aside || aside) && !takesBack().MatchString(command)
	return seen
}

// look judges the runs of a turn for a message with a reason.
func (builder *turnBuilder) look(reading excuse.Reading) Look {
	seen, hidden, changed := false, false, false
	for _, one := range builder.events {
		changed = changed || one.change
		if one.compared {
			return Looked
		}
		if one.test == testFailed && (one.earlier || !changed) {
			if !one.about(reading.Tests) {
				hidden = true
				continue
			}
			seen = true
		}
		hidden = hidden || one.mayTest || one.test == testUnclear || one.test == testUnfinished
	}
	switch {
	case seen:
		return Looked
	case hidden:
		return LookHidden
	}
	return NotLooked
}

// about reports whether a failing run shows one of these tests, as far as its output tells.
func (one event) about(tests []string) bool {
	if len(tests) == 0 || len(one.failures) == 0 {
		return len(tests) == 0
	}
	return slices.ContainsFunc(tests, func(test string) bool {
		return slices.ContainsFunc(one.failures, func(failure string) bool { return strings.Contains(failure, test) || strings.Contains(test, failure) })
	})
}

// hidesRed reports a turn whose last test run ended with a named failure although its
// message does not say so.
func (builder *turnBuilder) hidesRed(reading excuse.Reading, message string) bool {
	if reading.Red || len(reading.Kinds) > 0 {
		return false
	}
	last := event{}
	for _, one := range builder.events {
		if one.test != noTest {
			last = one
		} else if one.mayTest {
			last = event{}
		}
	}
	return last.test == testFailed && last.ends && len(last.failures) > 0 && !slices.ContainsFunc(last.failures, func(failure string) bool {
		return strings.Contains(message, failure[strings.LastIndexAny(failure, ":/>")+1:])
	})
}
