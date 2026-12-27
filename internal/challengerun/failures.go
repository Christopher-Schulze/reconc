package challengerun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/testresult"
)

// FailureOptions chooses one test command and a complete earlier revision.
type FailureOptions struct {
	checkEdits                  bool
	conflict                    string
	Repo, Base, RuleID, Command string
	Budget                      time.Duration
}

type FailureRow struct {
	edited          bool
	ID              string           `json:"id"`
	Before          testresult.State `json:"before"`
	Current         testresult.State `json:"current"`
	Match           testresult.Match `json:"match"`
	Reason          string           `json:"reason,omitempty"`
	PreviousMessage string           `json:"previous_message,omitempty"`
	Message         string           `json:"message,omitempty"`
	Entry           string           `json:"entry"`
	Observation     string           `json:"observation"`
}

type FailureReport struct {
	changedTests  []string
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
}

func (r FailureReport) Clear() bool {
	if len(r.Gaps) > 0 || r.Runs == 0 {
		return false
	}
	for _, row := range r.Tests {
		if row.Match != testresult.Same || row.Entry != "not_seen" {
			return false
		}
	}
	return true
}

type comparison struct {
	checkEdits      bool
	conflict        string
	private         *privateCopy
	checkout, below string
	changes         []changedFile
	report          *FailureReport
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
		if len(subject.rule.Commands) != 1 {
			return "", report, errors.New("select one test command with --command")
		}
		report.Command = runtime.RunnableCommand(subject.root, subject.rule.Commands[0])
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
		o.Base, err = agentsession.ActiveSessionStartHead(root)
		if err != nil || o.Base == "" {
			return "", report, errors.New("no session baseline, supply --base REV")
		}
	}
	report.Base = resolveCommit(ctx, root, o.Base)
	if report.Base == "" {
		return "", report, fmt.Errorf("cannot resolve baseline %q", o.Base)
	}
	return root, report, nil
}

// Failures observes the project in fresh private copies. It writes no receipt.
func Failures(ctx context.Context, o FailureOptions) (answer FailureReport, resultErr error) {
	root, report, err := failureTarget(ctx, o)
	if err != nil {
		return report, err
	}
	if o.Budget == 0 {
		o.Budget = DefaultBudget
	}
	ctx, cancel := context.WithTimeout(ctx, o.Budget)
	defer cancel()
	top, err := git(ctx, root, "rev-parse", "--show-toplevel")
	if err != nil {
		return report, err
	}
	c := comparison{checkout: strings.TrimSuffix(top, "\n"), report: &report, checkEdits: o.checkEdits, conflict: o.conflict}
	c.below, err = filepath.Rel(c.checkout, root)
	if err != nil || !filepath.IsLocal(c.below) {
		return report, errors.New("test directory outside checkout")
	}
	c.private, err = openCopy(ctx, root)
	if err != nil {
		return report, err
	}
	defer func() { resultErr = errors.Join(resultErr, c.private.close()) }()
	initial, err := agentsession.CaptureWorkContent(c.checkout)
	if err != nil {
		return report, err
	}
	c.changes, err = changedFiles(ctx, c.checkout, report.Base)
	if err != nil {
		return report, err
	}
	if o.Base == "" && report.Source == challenge.SessionStart {
		start, ok, err := agentsession.ActiveBaseline(root)
		if err != nil {
			return report, err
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
	if ctx.Err() != nil {
		report.Gaps = append(report.Gaps, "comparison time limit reached")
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

func (c *comparison) compare(ctx context.Context) error {
	full, err := c.run(ctx, false, nil, false)
	if err != nil {
		return err
	}
	r := c.report
	r.Gaps = append(r.Gaps, full.report.Gaps...)
	ids := full.report.Failures()
	for _, id := range ids {
		item := full.report.Cases[id]
		r.Tests = append(r.Tests, FailureRow{ID: id, Current: item.State, Before: testresult.Unknown, Match: testresult.CannotTell, Entry: "unknown", Observation: "not measured", Message: item.Diagnostic})
	}
	if len(ids) == 0 || len(r.Gaps) > 0 {
		return nil
	}
	// A conflict concerns a given test on the current solution. The
	// referenced function may not even exist on the starting revision.
	prior := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == c.conflict })
	var runs [4]testresult.Report
	for _, i := range []int{2, 3, 0, 1} {
		selection := ids
		if i < 2 {
			if len(prior) == 0 {
				return nil
			}
			selection = prior
		}
		result, err := c.run(ctx, i < 2, selection, false)
		if err != nil {
			return err
		}
		runs[i] = result.report
		if len(result.report.Gaps) > 0 {
			r.Gaps = append(r.Gaps, result.report.Gaps...)
		}
		if i >= 2 && !slices.Equal(ids, result.report.Failures()) {
			r.Gaps = append(r.Gaps, "selected tests did not reproduce the original failure list")
		}
	}
	for i := range r.Tests {
		row := &r.Tests[i]
		var cases [4]testresult.Case
		for j, run := range runs {
			item, ok := run.Cases[row.ID]
			if !ok {
				item = testresult.Case{ID: row.ID, State: testresult.NotRun}
			}
			cases[j] = item
		}
		row.Before = cases[0].State
		row.PreviousMessage, row.Message = cases[0].Diagnostic, cases[2].Diagnostic
		row.Match = testresult.Compare(cases)
		switch {
		case cases[0].State != cases[1].State || cases[2].State != cases[3].State:
			row.Before = testresult.Unknown
			row.Reason = "unstable test outcome"
		case row.Before == testresult.Passed:
			row.Reason = "passed before"
		case row.Before == testresult.NotRun:
			row.Reason = "test not found on baseline"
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
		if len(r.Gaps) > 0 {
			row.Match = testresult.CannotTell
			row.Reason = "incomplete comparison"
		}
	}
	marked, err := c.run(ctx, false, ids, true)
	if err != nil {
		return err
	}
	r.Unmeasured = append(r.Unmeasured, marked.unmeasured...)
	for i := range r.Tests {
		row := &r.Tests[i]
		probe := marked
		if marked.entered != "" && len(ids) > 1 {
			probe, err = c.run(ctx, false, []string{row.ID}, true)
			if err != nil {
				return err
			}
		}
		switch {
		case probe.entered != "":
			row.Entry = "entered"
			row.Observation = probe.entered
		case probe.count == 0:
			row.Observation = "no changed function measured"
		case len(probe.report.Gaps) > 0:
			row.Observation = probe.report.Gaps[0]
		case probe.report.Cases[row.ID].State != row.Current:
			row.Observation = "marked run did not reproduce the failure"
		default:
			row.Entry = "not_seen"
			row.Observation = fmt.Sprintf("no entry seen in %d changed functions", probe.count)
		}
	}
	return nil
}

// Fresh paths keep a test's writes and temporary files out of every later run.
func (c *comparison) prepare(ctx context.Context, old bool) (*workspace, *versions, error) {
	home, err := os.MkdirTemp(c.private.home, "run-")
	if err != nil {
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
	if old {
		if err := versions.put(func(string) content { return content{version: oldVersion} }); err != nil {
			return nil, nil, err
		}
	}
	directory := filepath.Join(p.checkout, c.below)
	env := copyEnvironment(os.Environ(), c.checkout, p.checkout, directory)
	return &workspace{directory: directory, home: home, command: movedText(c.checkout, p.checkout, c.report.Command), environment: env}, versions, nil
}
