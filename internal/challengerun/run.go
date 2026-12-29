// Package challengerun runs a challenge on a repository: it chooses the rule
// and the base, makes the private copy, and executes the test command there.
// The rules of the procedure are in package challenge.
package challengerun

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/workstate"
)

const (
	// DefaultBudget limits one challenge.
	DefaultBudget = 5 * time.Minute
	// maxProofHeads bounds the Git comparisons spent on results from other
	// commits.
	maxProofHeads = 4
	maxSourceFile = 16 << 20
)

// errBudgetEnded marks a run that the budget stopped.
var errBudgetEnded = errors.New("the budget ended")

// Options is one request.
type Options struct {
	Repo string
	// RuleID is needed only when several test rules cover the change.
	RuleID string
	// Base is a revision, or "" for the automatic choice.
	Base   string
	Budget time.Duration
	// Build replaces the derived build checks.
	Build string
	// Detail asks for the answer per changed line.
	Detail bool
	// Refresh runs again even if a receipt answers the question.
	Refresh bool
	// Announce receives one line before the first run.
	Announce func(string)
}

// Report is the answer to one request.
type Report struct {
	challenge.Receipt
	// Reused is true when an earlier receipt answered.
	Reused bool `json:"reused"`
	// Explanation says more about an inconclusive result.
	Explanation string `json:"explanation,omitempty"`
}

// subject is one rule with the change it covers.
type subject struct {
	root   string
	work   agentsession.WorkContent
	rule   policy.Rule
	digest string
	base   Base
	code   []changedFile
	tests  []changedFile
	build  []changedFile
	groups challenge.FileGroups
	change challenge.Change
	// relevant narrows paths to those the rule covers.
	relevant func([]string) ([]string, error)
	// named narrows paths to those the rule calls tests.
	named func([]string) ([]string, error)
}

// Run answers whether the tests of one rule depend on the change.
func Run(ctx context.Context, options Options) (Report, error) {
	subjects, err := resolve(ctx, options)
	if err != nil {
		return Report{}, err
	}
	subject, err := selectSubject(subjects, options.RuleID)
	if err != nil {
		return Report{}, err
	}
	if subject.change.CodeFiles == 0 {
		// The answer is stored as well, or a rule that asks for a challenge
		// would keep asking after a change was taken back by hand.
		now := time.Now().UTC()
		none := challenge.Cell{Outcome: challenge.NotRun}
		answer, _ := subject.question(runtime.RunnableCommand(subject.root, subject.rule.Commands[0]), options)
		answer.StartedAt, answer.CompletedAt = now, now
		answer.Cells = challenge.Cells{OldOld: none, OldNew: none, NewOld: none, NewNew: none}
		answer.Result, answer.Canary, answer.Also = challenge.NoCodeChange, challenge.CanaryNotRun, []challenge.Result{}
		receipt, err := challenge.Store(answer)
		return Report{Receipt: receipt}, err
	}
	proof, err := subject.provenRun()
	command := runtime.RunnableCommand(subject.root, proof.Command)
	if err != nil {
		// Several runs together can prove a rule that covers dependents. The
		// first run in the copy shows whether their tests are green.
		if command = runtime.WorkspaceTestCommand(subject.root, subject.rule, slices.Concat(subject.groups.Code, subject.groups.Mixed, subject.groups.Tests)); command == "" {
			return Report{}, err
		}
	}
	question, checks := subject.question(command, options)
	receipt, found, err := subject.receipt(question, time.Now())
	if err != nil {
		return Report{}, err
	}
	if found {
		if !options.Refresh && receipt.Result != challenge.Inconclusive {
			return Report{Receipt: receipt, Reused: true}, nil
		}
		question.Detailed = question.Detailed || receipt.Detailed
	}
	return subject.examine(ctx, options, question, checks, proof.CompletedAt.Sub(proof.StartedAt))
}

// Current returns the valid receipts of the repository, one per rule.
func Current(ctx context.Context, root string) ([]challenge.Receipt, error) {
	stored, err := challenge.Load(root, time.Now())
	if err != nil || len(stored) == 0 {
		return nil, err
	}
	subjects, err := resolve(ctx, Options{Repo: root})
	if err != nil {
		return nil, err
	}
	var current []challenge.Receipt
	for _, subject := range subjects {
		receipt, found, err := subject.receipt(challenge.Receipt{}, time.Now())
		if err != nil {
			return nil, err
		}
		if found {
			current = append(current, receipt)
		}
	}
	return current, nil
}

