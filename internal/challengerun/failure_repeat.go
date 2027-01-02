package challengerun

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/testresult"
)

const (
	// flakyRuns is how often a test runs again on each state. It is fixed, and no early
	// result ends the runs, because the two counts are compared.
	flakyRuns = 8
	// clearlyMore is the level of the exact test for more failures than before.
	clearlyMore = 0.05
)

// FlakyKind says what the repeated runs of a test show.
type FlakyKind string

const (
	// FlakyBefore is the only kind that may stay open: it passed and failed on both states,
	// not clearly more often now, and with a failure that was there before.
	FlakyBefore    FlakyKind = "flaky_before"
	FlakySince     FlakyKind = "flaky_since"
	FlakyMore      FlakyKind = "more_often"
	AlwaysFails    FlakyKind = "always_fails"
	NeverFails     FlakyKind = "never_fails"
	FailedAlways   FlakyKind = "failed_always_before"
	OtherFailure   FlakyKind = "other_failure"
	MessageVaries  FlakyKind = "message_varies"
	FlakyUncertain FlakyKind = "cannot_tell"
)

// Repeats counts the failures of a test in repeated runs on both states.
type Repeats struct {
	Kind         FlakyKind `json:"kind"`
	Runs         int       `json:"runs"`
	FailedBefore int       `json:"failed_before"`
	FailedNow    int       `json:"failed_now"`
}

// Text is the answer in a few words.
func (r Repeats) Text() string {
	counts := fmt.Sprintf("failed in %d of %d runs before and in %d of %d now", r.FailedBefore, r.Runs, r.FailedNow, r.Runs)
	switch r.Kind {
	case FlakyBefore:
		return "flaky before too: " + counts
	case FlakySince:
		return "stable before, unstable since your change: " + counts
	case FlakyMore:
		return "clearly more failures than before: " + counts
	case AlwaysFails:
		return fmt.Sprintf("no pass in %d runs: %s", r.Runs, counts)
	case NeverFails:
		return fmt.Sprintf("no failure in %d repeated runs: %s", r.Runs, counts)
	case FailedAlways:
		return "failed every time before, but not now: " + counts
	case OtherFailure:
		return "another failure than before: " + counts
	case MessageVaries:
		return "its message varies, so nobody can tell whether it is the same failure: " + counts
	}
	return "the repeated runs are incomplete"
}

// decideRepeats is the whole rule. sameFailure is false if a failure of now has no complete
// text or was not seen before.
func decideRepeats(before, now int, sameFailure bool) FlakyKind {
	switch {
	case now == flakyRuns:
		return AlwaysFails
	case now == 0:
		return NeverFails
	case before == 0:
		return FlakySince
	case before == flakyRuns:
		return FailedAlways
	case moreOftenByChance(before, now, flakyRuns) <= clearlyMore:
		return FlakyMore
	case !sameFailure:
		return OtherFailure
	}
	return FlakyBefore
}

// moreOftenByChance is Fisher's exact test with one side: how likely at least now of all
// failures fall into the later runs if both states fail equally often.
func moreOftenByChance(before, now, runs int) float64 {
	all := before + now
	chance := 0.0
	for later := now; later <= min(all, runs); later++ {
		if all-later <= runs {
			chance += choose(runs, later) * choose(runs, all-later) / choose(2*runs, all)
		}
	}
	return chance
}

func choose(n, k int) float64 {
	result := 1.0
	for i := range k {
		result = result * float64(n-i) / float64(i+1)
	}
	return result
}

