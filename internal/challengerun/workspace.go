package challengerun

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/processgroup"
)

const (
	maxRunOutput = 1 << 20
	killGrace    = 2 * time.Second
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
	checks      []buildCheck
	// checksPass is nil until the control run on the new state.
	checksPass *bool
	limit      time.Duration
	lines      changeLines
}

func (space *workspace) place(arrangement challenge.Arrangement) error {
	code := func(path string) content {
		if part := arrangement.Without; part != nil && part.Path == path {
			return content{version: partialVersion, part: *part}
		}
		if arrangement.Unreadable == challenge.AllCode || arrangement.Unreadable == path {
			return content{version: unreadableVersion}
		}
		return contentOf(arrangement.Code)
	}
	tests := func(path string) content {
		if arrangement.OldTest == path {
			return content{version: oldVersion}
		}
		return contentOf(arrangement.Tests)
	}
	return errors.Join(space.code.put(code), space.tests.put(tests))
}

func (space *workspace) Test(ctx context.Context, arrangement challenge.Arrangement) (challenge.Run, error) {
	if err := space.place(arrangement); err != nil {
		return challenge.Run{}, err
	}
	run, err := space.test(ctx)
	if err == nil && space.limit == 0 {
		space.limit = max(minimumRunLimit, runLimitFactor*run.Duration)
	}
	return run, err
}

func (space *workspace) Detail(context.Context) (*challenge.Detail, error) {
	return &challenge.Detail{Parts: space.lines.parts, CodeLines: space.lines.code}, nil
}

func (space *workspace) test(ctx context.Context) (challenge.Run, error) {
	result, err := space.execute(ctx, space.command)
	run := challenge.Run{Duration: result.duration}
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
	}
	return run, nil
}

func (space *workspace) Builds(ctx context.Context, arrangement challenge.Arrangement) (built, known bool, err error) {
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
}

func (space *workspace) execute(ctx context.Context, text string) (execution, error) {
	cancel := func() {}
	if space.limit > 0 {
		ctx, cancel = context.WithTimeout(ctx, space.limit)
	}
	defer cancel()
	command := processgroup.ShellCommand(ctx, text)
	command.Dir = space.directory
	command.Env = space.environment
	output, err := boundedexec.NewBuffer(maxRunOutput)
	if err != nil {
		return execution{}, err
	}
	command.Stdout, command.Stderr = output, output
	started := time.Now()
	runErr, cleanupErr := processgroup.RunOwned(ctx, command, killGrace)
	result := execution{duration: time.Since(started), output: output.String(), timedOut: ctx.Err() != nil}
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

// copyEnvironment is the environment of the caller, moved into the copy. Git
// variables of a running hook would lead back to the original.
func copyEnvironment(environment []string, original, target, directory string) []string {
	moved := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		name, value, found := strings.Cut(entry, "=")
		if !found || name == "PWD" || name == "OLDPWD" || strings.HasPrefix(name, "GIT_") {
			continue
		}
		parts := strings.Split(value, string(os.PathListSeparator))
		for index, part := range parts {
			if filepath.IsAbs(part) && inside(original, part) {
				if relative, err := filepath.Rel(original, part); err == nil {
					parts[index] = filepath.Join(target, relative)
				}
			}
		}
		moved = append(moved, name+"="+strings.Join(parts, string(os.PathListSeparator)))
	}
	return append(moved, "PWD="+directory)
}