func resolve(ctx context.Context, options Options) ([]subject, error) {
	discovery, err := ingest.DiscoverPolicyRepo(options.Repo)
	if err != nil {
		return nil, err
	}
	if !discovery.Discovered {
		return nil, errors.New("no policy found; run `reconc init` first")
	}
	root, err := agentsession.ResolveRepoRoot(discovery.RepoRoot)
	if err != nil {
		return nil, err
	}
	evaluator, _, err := runtime.NewEvaluator().CurrentCompiledPolicyEvaluator(root)
	if err != nil {
		return nil, err
	}
	rules := evaluator.CommandSuccessRules()
	if len(rules) == 0 {
		return nil, errors.New("the policy has no require_command_success rule, so no test command is known; `reconc init --tests \"<command>\"` adds one")
	}
	if options.RuleID != "" {
		rules = slices.DeleteFunc(rules, func(rule policy.Rule) bool { return rule.ID != options.RuleID })
		if len(rules) == 0 {
			return nil, fmt.Errorf("no require_command_success rule is named %q", options.RuleID)
		}
	}
	work, err := agentsession.CaptureWorkContent(root)
	if err != nil {
		return nil, err
	}
	startHead := ""
	if options.Base == "" {
		// Without a readable session the next source decides.
		startHead, _ = agentsession.ActiveSessionStartHead(root)
	}
	changes := map[string][]changedFile{}
	subjects := make([]subject, 0, len(rules))
	for _, rule := range rules {
		digest, err := runtime.CommandRuleDigest(rule)
		if err != nil {
			return nil, err
		}
		subject := subject{root: root, work: work, rule: rule, digest: digest}
		subject.named = func(paths []string) ([]string, error) { return evaluator.RuleTestPaths(rule, paths) }
		subject.relevant = func(paths []string) ([]string, error) { return evaluator.CommandRulePaths(rule, paths) }
		subject.base, err = chooseBase(ctx, baseQuestion{
			root: root, explicit: options.Base, startHead: startHead, head: work.State().Head,
			changedSinceHead: func() (bool, error) {
				paths := make([]string, 0, len(work.State().Paths))
				for path := range work.State().Paths {
					paths = append(paths, path)
				}
				relevant, err := subject.relevant(paths)
				return len(relevant) > 0, err
			},
		})
		if err != nil {
			return nil, err
		}
		changed, known := changes[subject.base.Commit]
		if !known {
			if changed, err = changedFiles(ctx, root, subject.base.Commit); err != nil {
				return nil, err
			}
			findRustTests(ctx, root, subject.base.Commit, changed)
			changes[subject.base.Commit] = changed
		}
		if err := subject.sort(changed); err != nil {
			return nil, err
		}
		subjects = append(subjects, subject)
	}
	return subjects, nil
}

func selectSubject(subjects []subject, ruleID string) (subject, error) {
	covering := slices.DeleteFunc(slices.Clone(subjects), func(subject subject) bool { return subject.change.CodeFiles == 0 })
	switch {
	case len(covering) == 0:
		return subjects[0], nil
	case len(covering) == 1:
		return covering[0], nil
	}
	ids := make([]string, len(covering))
	for index, subject := range covering {
		ids[index] = subject.rule.ID
	}
	return subject{}, fmt.Errorf("several test rules cover this change; name one with --rule: %s", strings.Join(ids, ", "))
}

// sort gives every changed file its role.
func (subject *subject) sort(changed []changedFile) error {
	paths, err := subject.relevant(pathsOf(changed))
	if err != nil {
		return err
	}
	covered := make(map[string]bool, len(paths))
	for _, path := range paths {
		covered[path] = true
	}
	tests, err := subject.named(paths)
	if err != nil {
		return err
	}
	uncoveredManifests := 0
	for _, file := range changed {
		if !covered[file.path] && challenge.VendorManifest(file.path) {
			uncoveredManifests++
		}
	}
	subject.groups = challenge.FileGroups{Code: []string{}, Tests: []string{}, Mixed: []string{}, Support: []string{}, OutsideRule: len(changed) - len(paths) - uncoveredManifests}
	for _, file := range changed {
		// The vendor list follows go.mod, also where no rule names it.
		if !covered[file.path] && !challenge.VendorManifest(file.path) {
			continue
		}
		present := subject.present(file.path)
		group := challenge.Tests
		if !slices.Contains(tests, file.path) {
			group = file.group()
		}
		switch group {
		case challenge.Tests:
			subject.tests = append(subject.tests, file)
			subject.groups.Tests = append(subject.groups.Tests, file.path)
			if file.inBase {
				subject.change.EditedTests = append(subject.change.EditedTests, file.path)
			}
			continue
		case challenge.Support:
			if challenge.BuildInput(file.path) {
				subject.build = append(subject.build, file)
				subject.groups.Build = append(subject.groups.Build, file.path)
				subject.change.BuildChanged = true
				continue
			}
			subject.groups.Support = append(subject.groups.Support, file.path)
			continue
		case challenge.Documentation:
			continue
		case challenge.Mixed:
			subject.groups.Mixed = append(subject.groups.Mixed, file.path)
			subject.change.Mixed = true
		default:
			subject.groups.Code = append(subject.groups.Code, file.path)
		}
		subject.code = append(subject.code, file)
		subject.change.CodeFiles++
		if present {
			subject.change.PresentCodeFiles++
		}
	}
	return nil
}

