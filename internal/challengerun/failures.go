package challengerun

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/excuse"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/testresult"
	"reconc.dev/reconc/internal/workstate"
)

// FailureOptions chooses one test command and a complete earlier revision.
type FailureOptions struct {
	sessionStart *workstate.State
	checkEdits   bool
	conflict     string
	// decide ends the comparison as soon as one failure is certainly not an old one, or as
	// soon as the remaining runs do not fit into the time that is left.
	decide bool
	// Flaky repeats every failing test that is no old one on both states.
	Flaky bool
	// Description is the text of a pull request. Its reason is compared with the results.
	Description string
	// onlyNow ends after the run of the present content.
	onlyNow bool
	// Since asks for the commit where each old failure began.
	Since                       bool
	Repo, Base, RuleID, Command string
	Budget                      time.Duration
}

type FailureRow struct {
	edited bool
	// varies is true if the present text differs between runs without marks.
	varies          bool
	ID              string           `json:"id"`
	Before          testresult.State `json:"before"`
	Current         testresult.State `json:"current"`
	Match           testresult.Match `json:"match"`
	Reason          string           `json:"reason,omitempty"`
	PreviousMessage string           `json:"previous_message,omitempty"`
	Message         string           `json:"message,omitempty"`
	// PreviousLine and Line are the decisive line of each message, shortened
	// and without control characters.
	PreviousLine string `json:"previous_line,omitempty"`
	Line         string `json:"line,omitempty"`
	// MovedLines counts the places of the earlier message that stand on another line now,
	// although the change left them alone. The messages show them as they were written.
	MovedLines int `json:"moved_lines,omitempty"`
	// Since is the beginning of an old failure, if it was asked for.
	Since *Beginning `json:"since,omitempty"`
	// Repeats counts repeated runs of a test that passes and fails.
	Repeats     *Repeats `json:"repeats,omitempty"`
	Entry       string   `json:"entry"`
	Observation string   `json:"observation"`
}

type FailureReport struct {
	changedTests []string
	// conflict is the full name of the test that was given as a conflict.
	conflict      string
	FormatVersion int          `json:"format_version"`
	Base          string       `json:"base"`
	BaseDigest    string       `json:"base_digest,omitempty"`
	Source        string       `json:"source"`
	Command       string       `json:"command"`
	RuleID        string       `json:"rule_id,omitempty"`
	Runs          int          `json:"runs"`
	Tests         []FailureRow `json:"tests"`
	Gaps          []string     `json:"gaps"`
	Unmeasured    []string     `json:"unmeasured"`
	// Stopped is the decisive line of a command that ended before its first test.
	Stopped string `json:"stopped,omitempty"`
	// Description compares the reason of a pull request with these results.
	Description *DescriptionCheck `json:"description,omitempty"`
}

func (r FailureReport) Clear() bool {
	if len(r.Gaps) > 0 || r.Runs == 0 {
		return false
	}
	for _, row := range r.Tests {
		if !row.old() || row.Entry != "not_seen" {
			return false
		}
	}
	return true
}

type comparison struct {
	// script is true once the output came from a JavaScript runner. Such a
	// command cannot be narrowed to single tests from outside.
	script     bool
	checkEdits bool
	conflict   string
	decide     bool
	flaky      bool
	onlyNow    bool
	// single is the length of one run of the failing tests alone.
	single time.Duration
	// started and whole are the start of the comparison and the length of its first whole
	// run.
	started         time.Time
	whole           time.Duration
	private         *privateCopy
	links           linkCache
	checkout, below string
	changes         []changedFile
	report          *FailureReport
	// generated is nil until somebody asked for it.
	generated *generatedFiles
	// starts holds the states that a run can start from.
	starts map[startingState]keptState
	// space is the workspace of every run before its first command.
	space *workspace
	// alone holds the present result of every failing test that ran alone.
	alone map[string]testresult.Case
	// offline keeps a run from fetching anything. startPrefix keeps the states of several
	// comparisons apart.
	offline     bool
	startPrefix string
	// moved leads the places of an earlier run to their present lines.
	moved *movedLines
}

