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

	"reconc.dev/reconc/internal/challengerun"
)

func runHandoff(args []string, out io.Writer) error {
	var root, rule, test, quote string
	fail := func(message string) error { return &CLIError{ExitCode: 1, Message: "reconc handoff: " + message} }
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--rule", "--contradicts", "--task":
			value, ok := nextArgValue(args, &i, arg, argValueNoLeadingDash)
			if !ok || strings.TrimSpace(value) == "" {
				return fail(arg + " requires a value")
			}
			dest := map[string]*string{"--rule": &rule, "--contradicts": &test, "--task": &quote}[arg]
			if *dest != "" {
				return fail("repeated " + arg)
			}
			*dest = value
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
	if root == "" {
		root = "."
	}
	if _, err := os.Stat(repositoryRoot(root)); err != nil {
		return fail(err.Error())
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	detail, err := challengerun.Handoff(ctx, repositoryRoot(root), rule, test, quote)
	if err != nil {
		advice := ". Fix the failure and rerun the tests, or report a conflicting test with --contradicts TEST --task WORDS."
		if errors.Is(err, challengerun.ErrNoHandoff) {
			advice = ". Fix the failure and rerun the tests."
		}
		return &CLIError{ExitCode: 2, Message: "reconc handoff: " + err.Error() + advice}
	}
	fmt.Fprintln(out, "Reconc: open, not done.", detail)
	return nil
}