func (subject *subject) present(path string) bool {
	_, err := os.Lstat(filepath.Join(subject.root, filepath.FromSlash(path)))
	return err == nil
}

func (file changedFile) group() challenge.Group {
	switch {
	case file.submodule:
		return challenge.Support
	case file.rustTests:
		return challenge.Mixed
	}
	return challenge.GroupOf(file.path)
}

// provenRun returns the latest result of the rule's command if it passed on
// the present content.
func (subject *subject) provenRun() (commandreceipt.WorktreeProof, error) {
	proofs, err := commandproof.LoadWorktreeProofs(subject.root, time.Now())
	if err != nil {
		return commandreceipt.WorktreeProof{}, err
	}
	hint := ""
	if len(subject.rule.Commands) > 0 {
		hint = "; run `" + subject.rule.Commands[0] + "` first, for example with `reconc exec -- " + subject.rule.Commands[0] + "`"
		if strings.ContainsAny(subject.rule.Commands[0], "&|;<>$`\"'") {
			hint = "; run `" + subject.rule.Commands[0] + "` first with `reconc exec --shell -- \"<command>\"`"
		}
	}
	heads := map[string]bool{}
	for _, proof := range slices.Backward(proofs) {
		if !runtime.ProvesCommandRule(subject.root, subject.rule, proof.Command) {
			continue
		}
		if head := proof.State.Head; head != subject.work.State().Head && !heads[head] {
			if len(heads) == maxProofHeads {
				continue
			}
			heads[head] = true
		}
		same, err := subject.sameContent(proof.State, proof.ChangedDuringRun)
		if err != nil || !same {
			continue
		}
		if proof.Outcome != runtime.CommandOutcomeSuccess {
			return proof, fmt.Errorf("the latest run of `%s` failed on this content, so there is no green result to challenge", proof.Command)
		}
		return proof, nil
	}
	return commandreceipt.WorktreeProof{}, errors.New("no passing test run is recorded for this content" + hint)
}

// sameContent reports whether nothing the rule covers changed since recorded.
func (subject *subject) sameContent(recorded workstate.State, during []string) (bool, error) {
	changed, err := subject.work.ChangedSince(recorded)
	if err != nil {
		return false, err
	}
	relevant, err := subject.relevant(append(changed, during...))
	return len(relevant) == 0, err
}

// Derive the build plan once, before looking up an answer. Only the copy's
// execution paths change. The receipt always identifies the original command.
func (subject *subject) question(command string, options Options) (challenge.Receipt, []buildCheck) {
	checks := buildChecks(subject.root, command, options.Build, pathsOf(subject.code))
	var names []string
	var codes []int
	for _, check := range checks {
		names = append(names, check.command)
		codes = append(codes, check.failure)
	}
	return challenge.Receipt{
		RepoRoot: subject.root, Base: subject.base.Commit, BaseSource: subject.base.Source, State: subject.work.State(),
		RuleID: subject.rule.ID, RuleDigest: subject.digest, Command: command, Files: subject.groups,
		Procedure: challenge.ProcedureRevision, CustomBuild: options.Build != "", Detailed: options.Detail,
		BuildCheck: strings.Join(names, " && "), BuildFailureCodes: codes,
	}, checks
}