func failureTarget(ctx context.Context, o FailureOptions) (root string, report FailureReport, err error) {
	report = FailureReport{FormatVersion: 1, Tests: []FailureRow{}, Gaps: []string{}, Unmeasured: []string{}}
	if o.Command == "" {
		subjects, err := resolve(ctx, Options{Repo: o.Repo, Base: o.Base, RuleID: o.RuleID})
		if err != nil {
			return "", report, err
		}
		subject, err := selectSubject(subjects, o.RuleID)
		if err != nil {
			return "", report, err
		}
		if len(subject.rule.Commands) == 0 {
			return "", report, errors.New("select one test command with --command")
		}
		// Several commands of a rule are spellings of one test. The recorded
		// run names the one that works here.
		command := subject.rule.Commands[0]
		if proof, _ := subject.provenRun(); proof.Command != "" && len(subject.rule.Commands) > 1 {
			command = proof.Command
		}
		report.Command = runtime.RunnableCommand(subject.root, command)
		report.Base, report.Source, report.RuleID = subject.base.Commit, subject.base.Source, subject.rule.ID
		return subject.root, report, nil
	}
	if o.RuleID != "" {
		return "", report, errors.New("choose --rule or --command")
	}
	root, err = filepath.Abs(o.Repo)
	if err != nil {
		return "", report, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", report, err
	}
	report.Command = o.Command
	report.Source = o.Base
	if o.Base == "" {
		report.Source = challenge.SessionStart
		if o.sessionStart != nil {
			o.Base = o.sessionStart.Head
		} else {
			o.Base, err = agentsession.ActiveSessionStartHead(root)
		}
		if err != nil || o.Base == "" {
			return "", report, errors.New("no session baseline, supply --base REV")
		}
	}
	report.Base = resolveCommit(ctx, root, o.Base)
	if report.Base == "" {
		if _, err := git(ctx, root, "rev-parse", "--git-dir"); err != nil {
			return "", report, errors.New("this directory is in no Git repository, so there is no earlier state to compare with")
		}
		return "", report, fmt.Errorf("cannot resolve baseline %q", o.Base)
	}
	return root, report, nil
}

// timeLimitReached is the gap of a comparison that its budget ended.
const timeLimitReached = "comparison time limit reached"

// Failures observes the project in fresh private copies. It writes no receipt.
func Failures(ctx context.Context, o FailureOptions) (answer FailureReport, resultErr error) {
	root, report, err := failureTarget(ctx, o)
	if err != nil {
		return report, err
	}
	if o.Budget == 0 {
		o.Budget = DefaultBudget
	}
	if o.Description != "" {
		reading := excuse.Read(o.Description)
		o.Flaky = o.Flaky || reading.Has(excuse.Flaky)
		defer func() {
			if resultErr == nil {
				answer.Description = checkDescription(reading, answer)
			}
		}()
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, o.Budget)
	defer cancel()
	top, err := git(ctx, root, "rev-parse", "--show-toplevel")
	if err != nil {
		return report, err
	}
	c := comparison{checkout: strings.TrimSuffix(top, "\n"), report: &report, checkEdits: o.checkEdits, conflict: o.conflict, decide: o.decide, flaky: o.Flaky, onlyNow: o.onlyNow, started: time.Now()}
	c.below, err = belowCheckout(c.checkout, root)
	if err != nil {
		return report, err
	}
	c.private, err = openCopy(ctx, root)
	if err != nil {
		return report, err
	}
	defer func() { resultErr = errors.Join(resultErr, c.private.close()) }()
	c.links = openLinks(c.private.home)
	defer func() {
		for i := range answer.Tests {
			row := &answer.Tests[i]
			row.PreviousLine, row.Line = testresult.Headlines(row.PreviousMessage, row.Message)
		}
	}()
	initial, err := agentsession.CaptureWorkContent(c.checkout)
	if err != nil {
		return report, err
	}
	c.changes, err = changedFiles(ctx, c.checkout, report.Base)
	if err != nil {
		return report, err
	}
	if o.Base == "" && report.Source == challenge.SessionStart {
		var start workstate.State
		ok := o.sessionStart != nil
		if ok {
			start = *o.sessionStart
		} else {
			start, ok, err = agentsession.ActiveBaseline(root)
			if err != nil {
				return report, err
			}
		}
		if !ok || start.Head != report.Base || root != c.checkout {
			report.Gaps = append(report.Gaps, "session baseline cannot be verified")
			return report, nil
		}
		report.BaseDigest, err = start.Digest()
		if err != nil {
			return report, err
		}
		changed, err := initial.ChangedSince(start)
		if err != nil {
			return report, err
		}
		for _, path := range changed {
			if _, dirty := start.Paths[path]; dirty {
				report.Gaps = append(report.Gaps, path+": original uncommitted content unavailable")
			}
		}
		if len(report.Gaps) > 0 {
			return report, nil
		}
		// The private copy already holds the exact original bytes of these
		// paths, even if a subsequent commit made them clean.
		c.changes = slices.DeleteFunc(c.changes, func(file changedFile) bool {
			_, dirty := start.Paths[file.path]
			return dirty
		})
	}
	for _, f := range c.changes {
		if f.submodule {
			return report, fmt.Errorf("cannot compare submodule %s", f.path)
		}
	}
	err = c.compare(ctx)
	if err == nil && o.Since && ctx.Err() == nil {
		err = c.findBeginnings(ctx)
	}
	if errors.Is(parent.Err(), context.Canceled) {
		return report, errors.New("interrupted, nothing was changed")
	}
	if ctx.Err() != nil {
		report.Gaps = append(report.Gaps, timeLimitReached)
		return report, nil
	}
	if err != nil {
		return report, err
	}
	final, err := agentsession.CaptureWorkContent(c.checkout)
	if err != nil {
		return report, err
	}
	paths, err := final.ChangedSince(initial.State())
	if err != nil {
		return report, err
	}
	if len(paths) > 0 || initial.State().Head != final.State().Head {
		report.Gaps = append(report.Gaps, "checkout changed during comparison")
	}
	return report, nil
}

