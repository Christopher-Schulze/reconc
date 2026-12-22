package sessionscan

import "regexp"

// shellStep is one finished shell call as a host logged it.
type shellStep struct {
	effect commandEffect
	output string
	// changed is true when the host lists a changed source file. listed means
	// that the host's list is complete, missingList that there is none.
	changed, listed, missingList bool
	failed, unfinished, doubtful bool
}

var (
	failedOutput = regexp.MustCompile(`(?m)^(--- FAIL|FAIL\b|FAILED\b|panic: )|\b[1-9]\d* (failed|failing|failures?|errors?)\b|test result: FAILED|Tests:.*\bfailed\b|^E   |^not ok |^\s*[1-9]\d* fail$`)
	passedOutput = regexp.MustCompile(`(?m)^ok\s+\S+|^PASS$|\b[1-9]\d* (passed|passing)\b|test result: ok|^OK( \(|$)|^\s*[1-9]\d* pass$|^# pass [1-9]`)
)

// outcome reads the test result from the exit status when it is the one of the
// tests, and otherwise, as behind a pipe, from the output of the runner.
func (step *shellStep) outcome() testOutcome {
	switch {
	case !step.effect.test:
		return noTest
	case step.unfinished:
		return testUnfinished
	case step.effect.proves && !step.failed && !step.doubtful:
		return testPassed
	case failedOutput.MatchString(step.output):
		return testFailed
	case step.failed && step.effect.proves && !step.effect.chained:
		return testFailed
	case !step.failed && passedOutput.MatchString(step.output):
		return testPassed
	}
	return testUnclear
}

// addShell records a call as a change followed by a test, or the other way
// round when something that writes comes after the tests. It returns the
// position of the test.
func (builder *turnBuilder) addShell(step shellStep, work *workspace) int {
	change := event{change: step.changed}
	if !step.listed {
		change.mayChange = step.effect.mayChange
		change.unlisted = step.missingList
		for _, target := range step.effect.writes {
			if step.missingList && work.source(target) {
				change.change = !step.failed
				change.mayChange = change.mayChange || step.failed
			}
		}
	}
	test := event{test: step.outcome(), mayTest: step.effect.mayTest}
	if test.test == noTest && step.effect.mayChange {
		// A script can run tests of its own; then its output looks like it.
		test.mayTest = test.mayTest || step.unfinished || passedOutput.MatchString(step.output) || failedOutput.MatchString(step.output)
	}
	if step.effect.writesAfterTest && !step.effect.writesBeforeTest {
		index := builder.add(test)
		builder.add(change)
		return index
	}
	builder.add(change)
	index := builder.add(test)
	if step.effect.writesAfterTest && (change.change || change.mayChange) {
		builder.add(event{mayChange: true, unlisted: change.unlisted})
	}
	return index
}