// An empty command selects the latest answer eligible for completion.
func (subject *subject) receipt(question challenge.Receipt, now time.Time) (challenge.Receipt, bool, error) {
	stored, err := challenge.Load(subject.root, now)
	if err != nil {
		return challenge.Receipt{}, false, err
	}
	for _, receipt := range stored {
		if receipt.RuleID != subject.rule.ID || receipt.RuleDigest != subject.digest || receipt.Base != subject.base.Commit {
			continue
		}
		if question.Command == "" {
			start := ""
			if subject.base.Source == challenge.SessionStart {
				start = subject.base.Commit
			}
			if !receipt.AnswersSince(start, subject.work.State().Head) {
				continue
			}
		} else if receipt.Procedure != question.Procedure || receipt.BaseSource != question.BaseSource ||
			receipt.Command != question.Command || receipt.CustomBuild != question.CustomBuild ||
			receipt.BuildCheck != question.BuildCheck || !slices.Equal(receipt.BuildFailureCodes, question.BuildFailureCodes) ||
			question.Detailed && !receipt.Detailed {
			continue
		}
		if same, err := subject.sameContent(receipt.State, nil); err == nil && same {
			return receipt, true, nil
		}
	}
	return challenge.Receipt{}, false, nil
}

func (subject *subject) examine(ctx context.Context, options Options, question challenge.Receipt, checks []buildCheck, recorded time.Duration) (Report, error) {
	budget := options.Budget
	if budget <= 0 {
		budget = DefaultBudget
	}
	report := Report{Receipt: question}
	report.StartedAt = time.Now().UTC()
	if options.Announce != nil {
		runs := 4
		if len(subject.change.EditedTests) > 0 {
			runs = 5
		}
		last := ""
		if recorded > 0 {
			last = "last run " + recorded.Round(100*time.Millisecond).String() + ", "
		}
		options.Announce(fmt.Sprintf("running `%s` about %d times in a private copy (%sbudget %s)", report.Command, runs, last, budget))
	}
	statement, err := subject.inCopy(ctx, budget, checks, &report)
	if ctx.Err() != nil {
		return Report{}, errors.New("interrupted; nothing was recorded")
	}
	if err != nil {
		switch {
		case errors.Is(err, errBudgetEnded):
			statement = inconclusive(challenge.BudgetReached)
		case errors.Is(err, errCopyUnavailable):
			statement = inconclusive(challenge.CopyUnavailable)
		default:
			return Report{}, err
		}
		report.Explanation = err.Error()
	}
	after, err := agentsession.CaptureWorkContent(subject.root)
	if err != nil {
		return Report{}, err
	}
	if report.Interfering, err = after.ChangedSince(subject.work.State()); err != nil {
		return Report{}, err
	}
	// Other files say nothing about the content that was judged. They are named,
	// because a test may have left the copy.
	covered, err := subject.relevant(report.Interfering)
	if err != nil {
		return Report{}, err
	}
	if len(covered) > 0 {
		statement.Result, statement.Reason, statement.Also = challenge.Inconclusive, challenge.RepositoryChanged, nil
	}
	report.Result, report.Also, report.Reason = statement.Result, append([]challenge.Result{}, statement.Also...), statement.Reason
	report.Cells, report.Canary, report.Unclassified = statement.Cells, statement.Canary, statement.Unclassified
	report.Detail, report.OldTestsNotBuilding, report.OldBehavior = statement.Detail, statement.OldTestsNotBuilding, statement.OldBehavior
	report.CompletedAt = time.Now().UTC()
	keep, err := subject.replaces(report.Receipt, budget)
	if err != nil {
		return Report{}, err
	}
	if keep != "" {
		report.Explanation = strings.TrimPrefix(report.Explanation+"; "+keep, "; ")
		report.Receipt, err = report.Seal()
		return report, err
	}
	report.Receipt, err = challenge.Store(report.Receipt)
	return report, err
}

// replaces says why an answer is not recorded, or "" if it is. An answer
// without a finding must not remove one, and a budget below the default must
// not stand for a challenge that could not decide.
func (subject *subject) replaces(receipt challenge.Receipt, budget time.Duration) (string, error) {
	if receipt.Result != challenge.Inconclusive {
		return "", nil
	}
	if receipt.Reason == challenge.BudgetReached && budget < DefaultBudget {
		return "not recorded, because the budget was below the default of " + DefaultBudget.String(), nil
	}
	if receipt.Reason == challenge.RepositoryChanged {
		return "not recorded, because the files changed", nil
	}
	// The same question with less detail has the same answer, and a completion
	// reads the latest one for whichever question it was.
	same := receipt
	same.Detailed = false
	for _, question := range []challenge.Receipt{same, {}} {
		earlier, found, err := subject.receipt(question, time.Now())
		if err != nil {
			return "", err
		}
		if found && earlier.Result != challenge.Inconclusive {
			return "the earlier result " + string(earlier.Result) + " for this content stays", nil
		}
	}
	return "", nil
}

func inconclusive(reason challenge.Reason) challenge.Statement {
	none := challenge.Cell{Outcome: challenge.NotRun}
	return challenge.Statement{Result: challenge.Inconclusive, Reason: reason, Canary: challenge.CanaryNotRun,
		Cells: challenge.Cells{OldOld: none, OldNew: none, NewOld: none, NewNew: none}}
}