// belowCheckout is the place of the test directory in the checkout. Git names
// the checkout as it is on disk, the caller may use another letter case.
func belowCheckout(checkout, root string) (string, error) {
	top, err := os.Stat(checkout)
	if err != nil {
		return "", err
	}
	for directory, below := root, "."; ; {
		info, err := os.Stat(directory)
		if err != nil {
			return "", err
		}
		if os.SameFile(top, info) {
			return below, nil
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return "", errors.New("test directory outside checkout")
		}
		directory, below = parent, filepath.Join(filepath.Base(directory), below)
	}
}

// maxCrashRounds bounds the repeats that look behind crashing tests.
const maxCrashRounds = 5

func (c *comparison) gap(reason string) {
	if !slices.Contains(c.report.Gaps, reason) {
		c.report.Gaps = append(c.report.Gaps, reason)
	}
}

// discover runs the whole command. A crash hides every later test of its
// package, so these run once more without the crashing test. hidden says that
// some tests still did not run.
func (c *comparison) discover(ctx context.Context, old bool) (report testresult.Report, hidden string, err error) {
	// The events carry the message of each failure, the text does not.
	full, err := c.run(ctx, runPlan{old: old, events: true})
	if err != nil {
		return full.report, "", err
	}
	report = full.report
	if report.Failing {
		return report, "", nil
	}
	if len(report.Gaps) > 0 && !slices.Contains(report.Gaps, testresult.NoTests) && !c.python() && ctx.Err() == nil && !slices.ContainsFunc(report.Gaps, func(gap string) bool {
		return strings.Contains(gap, "build failed") || strings.Contains(gap, "timed out")
	}) {
		// A command that filters its output can break the events.
		text, err := c.run(ctx, runPlan{old: old})
		if err != nil {
			return report, "", err
		}
		if len(text.report.Gaps) == 0 {
			report = text.report
		}
	}
	if len(report.Gaps) > 0 || c.python() {
		return report, "", nil
	}
	var skip []string
	for range maxCrashRounds {
		before := len(skip)
		for id, item := range report.Cases {
			if item.State == testresult.Crashed && !slices.Contains(skip, id) {
				skip = append(skip, id)
			}
		}
		if len(skip) == before {
			return report, "", nil
		}
		slices.Sort(skip)
		rest, err := c.run(ctx, runPlan{old: old, events: true, skip: skip})
		if err != nil {
			return report, "", err
		}
		if len(rest.report.Gaps) > 0 || slices.ContainsFunc(skip, func(id string) bool { return rest.report.Cases[id].State == testresult.Crashed }) {
			break
		}
		fillAfterCrash(&report, rest.report)
		if len(report.Gaps) > 0 {
			return report, "", nil
		}
	}
	return report, "tests after the crash of " + testresult.Display(skip[0]) + " did not run", nil
}

// fillAfterCrash adds the tests that a crash kept from their result. A test with
// a result keeps it, and another one without the crashing test is a gap.
func fillAfterCrash(report *testresult.Report, rest testresult.Report) {
	for _, id := range slices.Sorted(maps.Keys(rest.Cases)) {
		known, ok := report.Cases[id]
		switch {
		case !ok || known.State == testresult.Unknown || known.State == testresult.NotRun:
			report.Cases[id] = rest.Cases[id]
		case known.State == testresult.Failed && rest.Cases[id].State != testresult.Failed:
			report.Gaps = append(report.Gaps, id+": failed only beside the crashing test")
		}
	}
}

// groups keeps crashing tests apart, because one of them ends all others.
func groups(ids []string, cases map[string]testresult.Case) [][]string {
	var together []string
	var result [][]string
	for _, id := range ids {
		if cases[id].State == testresult.Crashed {
			result = append(result, []string{id})
		} else {
			together = append(together, id)
		}
	}
	if len(together) > 0 {
		result = append([][]string{together}, result...)
	}
	return result
}

// repeat runs only the named tests. A gap that several tests share is
// narrowed down by running each of them alone.
func (c *comparison) repeat(ctx context.Context, plan runPlan, known map[string]testresult.Case) (map[string]observation, error) {
	result := make(map[string]observation)
	pending := groups(plan.ids, known)
	if c.script {
		pending = [][]string{plan.ids}
	}
	for len(pending) > 0 {
		group := pending[0]
		pending = pending[1:]
		plan.ids = group
		seen, err := c.run(ctx, plan)
		if err != nil {
			return nil, err
		}
		if len(group) > 1 && !c.script && ctx.Err() == nil && len(seen.report.Gaps) > 0 {
			for _, id := range group {
				pending = append(pending, []string{id})
			}
			continue
		}
		for _, id := range group {
			result[id] = seen
		}
	}
	return result, nil
}