// repeatUnstable runs tests again on both states, if they can be flaky. Without the reason
// "flaky" only a test that already gave two answers is repeated, and only if the time allows.
func (c *comparison) repeatUnstable(ctx context.Context, known map[string]testresult.Case) error {
	if c.decide && !c.flaky {
		return nil
	}
	rows := map[string]*FailureRow{}
	var ids []string
	for i := range c.report.Tests {
		row := &c.report.Tests[i]
		stable := row.Reason != unstableOutcome && row.Reason != passedInRepeat
		if row.ID == c.conflict || row.Match == testresult.Same || row.Repeats != nil || !c.flaky && stable ||
			row.Before == testresult.NotRun || row.Before == testresult.Skipped || strings.HasPrefix(row.Reason, "incomplete comparison") {
			continue
		}
		rows[row.ID] = row
		ids = append(ids, row.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	needed := time.Duration(2*flakyRuns)*c.single*6/5 + 2*c.whole
	if deadline, bounded := ctx.Deadline(); bounded && needed > time.Until(deadline) {
		if c.decide {
			return &TimeError{Needed: neededBudget(time.Since(c.started) + needed)}
		}
		return nil
	}
	failures := [2]map[string][]testresult.Case{{}, {}}
	unclear := map[string]bool{}
	for state, old := range []bool{true, false} {
		programs := startedPrograms{}
		for range flakyRuns {
			seen, err := c.repeat(ctx, runPlan{old: old, ids: ids, programs: programs}, known)
			if err != nil {
				return err
			}
			for _, id := range ids {
				report := seen[id].report
				item, ran := report.Cases[id]
				switch {
				case gapFor(report.Gaps, id) != "" || !ran && !report.Failing && !c.script:
					unclear[id] = true
				case item.State == testresult.Failed || item.State == testresult.Crashed:
					failures[state][id] = append(failures[state][id], item)
				case ran && item.State != testresult.Passed && item.State != testresult.NotFailed:
					unclear[id] = true
				}
			}
		}
	}
	for _, id := range ids {
		row, before, now := rows[id], failures[0][id], failures[1][id]
		same := !slices.ContainsFunc(now, func(item testresult.Case) bool {
			return item.Diagnostic == "" || !slices.ContainsFunc(before, item.Equal)
		})
		row.Repeats = &Repeats{Kind: decideRepeats(len(before), len(now), same), Runs: flakyRuns, FailedBefore: len(before), FailedNow: len(now)}
		if row.Repeats.Kind == OtherFailure && (variesIn(before) || variesIn(now)) {
			row.Repeats.Kind = MessageVaries
		}
		if unclear[id] {
			row.Repeats.Kind = FlakyUncertain
		}
		row.Match, row.Reason = testresult.CannotTell, row.Repeats.Text()
		switch row.Repeats.Kind {
		case AlwaysFails, FlakySince, FlakyMore, OtherFailure:
			row.Match = testresult.Different
		}
		if len(before) > 0 && len(now) > 0 {
			row.show(before[0], now[0])
		}
	}
	return nil
}

// variesIn reports whether one state gives different failures by itself, or an incomplete one.
func variesIn(failures []testresult.Case) bool {
	return slices.ContainsFunc(failures, func(item testresult.Case) bool {
		return item.Diagnostic == "" || !item.Equal(failures[0])
	})
}

// old reports whether the failure was there before: every time, or as often as now.
func (row FailureRow) old() bool {
	return row.Match == testresult.Same || row.Repeats != nil && row.Repeats.Kind == FlakyBefore
}

const (
	unstableOutcome = "unstable test outcome"
	passedInRepeat  = "did not fail again when repeated"
)

var decisiveLine = lazyregexp.New(`(?i)\berror\b|undefined|not found|cannot|can't|no such|no module|unable to|refused|:\d+:\d+: `)

// stoppedEarly reports whether a command without any result surely ran no test. A runner that
// this package does not know can have run many.
func stoppedEarly(python bool, exit int, gaps []string) bool {
	return exit == 126 || exit == 127 || python && exit != 0 || slices.ContainsFunc(gaps, func(gap string) bool {
		return strings.Contains(gap, "build failed") || strings.Contains(gap, "setup failed")
	})
}

// stoppedAt finds the line that says why a command ended before its first test.
func stoppedAt(output string) string {
	last := ""
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		var event struct{ Output string }
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &event) == nil {
			line = strings.TrimSpace(event.Output)
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if decisiveLine.MatchString(line) {
			return shortened(line)
		}
		last = line
	}
	return shortened(last)
}

func shortened(line string) string {
	const limit = 200
	if runes := []rune(line); len(runes) > limit {
		line = string(runes[:limit]) + "..."
	}
	return testresult.Display(line)
}