// inCopy makes the private copy, runs the procedure in it and removes it.
// The budget starts when no other challenge of the repository is running.
func (subject *subject) inCopy(ctx context.Context, budget time.Duration, checks []buildCheck, report *Report) (statement challenge.Statement, resultErr error) {
	checkout, err := git(ctx, subject.root, "rev-parse", "--show-toplevel")
	if err != nil {
		return statement, err
	}
	checkout = strings.TrimSuffix(checkout, "\n")
	below, err := filepath.Rel(checkout, subject.root)
	if err != nil || !filepath.IsLocal(below) {
		return statement, fmt.Errorf("%w: the policy is outside of its Git checkout", errCopyUnavailable)
	}
	private, err := openCopy(ctx, subject.root)
	if err != nil {
		return statement, err
	}
	defer func() { resultErr = errors.Join(resultErr, private.close()) }()
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer func() {
		if resultErr != nil && ctx.Err() != nil {
			resultErr = fmt.Errorf("%w: %w", errBudgetEnded, resultErr)
		}
		cancel()
	}()
	if err := private.fill(ctx, checkout); err != nil {
		return statement, err
	}
	directory := filepath.Join(private.checkout, below)
	copied, err := agentsession.CaptureWorkContent(directory)
	if err != nil {
		return statement, fmt.Errorf("%w: %w", errCopyUnavailable, err)
	}
	different, err := copied.ChangedSince(subject.work.State())
	if err != nil {
		return statement, fmt.Errorf("%w: %w", errCopyUnavailable, err)
	}
	// A filter such as Git LFS that is set up outside of the repository makes
	// equal files look different to Git here.
	different = slices.DeleteFunc(different, func(path string) bool {
		return sameFile(filepath.Join(subject.root, filepath.FromSlash(path)), filepath.Join(directory, filepath.FromSlash(path)))
	})
	if len(different) > 0 {
		// An edit during the copy is found again by the comparison at the end.
		return statement, fmt.Errorf("%w: %s differs from the original", errCopyUnavailable, different[0])
	}
	present := slices.Collect(maps.Keys(subject.work.State().Paths))
	for index := range present {
		present[index] = path.Join(filepath.ToSlash(below), present[index])
	}
	if err := private.moveLinks(ctx, checkout, present); err != nil {
		return statement, fmt.Errorf("%w: %w", errCopyUnavailable, err)
	}
	moved := func(target string) string { return movedPath(checkout, private.checkout, target) }
	space := &workspace{
		directory: directory, command: movedText(checkout, private.checkout, report.Command),
		environment: copyEnvironment(os.Environ(), checkout, private.checkout, directory),
		checks:      checks, home: private.home, links: openLinks(private.home),
	}
	for index := range space.checks {
		space.checks[index].command = movedText(checkout, private.checkout, space.checks[index].command)
		space.checks[index].tests = movedText(checkout, private.checkout, space.checks[index].tests)
	}
	if space.code, err = prepareVersions(ctx, directory, filepath.Join(private.home, "code"), subject.base.Commit, subject.code, moved); err != nil {
		return statement, err
	}
	if space.tests, err = prepareVersions(ctx, directory, filepath.Join(private.home, "tests"), subject.base.Commit, subject.tests, moved); err != nil {
		return statement, err
	}
	if subject.change.BuildChanged {
		// Looking back must not trigger installation of older dependencies.
		for _, setting := range [][2]string{
			{"GOPROXY", "off"}, {"GONOPROXY", "none"},
			{"CARGO_NET_OFFLINE", "true"}, {"PIP_NO_INDEX", "1"}, {"UV_OFFLINE", "1"},
			{"npm_config_offline", "true"}, {"YARN_ENABLE_NETWORK", "0"},
		} {
			space.environment = setVariable(space.environment, setting[0], setting[1])
		}
		space.build, err = prepareVersions(ctx, directory, filepath.Join(private.home, "build"), subject.base.Commit, subject.build, moved)
		if err != nil {
			return statement, err
		}
	}
	for _, file := range subject.build {
		if !subject.present(file.path) {
			space.code.goneManifests = append(space.code.goneManifests, path.Dir(file.path))
		}
	}
	if space.lines, err = space.code.split(ctx); err != nil {
		return statement, err
	}
	report.ChangedLines = space.lines.total
	change := subject.change
	change.NoCodeLines = space.lines.code == 0
	return challenge.Examine(ctx, change, space, report.Detailed)
}