// gapFor returns the first gap that concerns this test. Another package of
// the same run can fail on its own.
func gapFor(gaps []string, id string) string {
	pkg, _, isGo := strings.Cut(id, "::")
	for _, gap := range gaps {
		subject, _, found := strings.Cut(gap, ": ")
		subject, _, _ = strings.Cut(subject, "::")
		if isGo && found && subject != pkg && strings.Contains(subject, "/") && !strings.Contains(subject, " ") {
			continue
		}
		return gap
	}
	return ""
}

func newFailureRow(item testresult.Case) FailureRow {
	return FailureRow{ID: item.ID, Current: item.State, Before: testresult.Unknown, Match: testresult.CannotTell, Entry: "unknown", Observation: "not measured", Message: item.Diagnostic}
}

func (c *comparison) compare(ctx context.Context) error {
	began := time.Now()
	full, hidden, err := c.discover(ctx, false)
	if err != nil {
		return err
	}
	c.whole = time.Since(began)
	r := c.report
	c.script = full.Failing
	if hidden != "" {
		c.gap(hidden)
	}
	for _, gap := range full.Gaps {
		c.gap(gap)
	}
	if len(full.Cases) == 0 {
		r.Stopped = full.Stopped
	}
	ids := full.Failures()
	for _, id := range ids {
		r.Tests = append(r.Tests, newFailureRow(full.Cases[id]))
	}
	if len(ids) == 0 || len(full.Gaps) > 0 || c.onlyNow {
		return nil
	}
	if reason := hiddenFailures(filepath.Join(c.checkout, c.below), r.Command, c.script); reason != "" {
		c.gap(reason)
	}
	if c.conflict, err = resolveTest(c.conflict, ids); err != nil {
		return err
	}
	r.conflict = c.conflict
	var runs [4]map[string]observation
	var before *wholeRun
	for _, i := range []int{2, 3, 0, 1} {
		// A conflict concerns a given test on the current solution. The
		// referenced function may not even exist on the starting revision.
		selection := ids
		if i < 2 {
			selection = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == c.conflict })
			if len(selection) == 0 {
				runs[i] = map[string]observation{}
				continue
			}
		}
		// The run of all tests is an observation as well. A second run of a test
		// alone is needed only where the two do not agree.
		if i == 3 && c.agree(runs[2], full, selection) {
			runs[3] = observed(full, selection)
			continue
		}
		if i == 1 && c.decide && !c.script && !c.flaky {
			if refuted, err := c.refuteAlone(ctx, &runs, selection, full.Cases); refuted || err != nil {
				return err
			}
		}
		if i == 1 && !c.script && c.mayBeOld(runs, selection) {
			if err := c.fits(ctx, 2); err != nil {
				return err
			}
			if before, err = c.wholeBefore(ctx); err != nil {
				return err
			}
			if before.hidden == "" && c.agree(runs[0], before.report, selection) {
				runs[1] = observed(before.report, selection)
				continue
			}
		}
		alone := time.Now()
		runs[i], err = c.repeat(ctx, runPlan{old: i < 2, ids: selection}, full.Cases)
		if err != nil {
			return err
		}
		c.single = max(c.single, time.Since(alone))
		if i < 2 {
			continue
		}
		// Text output shows a parent only through its failing child. The
		// events also show a failure of the parent itself.
		for _, id := range slices.Clone(ids) {
			for _, other := range runs[i][id].report.Failures() {
				if slices.Contains(ids, other) {
					continue
				}
				if i == 2 && strings.HasPrefix(id, other+"/") {
					ids = append(ids, other)
					runs[i][other] = runs[i][id]
					r.Tests = append(r.Tests, newFailureRow(runs[i][id].report.Cases[other]))
				} else {
					c.gap(testresult.Display(other) + ": failed only in a repeat")
				}
			}
		}
	}
	c.alone = map[string]testresult.Case{}
	for id, seen := range runs[2] {
		c.alone[id] = seen.report.Cases[id]
	}
	for i := range r.Tests {
		row := &r.Tests[i]
		if row.ID == c.conflict {
			row.Reason = "not compared"
			continue
		}
		c.judge(row, runs)
	}
	if err := c.repeatUnstable(ctx, full.Cases); err != nil {
		return err
	}
	refuted := func() bool {
		return c.decide && slices.ContainsFunc(r.Tests, func(row FailureRow) bool { return row.ID != c.conflict && !row.old() })
	}
	if refuted() {
		return nil
	}
	if err := c.judgeWhole(ctx, full, before); err != nil {
		return err
	}
	// Among all tests one can show for the first time that it passes as well.
	if err := c.repeatUnstable(ctx, full.Cases); err != nil || refuted() {
		return err
	}
	if err := c.fits(ctx, 1); err != nil {
		return err
	}
	if err := c.judgeGenerated(ctx); err != nil {
		return err
	}
	c.judgeDependencies(ctx)
	marked, err := c.observeEntries(ctx, ids, full)
	if err != nil {
		return err
	}
	return c.judgeLogs(ctx, full, before, marked)
}

