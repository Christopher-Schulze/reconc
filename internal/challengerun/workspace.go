package challengerun

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/processgroup"
	"reconc.dev/reconc/internal/shellcommand"
	"reconc.dev/reconc/internal/testresult"
)

const (
	maxRunOutput = 1 << 20
	// A run that names every test prints several lines for each.
	maxLabelOutput = 16 << 20
	killGrace      = 2 * time.Second
	// A combination may hang where the reported run did not. It gets several
	// times the duration of the first run in the copy, never less than this.
	minimumRunLimit = time.Minute
	runLimitFactor  = 10
)

// workspace implements challenge.Workspace on a private copy.
type workspace struct {
	// directory is the policy root inside the copy.
	directory string
	command   string
	// environment is complete, including PWD.
	environment []string
	code, tests *versions
	build       *versions
	checks      []buildCheck
	// checksPass is nil until the control run on the new state.
	checksPass *bool
	limit      time.Duration
	// first is the duration of the first run.
	first time.Duration
	lines changeLines
	// home is the private directory beside the copy.
	home string
	// labels are the changed tests that a runner can name, by file.
	labels map[string][]string
	links  linkCache
	narrow string
	// pytestCaches are the places where pytest keeps the outcome of a run.
	pytestCaches  []string
	cacheSearches int
	// unseen is true if a passing check says nothing about some changed test.
	unseen bool
	// goTests holds the tests by directory.
	goTests map[string]goTests
	// found keeps where the files are that a runner named.
	found map[string]string
	// calls keeps the tests and hooks of each file that was read.
	calls map[string]scriptCalls
	// shared is the text of the hooks outside of test files, nil until read.
	shared *string
}

func (space *workspace) place(arrangement challenge.Arrangement) error {
	code := func(path string) content {
		if part := arrangement.Without; part != nil && part.Path == path {
			return content{version: partialVersion, part: *part}
		}
		if arrangement.Unreadable == challenge.AllCode || arrangement.Unreadable == path {
			return content{version: unreadableVersion}
		}
		return space.code.contentOf(arrangement.Code, path)
	}
	tests := func(path string) content {
		if arrangement.OldTest == path {
			return content{version: oldVersion}
		}
		return space.tests.contentOf(arrangement.Tests, path)
	}
	if space.build != nil {
		if err := space.build.put(func(path string) content { return space.build.contentOf(arrangement.Build, path) }); err != nil {
			return err
		}
	}
	return errors.Join(space.code.put(code), space.tests.put(tests))
}

func (space *workspace) Test(ctx context.Context, arrangement challenge.Arrangement) (challenge.Run, error) {
	if err := space.place(arrangement); err != nil {
		return challenge.Run{}, err
	}
	run, err := space.test(ctx, arrangement)
	if err == nil && space.limit == 0 {
		space.first = run.Duration
		space.limit = max(minimumRunLimit, runLimitFactor*run.Duration)
	}
	return run, err
}

func (space *workspace) Detail(context.Context) (*challenge.Detail, error) {
	return &challenge.Detail{Parts: space.lines.parts, CodeLines: space.lines.code}, nil
}

func (space *workspace) test(ctx context.Context, arrangement challenge.Arrangement) (challenge.Run, error) {
	labels := arrangement.Labels && len(space.labels) > 0
	// go test cannot know every file and program that a test uses.
	environment, limit := extend(space.environment, "GOFLAGS", "-count=1"), maxRunOutput
	if labels {
		limit = maxLabelOutput
	}
	command := space.command
	if arrangement.Narrow {
		command = space.narrow
	}
	if labels {
		if named, direct := shellcommand.WithTestOptions(command, []string{"-v"}, []string{"-rpfE"}); direct {
			command = named
		} else {
			environment = labelEnvironment(environment)
		}
	} else if arrangement.First {
		if first, direct := shellcommand.WithTestOptions(command, []string{"-failfast"}, []string{"-x"}); direct {
			command = first
		}
	}
	space.links.trim()
	if err := space.forgetLastFailed(); err != nil {
		return challenge.Run{}, err
	}
	result, err := space.executeWith(ctx, command, space.links.use(environment, command), limit)
	run := challenge.Run{Duration: result.duration}
	if err == nil && labels && !result.truncated {
		run.Tests = space.label(result.output)
	}
	switch {
	case err != nil:
		return run, err
	case result.timedOut:
		run.Outcome = challenge.Timeout
	case ranNoTests(space.command, result.exitCode, result.output):
		run.Outcome = challenge.NoTests
	case result.exitCode == 0:
		run.Outcome = challenge.Green
	default:
		run.Outcome = challenge.Red
		run.NoBuild = strings.Contains(result.output, " [build failed]") || strings.Contains(result.output, " [setup failed]")
		if !result.truncated {
			items := testresult.TextFailures(result.output)
			run.Failures = testresult.Names(items)
			if len(items) > 0 {
				run.FirstDiagnostic = testresult.Display(items[0].Diagnostic)
			}
		}
	}
	return run, nil
}

