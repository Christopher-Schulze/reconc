package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"reconc.dev/reconc/internal/challengerun"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

// shortDuration writes whole minutes without zero seconds.
func shortDuration(duration time.Duration) string {
	return strings.TrimSuffix(duration.String(), "0s")
}

func runHandoff(args []string, out io.Writer) error {
	var root, rule, test, quote, budget string
	flaky := false
	fail := func(message string) error { return &CLIError{ExitCode: 1, Message: "reconc handoff: " + message} }
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--rule", "--contradicts", "--task", "--budget":
			value, ok := nextArgValue(args, &i, arg, argValueNoLeadingDash)
			if !ok || strings.TrimSpace(value) == "" {
				return fail(arg + " requires a value")
			}
			dest := map[string]*string{"--rule": &rule, "--contradicts": &test, "--task": &quote, "--budget": &budget}[arg]
			if *dest != "" {
				return fail("repeated " + arg)
			}
			*dest = value
		case "--flaky":
			flaky = true
		default:
			if root != "" || strings.HasPrefix(arg, "-") {
				return fail(fmt.Sprintf("unexpected argument %q", arg))
			}
			root = arg
		}
	}
	if (test == "") != (quote == "") {
		return fail("--contradicts requires --task and the full test name")
	}
	if flaky && test != "" {
		return fail("choose --flaky or --contradicts")
	}
	if root == "" {
		root = "."
	}
	var limit time.Duration
	if budget != "" {
		var err error
		if limit, err = time.ParseDuration(budget); err != nil || limit <= 0 {
			return fail("--budget expects a positive duration such as 10m")
		}
	}
	if _, err := os.Stat(repositoryRoot(root)); err != nil {
		return fail(err.Error())
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	detail, err := challengerun.Handoff(ctx, challengerun.HandoffOptions{Repo: repositoryRoot(root), Rule: rule, Contradicts: test, Quote: quote, Flaky: flaky, Budget: limit})
	if err != nil {
		advice := ". Fix the failure and rerun the tests, or report a conflicting test with --contradicts TEST --task WORDS."
		if errors.Is(err, challengerun.ErrNoHandoff) {
			advice = ". Fix the failure and rerun the tests."
		}
		if slow := (*challengerun.TimeError)(nil); errors.As(err, &slow) {
			advice = ". Give it that time: reconc handoff . --budget " + shortDuration(slow.Needed)
		}
		return &CLIError{ExitCode: 2, Message: "reconc handoff: " + err.Error() + advice}
	}
	fmt.Fprintln(out, "Reconc: open, not done.", detail+agentsession.SinceHint(detail))
	return nil
}