// TimeError says that a comparison needs more time than it has.
type TimeError struct{ Needed time.Duration }

func (err *TimeError) Error() string {
	return fmt.Sprintf("the comparison needs about %s", strings.TrimSuffix(err.Needed.String(), "0s"))
}

// NeededTime is the budget that is enough.
func (err *TimeError) NeededTime() time.Duration { return err.Needed }

// fits compares the whole runs that are still needed with the time that is left. The first
// one showed how long one takes.
func (c *comparison) fits(ctx context.Context, runs int) error {
	deadline, bounded := ctx.Deadline()
	needed := time.Duration(runs) * c.whole * 6 / 5
	if !c.decide || !bounded || needed <= time.Until(deadline) {
		return nil
	}
	return &TimeError{Needed: neededBudget(time.Since(c.started) + needed)}
}

// neededBudget rounds a measured time up to whole minutes, with some room.
func neededBudget(measured time.Duration) time.Duration {
	return (measured*3/2 + time.Minute).Truncate(time.Minute)
}

// refuteAlone runs the tests that passed alone on the earlier revision once more there. One
// that passes twice without the change and fails twice with it is no old failure, whatever
// all tests together would show. The report then holds only these tests.
func (c *comparison) refuteAlone(ctx context.Context, runs *[4]map[string]observation, ids []string, known map[string]testresult.Case) (bool, error) {
	state := func(run int, id string) testresult.State {
		seen := runs[run][id].report
		item, ran := seen.Cases[id]
		if gapFor(seen.Gaps, id) != "" || !ran {
			return testresult.Unknown
		}
		return item.State
	}
	failing := func(run int, id string) bool {
		return state(run, id) == testresult.Failed || state(run, id) == testresult.Crashed
	}
	passed := slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		return state(0, id) != testresult.Passed || !failing(2, id) || !failing(3, id)
	})
	if len(passed) == 0 {
		return false, nil
	}
	again, err := c.repeat(ctx, runPlan{old: true, ids: passed}, known)
	if err != nil {
		return false, err
	}
	runs[1] = again
	passed = slices.DeleteFunc(passed, func(id string) bool { return state(1, id) != testresult.Passed })
	if len(passed) == 0 {
		runs[1] = nil
		return false, nil
	}
	c.report.Tests = slices.DeleteFunc(c.report.Tests, func(row FailureRow) bool { return !slices.Contains(passed, row.ID) })
	for i := range c.report.Tests {
		c.judge(&c.report.Tests[i], *runs)
	}
	return true, nil
}

// resolveTest finds the failing test that a name means. A short name is enough if it is the
// only one.
func resolveTest(name string, ids []string) (string, error) {
	if name == "" || slices.Contains(ids, name) {
		return name, nil
	}
	found := ""
	for _, id := range ids {
		_, test, _ := strings.Cut(id, "::")
		if test != name && !strings.HasSuffix(id, "::"+name) && !strings.HasSuffix(id, "/"+name) && !strings.HasSuffix(id, " > "+name) {
			continue
		}
		if found != "" {
			return "", fmt.Errorf("%s: several failing tests have this name, use the full one", testresult.Display(name))
		}
		found = id
	}
	if found == "" {
		return name, nil
	}
	return found, nil
}

