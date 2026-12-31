package challengerun

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/testresult"
)

// ErrNoHandoff means that the rule of a failure offers no handoff at all.
var ErrNoHandoff = errors.New("which does not allow a handoff")

// HandoffOptions asks about one outstanding rule. Contradicts and Quote report a test that
// asks for something else than the task.
type HandoffOptions struct {
	Repo, Rule, Contradicts, Quote string
	SessionID                      string
	// Flaky repeats a test that can pass and fail. NotRun asks why the tests did not run.
	Flaky, NotRun, Environment bool
	Budget                     time.Duration
}

// Handoff checks one outstanding rule. No agent-supplied command or
// alternative revision can become the source of the decision.
func Handoff(ctx context.Context, o HandoffOptions) (string, error) {
	before, state, err := agentsession.CaptureHandoffState(o.Repo, o.SessionID)
	if err != nil {
		return "", err
	}
	root := before.RepoRoot
	id := before.SessionID
	if id == "" || id != state.SessionID || before.EvidenceOverflow || !before.WorktreeTrusted || !before.SessionReportTrusted {
		return "", errors.New("need an active session with verified evidence and content")
	}
	selected, command, err := outstandingRule(root, before.Inputs, o.Rule)
	if err != nil {
		return "", err
	}
	prompts, err := state.TaskPrompts()
	if err != nil {
		return "", err
	}
	if o.Contradicts != "" && !prompts.ContainsQuote(o.Quote) {
		return "", fmt.Errorf("%s: quotation unverified, quote only words that stand together in one user prompt, at least four", testresult.Display(o.Contradicts))
	}
	work, err := agentsession.CaptureWorkContent(root)
	if err != nil {
		return "", err
	}
	digest, err := work.State().Digest()
	if err != nil {
		return "", err
	}
	h := agentsession.Handoff{Asked: agentsession.AskedOlder, RuleDigest: selected.HandoffDigest, Command: command, Content: digest}
	if o.Contradicts != "" {
		h.Asked = agentsession.AskedConflict(o.Contradicts, o.Quote)
	} else if o.Flaky {
		h.Asked = agentsession.AskedFlaky
	} else if o.NotRun {
		h.Asked = agentsession.AskedNotRun
	} else if o.Environment {
		h.Asked = agentsession.AskedEnvironment
	}
	start, known := state.Baseline()
	if known {
		if h.Start, err = start.Digest(); err != nil {
			return "", err
		}
	}
	save := func(reason string) error {
		if h.Start == "" {
			return nil
		}
		failure := h
		failure.Completed, failure.Refusal = time.Now().UTC(), reason
		return agentsession.SaveHandoff(root, id, selected.RuleID, failure)
	}
	// Runner output belongs only in the live answer. A diagnostic can
	// contain credentials, so the session stores just the finding.
	refuse := func(reason string, live ...string) error {
		if err := save(reason); err != nil {
			return fmt.Errorf("%s (save refusal: %w)", reason, err)
		}
		return errors.New(reason + strings.Join(live, ""))
	}
	if h.Asked == agentsession.AskedOlder && known {
		// A record of the same run costs nothing. It can only refute.
		passed, found, err := agentsession.PassedAt(root, start, command)
		if err != nil {
			return "", err
		}
		if found {
			return "", refuse(fmt.Sprintf("Recorded result: `%s` passed at %s on the state you started from. The cause of the current failure is unknown", testresult.Display(command), passed.Local().Format("15:04")))
		}
	}
	r, err := Failures(ctx, FailureOptions{Repo: root, Command: runtime.RunnableCommand(root, command), sessionStart: &start, checkEdits: true, conflict: o.Contradicts, decide: true, Flaky: o.Flaky, onlyNow: o.NotRun, Budget: o.Budget})
	if slow := (*TimeError)(nil); errors.As(err, &slow) || err == nil && slices.Contains(r.Gaps, timeLimitReached) {
		if slow == nil {
			slow = &TimeError{Needed: neededBudget(2 * cmp.Or(o.Budget, DefaultBudget))}
		}
		if err := save(slow.Error()); err != nil {
			return "", fmt.Errorf("%w (save refusal: %w)", slow, err)
		}
		return "", slow
	}
	if err != nil {
		return "", err
	}
	if r.Stopped != "" {
		return "", refuse(fmt.Sprintf("`%s` stops before the first test", testresult.Display(command)), ": "+r.Stopped)
	}
	if o.NotRun {
		return "", refuse(ranHere(r, command, selected.FailedCommand != ""))
	}
	if len(r.Gaps) > 0 {
		return "", refuse("incomplete evidence", ": "+testresult.Display(r.Gaps[0]))
	}
	if h.Start == "" || r.BaseDigest != h.Start {
		return "", errors.New("no reproducible failure with a verified session baseline")
	}
	if len(r.Tests) == 0 {
		if selected.FailedCommand == "" {
			return "", refuse(fmt.Sprintf("the tests pass here. Run `%s` once yourself, because only that counts", testresult.Display(command)))
		}
		if o.Flaky {
			return "", refuse(fmt.Sprintf("the tests passed this time. Run `%s` again, because only that counts", testresult.Display(command)))
		}
		return "", errors.New("no reproducible failure with a verified session baseline")
	}
	h.Gaps = slices.Clone(r.Unmeasured)
	for _, path := range r.changedTests {
		if !slices.Contains(h.Gaps, path) {
			h.Gaps = append(h.Gaps, path)
		}
	}
	var points []string
	found := false
	for _, row := range r.Tests {
		name := testresult.Display(row.ID)
		if row.edited {
			return "", refuse(name + ": failing test changed")
		}
		p := agentsession.OpenPoint{Test: row.ID}
		switch {
		case row.ID == r.conflict:
			found, p.Conflict = true, true
		case !row.old():
			earlier, now := testresult.Headlines(row.PreviousMessage, row.Message)
			detail := ""
			if earlier != "" {
				detail += ". Earlier: " + earlier
			}
			if now != "" {
				detail += ". Now: " + now
			}
			return "", refuse(name+": "+row.Reason, detail)
		case prompts.NamesTest(row.ID):
			return "", refuse(name + ": failed before too, but the user named this test, so it is part of the task. Repair it, or report what stands in the way and end with it open as not finished")
		case row.Entry == "entered":
			return "", refuse(name + ": enters " + testresult.Display(row.Observation))
		case row.Entry == "not_seen":
			p.Observation = row.Observation
		default:
			p.Observation = "entry unknown: " + row.Observation
		}
		if row.Repeats != nil && !p.Conflict {
			p.Flaky = row.Repeats.Text()
		}
		h.Points = append(h.Points, p)
		points = append(points, row.ID)
	}
	for _, name := range selected.FailedIDs {
		if !slices.Contains(points, name) {
			return "", refuse(testresult.Display(name) + ": previously reported failure missing from the replay")
		}
	}
	if o.Contradicts != "" && !found {
		return "", fmt.Errorf("%s: no such failing test, use its full name", testresult.Display(o.Contradicts))
	}
	after, err := agentsession.RecaptureCompletionState(before)
	if err != nil {
		return "", err
	}
	if moved := before.Moved(after); moved != "" {
		return "", fmt.Errorf("%s changed during the comparison", moved)
	}
	h.Completed = time.Now().UTC()
	if err := agentsession.SaveHandoff(root, id, selected.RuleID, h); err != nil {
		return "", err
	}
	detail := agentsession.OpenDetail(root, id, selected)
	if detail == "" {
		return "", errors.New("handoff no longer matches the current session")
	}
	return detail, nil
}

