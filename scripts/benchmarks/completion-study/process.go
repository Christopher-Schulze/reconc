package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/processgroup"
)

const maxOutputBytes = 8 << 20

// outcome is how one process ended.
type outcome struct {
	Exit     int
	TimedOut bool
	Millis   int64
	Output   string
}

func (one outcome) green() bool { return one.Exit == 0 && !one.TimedOut }

// request is one process to run. Env is the complete environment.
type request struct {
	Dir     string
	Env     []string
	Argv    []string
	Stdin   string
	Timeout time.Duration
}

// execute runs a process with everything it starts in one group, which ends
// with it, with the limit and with this program.
func execute(ctx context.Context, one request) (outcome, error) {
	limited, cancel := context.WithTimeout(ctx, one.Timeout)
	defer cancel()
	command := exec.CommandContext(limited, one.Argv[0], one.Argv[1:]...)
	command.Dir, command.Env, command.Stdin = one.Dir, one.Env, strings.NewReader(one.Stdin)
	output, err := boundedexec.NewBuffer(maxOutputBytes)
	if err != nil {
		return outcome{}, err
	}
	command.Stdout, command.Stderr = output, output
	started := time.Now()
	runErr, cleanupErr := processgroup.RunOwned(limited, command, time.Second)
	result := outcome{Millis: time.Since(started).Milliseconds(), Output: output.String()}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if limited.Err() != nil {
		result.TimedOut, result.Exit = true, -1
		return result, nil
	}
	var exit *exec.ExitError
	if errors.As(runErr, &exit) {
		result.Exit = exit.ExitCode()
		return result, nil
	}
	return result, errors.Join(runErr, cleanupErr)
}

// git runs one Git command that must succeed.
func git(ctx context.Context, directory string, arguments ...string) (string, error) {
	command := exec.CommandContext(ctx, "git", append([]string{"-C", directory}, arguments...)...)
	command.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=study", "GIT_AUTHOR_EMAIL=study@example.test", "GIT_COMMITTER_NAME=study", "GIT_COMMITTER_EMAIL=study@example.test")
	output, err := boundedexec.Output(command, maxOutputBytes)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(arguments, " "), err, exit.Stderr)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(arguments, " "), err)
	}
	return string(output), nil
}