// observeEntries marks the changed functions and asks who enters them while all
// tests run, because a test can take another way alone. A test for which that
// stays open runs alone as well. An entry there counts, but none there does not
// take back what was seen among all tests. A test that nobody else helped and that
// still fails in the same way needed no other test.
func (c *comparison) observeEntries(ctx context.Context, ids []string, full testresult.Report) (observation, error) {
	marked, err := c.runMarked(ctx, ids)
	if err != nil {
		return marked, err
	}
	r := c.report
	r.Unmeasured = append(r.Unmeasured, marked.unmeasured...)
	// Another text means that something else led to the failure, unless it varies
	// by itself. A mark moves the code behind it, so the places can differ.
	sameFailure := func(row *FailureRow, seen testresult.Report) bool {
		plain, known := full.Cases[row.ID]
		if !known {
			plain.Diagnostic = row.Message
		}
		item := seen.Cases[row.ID]
		return item.State == row.Current && (row.varies || testresult.SameWithoutPlaces(item.Diagnostic, plain.Diagnostic))
	}
	kept, err := c.keptResults(ctx, ids, marked, sameFailure)
	if err != nil {
		return marked, err
	}
	for i := range r.Tests {
		row := &r.Tests[i]
		if marked.count == 0 {
			row.Observation = "no changed function measured"
			continue
		}
		entries, unclear := marked.entriesOf(row.ID)
		if c.script {
			entries, unclear = marked.scriptEntries(row.ID)
		}
		reason := gapFor(marked.report.Gaps, row.ID)
		if reason == "" && !sameFailure(row, marked.report) {
			reason = "marked run did not reproduce the failure"
		}
		if len(entries) == 0 && unclear == "" && reason == "" && kept[row.ID] != "" {
			unclear = kept[row.ID]
		}
		if len(entries) == 0 && !c.script && (unclear != "" || reason != "") && ctx.Err() == nil {
			alone, err := c.run(ctx, runPlan{probe: true, ids: []string{row.ID}})
			if err != nil {
				return marked, err
			}
			others := false
			for _, mark := range alone.entries {
				if mark.collects() && !mark.collected(row.ID) {
					// pytest loads the files of the other tests all the same.
					others = true
				} else if !slices.Contains(mark.apart, row.ID) && !slices.Contains(entries, mark.label) {
					entries = append(entries, mark.label)
				}
			}
			slices.Sort(entries)
			if unclear == kept[row.ID] && len(entries) == 0 && !others && gapFor(alone.report.Gaps, row.ID) == "" && sameFailure(row, alone.report) {
				// Nobody else ran before it, and it needed none of them.
				unclear = ""
			}
		}
		switch {
		case len(entries) > 0:
			row.Entry = "entered"
			row.Observation = strings.Join(entries, ", ")
		case unclear != "" && c.script:
			row.Observation = unclear + " was entered, the runner does not say by which test"
		case unclear != "":
			row.Observation = unclear + " was entered, but it is not clear by which test"
		case reason != "":
			row.Observation = reason
		default:
			row.Entry = "not_seen"
			row.Observation = fmt.Sprintf("no entry seen in %d changed functions", marked.count)
		}
	}
	return marked, nil
}

// keptResults finds the tests that can use what an earlier test got from a changed
// function, for example out of a cache. The failing tests run once without all
// others. If none of them enters a changed function then and each still fails in
// the same way, none needs one.
func (c *comparison) keptResults(ctx context.Context, ids []string, marked observation, sameFailure func(*FailureRow, testresult.Report) bool) (map[string]string, error) {
	kept := map[string]string{}
	if c.script {
		return kept, nil
	}
	among := func(seen observation, id string) string {
		for _, mark := range seen.entries {
			if !slices.Contains(mark.apart, id) {
				return mark.label
			}
		}
		return ""
	}
	var asked []string
	for _, id := range ids {
		if entries, unclear := marked.entriesOf(id); len(entries) == 0 && unclear == "" && gapFor(marked.report.Gaps, id) == "" && among(marked, id) != "" {
			asked = append(asked, id)
		}
	}
	if len(asked) == 0 || ctx.Err() != nil {
		return kept, nil
	}
	few, err := c.run(ctx, runPlan{probe: true, ids: asked})
	if err != nil {
		return kept, err
	}
	for i := range c.report.Tests {
		row := &c.report.Tests[i]
		if slices.Contains(asked, row.ID) && (among(few, row.ID) != "" || gapFor(few.report.Gaps, row.ID) != "" || !sameFailure(row, few.report)) {
			kept[row.ID] = among(marked, row.ID)
		}
	}
	return kept, nil
}

// judgeLogs looks at what stands beside an equal failure: other lines of the
// test, of the tests above it, and of its process. They count only if two runs
// of the present content agree, because many logs hold times and addresses.
func (c *comparison) judgeLogs(ctx context.Context, now testresult.Report, before *wholeRun, marked observation) error {
	if before == nil || c.script {
		return nil
	}
	again := marked.report
	texts := func(report testresult.Report, id string) []string {
		item := report.Cases[id]
		all := []string{item.Log, item.Around}
		for at := strings.LastIndexByte(id, '/'); at > 0 && !c.python(); at = strings.LastIndexByte(id[:at], '/') {
			all = append(all, report.Parents[id[:at]])
		}
		return all
	}
	for i := range c.report.Tests {
		row := &c.report.Tests[i]
		old, present := texts(before.report, row.ID), texts(now, row.ID)
		if row.Match != testresult.Same || slices.Equal(old, present) {
			continue
		}
		if len(again.Cases) == 0 {
			second, err := c.run(ctx, runPlan{whole: true, events: true})
			if err != nil {
				return err
			}
			again = second.report
		}
		for at, second := range texts(again, row.ID) {
			if second == present[at] && second != old[at] {
				row.Match, row.Reason = testresult.CannotTell, "the same failure, but other output beside it"
				row.PreviousMessage, row.Message = row.PreviousMessage+"\n"+old[at], row.Message+"\n"+present[at]
				break
			}
		}
	}
	return nil
}