// maxCacheSearches bounds the walks through a copy whose pytest keeps no cache.
const maxCacheSearches = 3

// forgetLastFailed removes the list that --lf and --ff of pytest read. A run must
// not choose its tests by the outcome of another one. The settings of the project
// can ask for it, whatever starts pytest, and they place the cache as well.
func (space *workspace) forgetLastFailed() error {
	python := func(name string) bool { return language(name) == "python" }
	if !usesPytest(space.command) && (space.code == nil || !slices.ContainsFunc(space.code.paths, python) && !slices.ContainsFunc(space.tests.paths, python)) {
		return nil
	}
	if len(space.pytestCaches) == 0 && space.cacheSearches < maxCacheSearches {
		space.cacheSearches++
		if err := filepath.WalkDir(space.root(), func(path string, entry fs.DirEntry, err error) error {
			switch {
			case err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission):
				return err
			case err != nil || !entry.IsDir():
				return nil
			case entry.Name() == ".git" || entry.Name() == "node_modules" || entry.Name() == "site-packages":
				return fs.SkipDir
			case entry.Name() == "cache" && filepath.Base(filepath.Dir(path)) == "v":
				space.pytestCaches = append(space.pytestCaches, path)
				return fs.SkipDir
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, cache := range space.pytestCaches {
		if err := os.Remove(filepath.Join(cache, "lastfailed")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// root is the copy of the whole checkout, where pytest can keep its cache above
// the tests.
func (space *workspace) root() string {
	if tree := filepath.Join(space.home, "tree"); inside(tree, space.directory) {
		return tree
	}
	return space.directory
}

func (space *workspace) Builds(ctx context.Context, arrangement challenge.Arrangement) (built, known bool, err error) {
	if arrangement.Without != nil && space.code.blocked(*arrangement.Without) {
		return false, true, nil
	}
	if len(space.checks) == 0 {
		return false, false, nil
	}
	if space.checksPass == nil {
		if err := space.place(challenge.Arrangement{}); err != nil {
			return false, false, err
		}
		passes, err := space.check(ctx)
		if err != nil {
			return false, false, err
		}
		space.checksPass = &passes
		if passes {
			if space.unseen, err = space.unseenTests(ctx); err != nil {
				return false, false, err
			}
		}
	}
	if !*space.checksPass {
		return false, false, nil
	}
	if err := space.place(arrangement); err != nil {
		return false, false, err
	}
	built, err = space.check(ctx)
	return built, !built || !space.unseen, err
}

// shortSuite is a test run that takes hardly longer than a build check.
const shortSuite = 3 * time.Second

// TestsTellBuild holds for go test: it compiles every package it is asked for
// and names those that fail. A red run without such a name is still checked,
// because a command can hide the output. For a long suite the check comes
// first, or the tests of all other packages would run for nothing.
func (space *workspace) TestsTellBuild(arrangement challenge.Arrangement) bool {
	if arrangement.Without != nil && space.code.blocked(*arrangement.Without) {
		return false
	}
	return space.first > 0 && space.first < shortSuite && len(space.checks) == 1 && space.derivedCheck()
}

// maxNarrowTests bounds the names in one selection.
const maxNarrowTests = 30

var plainTestName = lazyregexp.New(`^\w+$`)

// Narrow limits go test to the packages of these tests. Every package is a
// process of its own, so nothing is missing for the tests in it, and no other one
// is built and linked for nothing. pytest is limited by name, which leaves out the
// tests before. A selection of the user stays alone.
func (space *workspace) Narrow(failures []string) (limited, whole bool) {
	var names, packages []string
	for _, failure := range failures {
		parts := strings.Split(failure, "::")
		if len(parts) < 2 {
			return false, false
		}
		name, _, _ := strings.Cut(parts[len(parts)-1], "[")
		if len(names) < maxNarrowTests && !slices.Contains(names, name) {
			names = append(names, name)
		}
		if !slices.Contains(packages, parts[0]) {
			packages = append(packages, parts[0])
		}
	}
	if usesPytest(space.command) {
		if strings.Contains(space.command, " -k") || slices.ContainsFunc(names, func(name string) bool { return !plainTestName.MatchString(name) }) {
			return false, false
		}
		space.narrow, limited = shellcommand.WithTestOptions(space.command, nil, []string{"-k", strings.Join(names, " or ")})
		return limited, false
	}
	command, limited := shellcommand.GoTestOf(space.command, packages)
	if !limited || !space.derivedCheck() {
		return false, false
	}
	space.narrow = command
	// Whoever tests one package after the other may have packages that need what
	// an earlier one left.
	return true, !space.runsOnePackageAtATime()
}

func (space *workspace) derivedCheck() bool {
	if len(space.checks) != 1 {
		return false
	}
	check, derived := shellcommand.GoBuildCheck(space.command)
	return derived && space.checks[0].command == check
}

func (space *workspace) check(ctx context.Context) (bool, error) {
	for _, check := range space.checks {
		result, err := space.execute(ctx, check.command)
		if err != nil {
			return false, err
		}
		if result.timedOut || check.fails(result.exitCode) {
			return false, nil
		}
	}
	return true, nil
}

type execution struct {
	exitCode int
	duration time.Duration
	timedOut bool
	output   string
	// truncated is true when the output was longer than its limit.
	truncated bool
	// ended says how the process ended if that was no success.
	ended string
	// held is true if another process kept the output open until the wait for it was over.
	held bool
}

func (space *workspace) execute(ctx context.Context, text string) (execution, error) {
	return space.executeWith(ctx, text, space.environment, maxRunOutput)
}

func (space *workspace) executeWith(ctx context.Context, text string, environment []string, limit int) (execution, error) {
	return space.executeCommand(ctx, func(ctx context.Context) *exec.Cmd { return processgroup.ShellCommand(ctx, text) }, environment, limit)
}

func (space *workspace) executeCommand(ctx context.Context, build func(context.Context) *exec.Cmd, environment []string, limit int) (execution, error) {
	cancel := func() {}
	if space.limit > 0 {
		ctx, cancel = context.WithTimeout(ctx, space.limit)
	}
	defer cancel()
	command := build(ctx)
	command.Dir = space.directory
	command.Env = environment
	output, err := boundedexec.NewBuffer(limit)
	if err != nil {
		return execution{}, err
	}
	command.Stdout, command.Stderr = output, output
	started := time.Now()
	runErr, cleanupErr := processgroup.RunOwned(ctx, command, killGrace)
	result := execution{duration: time.Since(started), output: output.String(), timedOut: ctx.Err() != nil, truncated: output.Truncated()}
	if command.Process == nil {
		if result.timedOut {
			return result, nil
		}
		return result, runErr
	}
	if err := errors.Join(cleanupErr, processgroup.End(command.Process.Pid)); err != nil {
		return result, err
	}
	if runErr != nil {
		result.ended, result.held = runErr.Error(), errors.Is(runErr, exec.ErrWaitDelay)
	}
	var exit *exec.ExitError
	if errors.As(runErr, &exit) {
		result.exitCode = exit.ExitCode()
	} else if runErr != nil && !errors.Is(runErr, exec.ErrWaitDelay) && !result.timedOut {
		return result, runErr
	}
	return result, nil
}

// ranNoTests recognizes the runners that say that they executed nothing.
func ranNoTests(command string, exitCode int, output string) bool {
	if exitCode == 5 && strings.Contains(command, "pytest") {
		return true
	}
	if exitCode != 0 || !strings.Contains(command, "go test") {
		return false
	}
	empty := false
	for _, line := range strings.Split(output, "\n") {
		switch line = strings.TrimSpace(line); {
		case strings.HasSuffix(line, "[no test files]"), strings.HasSuffix(line, "[no tests to run]"):
			empty = true
		case strings.HasPrefix(line, "ok "), strings.HasPrefix(line, "ok\t"), strings.HasPrefix(line, "---"):
			return false
		}
	}
	return empty
}

// repositoryVariables bind Git to one repository. Those of a running hook would
// lead back to the original.
var repositoryVariables = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_NAMESPACE",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_QUARANTINE_PATH", "GIT_SHALLOW_FILE", "GIT_GRAFT_FILE", "GIT_REPLACE_REF_BASE", "GIT_NO_REPLACE_OBJECTS"}

// copyEnvironment is the environment of the caller, moved into the copy. A test
// can read all of it, so nothing else changes.
func copyEnvironment(environment []string, original, target, directory string) []string {
	moved := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		name, value, found := strings.Cut(entry, "=")
		if !found || name == "PWD" || name == "OLDPWD" || slices.Contains(repositoryVariables, name) {
			continue
		}
		parts := strings.Split(value, string(os.PathListSeparator))
		for index, part := range parts {
			parts[index] = movedPath(original, target, part)
		}
		moved = append(moved, name+"="+strings.Join(parts, string(os.PathListSeparator)))
	}
	if flags := savedGoFlags(environment); flags != "" {
		moved = append(moved, "GOFLAGS="+flags)
	}
	return append(moved, "PWD="+directory)
}

// savedGoFlags are the flags from go env -w. Go reads them only while GOFLAGS is
// not set, and every run here sets it.
func savedGoFlags(environment []string) string {
	file := ""
	for _, entry := range environment {
		if strings.HasPrefix(entry, "GOFLAGS=") && entry != "GOFLAGS=" {
			return ""
		}
		if name, found := strings.CutPrefix(entry, "GOENV="); found {
			file = name
		}
	}
	if file == "off" {
		return ""
	}
	if file == "" {
		directory, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		file = filepath.Join(directory, "go", "env")
	}
	body, err := boundedio.ReadRegularFile(file, maxSourceFile)
	if err != nil {
		return ""
	}
	flags := ""
	for line := range strings.Lines(string(body)) {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), "GOFLAGS="); found {
			flags = value
		}
	}
	return flags
}