// ranHere answers the reason that the tests could not run.
func ranHere(r FailureReport, command string, tried bool) string {
	if len(r.Tests) == 0 && len(r.Gaps) > 0 {
		return fmt.Sprintf("cannot tell whether a test of `%s` ran: %s", testresult.Display(command), testresult.Display(r.Gaps[0]))
	}
	text := fmt.Sprintf("`%s` runs here", testresult.Display(command))
	if !tried {
		text += ", and no run of it is recorded for this content"
	}
	switch {
	case len(r.Tests) > 0:
		text += ". " + testresult.Display(r.Tests[0].ID) + " fails"
		if more := len(r.Tests) - 1; more > 0 {
			text += fmt.Sprintf(" and %d more", more)
		}
	default:
		text += ". The tests pass. Run it once yourself, because only that counts"
	}
	return text
}

// outstandingRule finds the one rule that is asked about and its command. Agents often cut
// the output of a test or run a part, and then no failure of the required command is
// recorded. The comparison runs it on both states anyway, so it needs no record.
func outstandingRule(root string, inputs runtime.ExecutionInputs, rule string) (runtime.Violation, string, error) {
	report, err := runtime.CheckRepoPolicy(root, inputs)
	if err != nil {
		return runtime.Violation{}, "", err
	}
	var failed, open []runtime.Violation
	refused := ""
	for _, v := range report.Violations {
		switch {
		case !v.IsBlocking() || rule != "" && v.RuleID != rule:
		case v.HandoffDigest == "":
			if v.FailedCommand != "" && refused == "" {
				refused = v.RuleID
			}
		case v.FailedCommand != "":
			failed = append(failed, v)
		case len(v.RequiredCommands) > 0:
			open = append(open, v)
		}
	}
	if len(failed) == 0 {
		failed = open
	}
	switch {
	case len(failed) > 1:
		return runtime.Violation{}, "", errors.New("several test commands failed, select one with --rule")
	case len(failed) == 1:
		if command := failed[0].FailedCommand; command != "" {
			return failed[0], command, nil
		}
		return failed[0], failed[0].RequiredCommands[0], nil
	case refused != "":
		return runtime.Violation{}, "", fmt.Errorf("the failed command belongs to rule %s, %w (handoff: true in .reconc.yml, a decision of the user)", refused, ErrNoHandoff)
	}
	return runtime.Violation{}, "", errors.New("no open rule with handoff: true asks for a test on the current content")
}