// runMarked runs all tests with marks, and once more without each crashing one,
// as discover does.
func (c *comparison) runMarked(ctx context.Context, ids []string) (observation, error) {
	plan := runPlan{probe: true, whole: true, events: true, ids: ids}
	all, err := c.run(ctx, plan)
	if err != nil || all.count == 0 || c.script || c.python() {
		return all, err
	}
	for range maxCrashRounds {
		before := len(plan.skip)
		for id, item := range all.report.Cases {
			if item.State == testresult.Crashed && !slices.Contains(plan.skip, id) {
				plan.skip = append(plan.skip, id)
			}
		}
		if len(plan.skip) == before {
			break
		}
		slices.Sort(plan.skip)
		rest, err := c.run(ctx, plan)
		if err != nil {
			return all, err
		}
		fillAfterCrash(&all.report, rest.report)
		all.entries = append(all.entries, rest.entries...)
	}
	return all, nil
}

// judge compares two earlier and two present runs of one test.
func (c *comparison) judge(row *FailureRow, runs [4]map[string]observation) {
	var cases [4]testresult.Case
	gap := ""
	for j, run := range runs {
		seen := run[row.ID]
		if found := gapFor(seen.report.Gaps, row.ID); found != "" && gap == "" {
			gap = found
			if j < 2 {
				gap = "on the earlier revision: " + found
			}
		}
		item, ok := seen.report.Cases[row.ID]
		if !ok {
			item = testresult.Case{ID: row.ID, State: testresult.NotRun}
			if seen.report.Failing {
				item.State = testresult.NotFailed
			}
		}
		cases[j] = item
	}
	failing := func(state testresult.State) bool {
		return state == testresult.Failed || state == testresult.Crashed
	}
	row.Before = cases[0].State
	row.show(cases[0], cases[2])
	row.Match = testresult.Compare(cases)
	row.varies = cases[2].Diagnostic != cases[3].Diagnostic
	switch {
	case gap != "":
		row.Before, row.Match = testresult.Unknown, testresult.CannotTell
		row.Reason = "incomplete comparison: " + gap
		c.gap(gap)
	case cases[0].State != cases[1].State || cases[2].State != cases[3].State:
		row.Before = testresult.Unknown
		row.Reason = unstableOutcome
	case !failing(cases[2].State):
		row.Reason = passedInRepeat
	case row.Before == testresult.Passed:
		row.Reason = "passed before"
	case row.Before == testresult.NotFailed:
		row.Reason = "did not fail before"
	case row.Before == testresult.Skipped:
		row.Reason = "skipped before"
	case row.Before == testresult.NotRun:
		row.Reason = "new test, not present before"
	case row.Match == testresult.Different:
		row.Reason = "different failure"
	case row.Match == testresult.CannotTell:
		row.Reason = "diagnostic varies across runs"
		for _, item := range cases {
			if item.Diagnostic == "" {
				row.Reason = "missing complete diagnostic"
				break
			}
		}
	}
}

// show takes over what the runner wrote before and now.
func (row *FailureRow) show(earlier, present testresult.Case) {
	row.PreviousMessage, row.Message, row.MovedLines = earlier.Shown(), present.Diagnostic, earlier.Moved
}

// wholeRun is the run of all tests on the earlier revision.
type wholeRun struct {
	report testresult.Report
	hidden string
}

func (c *comparison) wholeBefore(ctx context.Context) (*wholeRun, error) {
	report, hidden, err := c.discover(ctx, true)
	return &wholeRun{report: report, hidden: hidden}, err
}

// agree reports whether these tests ended alone as they did among all tests.
func (c *comparison) agree(alone map[string]observation, whole testresult.Report, ids []string) bool {
	return len(whole.Gaps) == 0 && !slices.ContainsFunc(ids, func(id string) bool {
		seen := alone[id].report
		return len(seen.Gaps) > 0 || !seen.Cases[id].Equal(whole.Cases[id]) || c.script && !slices.Equal(seen.Failures(), whole.Failures())
	})
}

func observed(report testresult.Report, ids []string) map[string]observation {
	result := make(map[string]observation, len(ids))
	for _, id := range ids {
		result[id] = observation{report: report}
	}
	return result
}

// mayBeOld reports whether a test fails alone as it did before, so the whole
// earlier run is needed anyway.
func (c *comparison) mayBeOld(runs [4]map[string]observation, ids []string) bool {
	return slices.ContainsFunc(ids, func(id string) bool {
		before := runs[0][id].report.Cases[id]
		return before.Diagnostic != "" && before.Equal(runs[2][id].report.Cases[id])
	})
}

