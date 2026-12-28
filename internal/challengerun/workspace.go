package challengerun

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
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
	narrow narrowRun
	// found keeps where the files are that a runner named.
	found map[string]string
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
		environment, limit = labelEnvironment(environment), maxLabelOutput
	} else if arrangement.First {
		environment = extend(extend(environment, "GOFLAGS", "-failfast"), "PYTEST_ADDOPTS", "-x")
	}
	command := space.command
	if arrangement.Narrow {
		command = space.narrow.command
		environment = extend(environment, space.narrow.variable, space.narrow.value)
	}
	space.links.trim()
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
	}
	if !*space.checksPass {
		return false, false, nil
	}
	if err := space.place(arrangement); err != nil {
		return false, false, err
	}
	built, err = space.check(ctx)
	return built, true, err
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

// narrowRun limits a run to known tests. In Go it also names their packages, or
// every other one would be built and linked for nothing.
type narrowRun struct{ command, variable, value string }

// maxNarrowTests bounds the names in one selection.
const maxNarrowTests = 30

var plainTestName = lazyregexp.New(`^\w+$`)

// Narrow limits go test and pytest by name. A selection of the user stays alone,
// because the last one would win.
func (space *workspace) Narrow(failures []string) bool {
	python := usesPytest(space.command)
	if !python && !space.derivedCheck() || python && strings.Contains(space.command, " -k") {
		return false
	}
	var names, packages []string
	for _, failure := range failures {
		parts := strings.Split(failure, "::")
		name := parts[len(parts)-1]
		if python {
			name, _, _ = strings.Cut(name, "[")
		} else {
			name, _, _ = strings.Cut(name, "/")
		}
		if len(parts) < 2 || !plainTestName.MatchString(name) {
			return false
		}
		if len(names) < maxNarrowTests && !slices.Contains(names, name) {
			names = append(names, name)
			if !slices.Contains(packages, parts[0]) {
				packages = append(packages, parts[0])
			}
		}
	}
	if python {
		space.narrow = narrowRun{space.command, "PYTEST_ADDOPTS", "-k '" + strings.Join(names, " or ") + "'"}
		return true
	}
	command, limited := shellcommand.GoTestOf(space.command, packages)
	space.narrow = narrowRun{command, "GOFLAGS", "-run=^(" + strings.Join(names, "|") + ")$"}
	return limited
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
	return append(moved, "PWD="+directory)
}