// Changed test files stay visible even when the failing function is intact.
func (c *comparison) checkTests(ctx context.Context, space *workspace, versions *versions) error {
	for _, path := range versions.paths {
		if challenge.GroupOf(path) == challenge.Tests {
			c.report.changedTests = append(c.report.changedTests, path)
		}
	}
	files, err := versions.pairs("go")
	if err != nil {
		return err
	}
	pairs, _ := goPairs(files)
	moves := movesOf(pairs)
	for _, pair := range pairs {
		if !strings.HasSuffix(pair.path, "_test.go") {
			continue
		}
		for _, name := range changedGoTests(pair, &moves) {
			for i := range c.report.Tests {
				row := &c.report.Tests[i]
				pkg, test, _ := strings.Cut(row.ID, "::")
				_, method, suite := strings.Cut(name, ".")
				if parts := strings.Split(test, "/"); (name == parts[0] || suite && slices.Contains(parts[1:], method)) && space.inPackage(pair.path, pkg) {
					row.edited = true
				}
			}
		}
	}
	if c.script {
		return c.checkScriptTests(ctx, space, versions)
	}
	files, err = versions.pairs("python")
	if err != nil || len(files) == 0 {
		return err
	}
	shape, usable, err := space.reshapePython(ctx, files)
	if err != nil {
		return err
	}
	for _, pair := range files {
		for i := range c.report.Tests {
			row := &c.report.Tests[i]
			path, test, _ := strings.Cut(row.ID, "::")
			test, _, _ = strings.Cut(test, "[")
			if (pair.path == path || strings.HasSuffix(pair.path, "/"+path)) && (!usable || !pair.hasOld || slices.Contains(shape.tests[pair.path], test)) {
				row.edited = true
			}
		}
	}
	return nil
}