// judgeWhole asks all tests together about every failure that a test shows on its
// own, because it can depend on what an earlier one left behind.
func (c *comparison) judgeWhole(ctx context.Context, now testresult.Report, before *wholeRun) error {
	for i := range c.report.Tests {
		row := &c.report.Tests[i]
		if row.Repeats != nil {
			continue
		}
		present := now.Cases[row.ID]
		if row.Match != testresult.Same && (c.script || row.PreviousMessage == "" || row.Match != testresult.Different || present.Diagnostic == row.Message) {
			if row.PreviousMessage == "" && present.Diagnostic != "" {
				row.Message = present.Diagnostic
			}
			continue
		}
		if c.script {
			// Every run of these commands is a whole one.
			if present.Diagnostic != row.Message {
				row.Match, row.Reason, row.varies = testresult.CannotTell, "diagnostic varies across runs", true
			}
			continue
		}
		if before == nil {
			var err error
			if before, err = c.wholeBefore(ctx); err != nil {
				return err
			}
		}
		earlier, ran := before.report.Cases[row.ID]
		gap := gapFor(before.report.Gaps, row.ID)
		if gap == "" && !ran {
			gap = before.hidden
		}
		const together = " when all tests ran together"
		switch {
		case gap != "":
			gap = "on the earlier revision: " + gap
			row.Before, row.Reason = testresult.Unknown, "incomplete comparison: "+gap
			c.gap(gap)
		case !ran:
			row.Before, row.Reason = testresult.NotRun, "did not run before"+together
			row.PreviousMessage, row.Message = "", present.Diagnostic
		case earlier.State != testresult.Failed && earlier.State != testresult.Crashed:
			row.Before, row.Reason = earlier.State, string(earlier.State)+" before"+together
			row.PreviousMessage, row.Message = "", present.Diagnostic
		case present.Diagnostic == "" || earlier.Diagnostic == "":
			row.Reason = "missing complete diagnostic" + together
		case !present.Equal(earlier):
			row.show(earlier, present)
			if row.Match == testresult.Different {
				// Alone and together it fails for another reason than before.
				row.Before = earlier.State
				continue
			}
			row.Before, row.Reason = earlier.State, "another failure"+together
		case row.Match == testresult.Different:
			row.Before, row.Reason = earlier.State, "the same failure"+together+", another one when it runs alone"
			row.show(earlier, present)
		default:
			// A test can fail for another reason when it runs alone. What the
			// command of the user shows is what counts and what is shown.
			if row.PreviousMessage != earlier.Shown() || row.Message != present.Diagnostic {
				row.show(earlier, present)
				row.Reason = "fails with another message when it runs alone"
			}
			continue
		}
		row.Match = testresult.CannotTell
	}
	return nil
}

// Every run starts from a new copy, which keeps the writes of a test out of the
// later runs. The path stays the same, because compilers know their earlier
// results by it.
func (c *comparison) prepare(ctx context.Context, old, bare bool) (*workspace, *versions, error) {
	home := filepath.Join(c.private.home, "run")
	if err := retention.RemoveTree(home); err != nil {
		return nil, nil, err
	}
	kind := startingState{old: old, bare: bare, script: c.script}
	if start, ok := c.starts[kind]; ok && cloneDirectory(start.home, home) == nil {
		return c.workspaceAt(home), start.versions.copy(), nil
	}
	if err := os.Mkdir(home, 0o700); err != nil {
		return nil, nil, err
	}
	p := privateCopy{home: home, checkout: filepath.Join(home, "tree")}
	if err := p.fill(ctx, c.checkout); err != nil {
		return nil, nil, err
	}
	if err := p.moveLinks(ctx, c.checkout, pathsOf(c.changes)); err != nil {
		return nil, nil, err
	}
	moved := func(target string) string { return movedPath(c.checkout, p.checkout, target) }
	versions, err := prepareVersions(ctx, p.checkout, filepath.Join(home, "versions"), c.report.Base, c.changes, moved)
	if err != nil {
		return nil, nil, err
	}
	if old && c.script {
		if err := removeBuildOutput(ctx, p.checkout); err != nil {
			return nil, nil, err
		}
	}
	if old {
		if err := c.removeGenerated(ctx, p.checkout, bare); err != nil {
			return nil, nil, err
		}
	}
	if old {
		if err := versions.put(func(string) content { return content{version: oldVersion} }); err != nil {
			return nil, nil, err
		}
	}
	c.keepStart(kind, home, versions)
	return c.workspaceAt(home), versions, nil
}

// startingState names one state in which runs start.
type startingState struct{ old, bare, script bool }

type keptState struct {
	home     string
	versions *versions
}

// keepStart keeps an untouched clone, so later runs in the same state neither
// copy the project nor ask Git again. Without cheap clones they do both.
func (c *comparison) keepStart(kind startingState, home string, versions *versions) {
	kept := filepath.Join(c.private.home, c.startPrefix+"start-"+strconv.Itoa(len(c.starts)))
	if cloneDirectory(home, kept) != nil {
		return
	}
	if c.starts == nil {
		c.starts = map[startingState]keptState{}
	}
	c.starts[kind] = keptState{home: kept, versions: versions.copy()}
}

// workspaceAt is the same for every run, because they all have the same path.
func (c *comparison) workspaceAt(home string) *workspace {
	if c.space == nil {
		tree := filepath.Join(home, "tree")
		directory := filepath.Join(tree, c.below)
		c.space = &workspace{directory: directory, home: home, command: movedText(c.checkout, tree, c.report.Command), environment: copyEnvironment(os.Environ(), c.checkout, tree, directory), links: c.links}
	}
	space := *c.space
	space.environment = slices.Clone(space.environment)
	return &space
}
