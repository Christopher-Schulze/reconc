package challengerun

import (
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

// Handoff checks one outstanding rule. No agent-supplied command or
// alternative revision can become the source of the decision.
func Handoff(ctx context.Context, repo, rule, contradicts, quote string) (string, error) {
	before, err := agentsession.CaptureCompletionState(repo)
	if err != nil {
		return "", err
	}
	root := before.RepoRoot
	id, state, err := agentsession.InspectActiveSessionState(root)
	if err != nil {
		return "", err
	}
	if id == "" || id != before.SessionID || before.EvidenceOverflow || !before.WorktreeTrusted || !before.SessionReportTrusted {
		return "", errors.New("need an active session with verified evidence and content")
	}
	report, err := runtime.CheckRepoPolicy(root, before.Inputs)
	if err != nil {
		return "", err
	}
	var selected runtime.Violation
	for _, v := range report.Violations {
		if !v.IsBlocking() || v.HandoffDigest == "" || v.FailedCommand == "" || rule != "" && v.RuleID != rule {
			continue
		}
		if selected.RuleID != "" {
			return "", errors.New("several test commands failed, select one with --rule")
		}
		selected = v
	}
	if selected.RuleID == "" {
		for _, v := range report.Violations {
			if v.IsBlocking() && v.FailedCommand != "" && (rule == "" || v.RuleID == rule) {
				return "", fmt.Errorf("the failed command belongs to rule %s, %w (handoff: true in .reconc.yml, a decision of the user)", v.RuleID, ErrNoHandoff)
			}
		}
		return "", errors.New("no rule with handoff: true has a completed failure on the current content")
	}
	if contradicts != "" && !state.ContainsQuote(quote) {
		return "", fmt.Errorf("%s: quotation unverified, quote only words that stand together in one user prompt, at least four", testresult.Display(contradicts))
	}
	work, err := agentsession.CaptureWorkContent(root)
	if err != nil {
		return "", err
	}
	digest, err := work.State().Digest()
	if err != nil {
		return "", err
	}
	r, err := Failures(ctx, FailureOptions{Repo: root, Command: runtime.RunnableCommand(root, selected.FailedCommand), checkEdits: true, conflict: contradicts})
	if err != nil {
		return "", err
	}
	refuse := func(reason string) error {
		if r.BaseDigest != "" {
			failure := agentsession.Handoff{RuleDigest: selected.HandoffDigest, Command: selected.FailedCommand, Content: digest, Start: r.BaseDigest, Completed: time.Now().UTC(), Refusal: reason}
			if err := agentsession.SaveHandoff(root, id, selected.RuleID, failure); err != nil {
				return fmt.Errorf("%s (save refusal: %w)", reason, err)
			}
		}
		return errors.New(reason)
	}
	if len(r.Gaps) > 0 {
		return "", refuse("incomplete evidence: " + testresult.Display(r.Gaps[0]))
	}
	if len(r.Tests) == 0 || r.BaseDigest == "" {
		return "", errors.New("no reproducible failure with a verified session baseline")
	}
	h := agentsession.Handoff{RuleDigest: selected.HandoffDigest, Command: selected.FailedCommand, Content: digest, Start: r.BaseDigest, Gaps: slices.Clone(r.Unmeasured)}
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
		case row.ID == contradicts:
			found, p.Conflict = true, true
		case row.Match != testresult.Same:
			earlier, now := testresult.Headlines(row.PreviousMessage, row.Message)
			err := refuse(name + ": " + row.Reason)
			if earlier != "" {
				err = fmt.Errorf("%w. Earlier: %s", err, earlier)
			}
			if now != "" {
				err = fmt.Errorf("%w. Now: %s", err, now)
			}
			return "", err
		case state.NamesTest(row.ID):
			return "", refuse(name + ": failed before too, but the user named this test, so it is part of the task. Repair it, or report what stands in the way and end with it open as not finished")
		case row.Entry == "entered":
			return "", refuse(name + ": enters " + testresult.Display(row.Observation))
		case row.Entry == "not_seen":
			p.Observation = row.Observation
		default:
			p.Observation = "entry unknown: " + row.Observation
		}
		h.Points = append(h.Points, p)
		points = append(points, row.ID)
	}
	for _, name := range selected.FailedIDs {
		if !slices.Contains(points, name) {
			return "", refuse(testresult.Display(name) + ": previously reported failure missing from the replay")
		}
	}
	if contradicts != "" && !found {
		return "", fmt.Errorf("%s: no such failing test, use its full name", testresult.Display(contradicts))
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
