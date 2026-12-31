package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"reconc.dev/reconc/internal/challengerun"
	"reconc.dev/reconc/internal/testresult"
)

func runFailures(args []string, stdout io.Writer) error {
	o := challengerun.FailureOptions{Repo: repositoryRoot(".")}
	format := ""
	supplied := false
	fail := func(message string) error { return &CLIError{ExitCode: 1, Message: "reconc failures: " + message} }
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--json":
			if format != "" {
				return fail("choose one output format")
			}
			format = "json"
		case "--flaky":
			o.Flaky = true
		case "--since":
			o.Since = true
		case "--base", "--rule", "--command", "--budget", "--format", "--event":
			v, ok := nextArgValue(args, &i, arg, argValueNoLeadingDash)
			if !ok || strings.TrimSpace(v) == "" {
				return fail(arg + " requires a value")
			}
			switch arg {
			case "--event":
				text, err := challengerun.PullRequestText(v)
				if err != nil {
					return fail(err.Error())
				}
				o.Description = text
			case "--base":
				o.Base = v
			case "--rule":
				o.RuleID = v
			case "--command":
				o.Command = v
			case "--budget":
				d, err := time.ParseDuration(v)
				if err != nil || d <= 0 {
					return fail("expected a positive duration")
				}
				o.Budget = d
			case "--format":
				if format != "" || v != "markdown" && v != "text" && v != "json" {
					return fail("choose text, json or markdown once")
				}
				format = v
			}
		default:
			if supplied || strings.HasPrefix(arg, "-") {
				return fail(fmt.Sprintf("unexpected argument %q", arg))
			}
			o.Repo = repositoryRoot(arg)
			supplied = true
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	report, err := challengerun.Failures(ctx, o)
	if err != nil {
		return fail(err.Error())
	}
	if format == "json" {
		if err := json.NewEncoder(stdout).Encode(report); err != nil {
			return fail(err.Error())
		}
	} else {
		renderFailures(stdout, report, format == "markdown")
	}
	if !report.Clear() {
		return &CLIError{ExitCode: 2}
	}
	return nil
}

func renderFailures(w io.Writer, r challengerun.FailureReport, markdown bool) {
	cell := func(raw string) string {
		text := testresult.Display(raw)
		if !markdown {
			return text
		}
		var b strings.Builder
		for _, c := range text {
			if strings.ContainsRune("!\\\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~", c) {
				fmt.Fprintf(&b, "&#%d;", c)
			} else {
				b.WriteRune(c)
			}
		}
		return b.String()
	}
	fmt.Fprintf(w, "%d failing tests, compared with %s (%s), %d runs\n\n", len(r.Tests), cell(r.Base), cell(r.Source), r.Runs)
	if markdown && len(r.Tests) > 0 {
		fmt.Fprintln(w, "| Test | Earlier result | Execution | Earlier diagnostic | Current diagnostic |\n| --- | --- | --- | --- | --- |")
	}
	for _, row := range r.Tests {
		reason := row.Reason
		if row.Match == testresult.Same {
			reason = "failed before too, same message"
			if row.MovedLines > 0 {
				reason = fmt.Sprintf("same failure, %d lines moved", row.MovedLines)
				if row.MovedLines == 1 {
					reason = "same failure, 1 line moved"
				}
			}
			if row.Reason != "" {
				reason += "; " + row.Reason
			}
		}
		if reason == "" {
			reason = "cannot tell"
		}
		entry := row.Observation
		switch row.Entry {
		case "entered":
			entry = "enters " + entry
		case "unknown":
			entry = "entry unknown: " + entry
		}
		if markdown {
			fmt.Fprintf(w, "| %s | %s | %s | %s | %s |\n", cell(row.ID), cell(reason), cell(entry), cell(row.PreviousLine), cell(row.Line))
		} else {
			fmt.Fprintf(w, "%s  %s  %s\n", cell(row.ID), cell(reason), cell(entry))
			if row.PreviousLine != "" {
				fmt.Fprintln(w, "  Before:", cell(row.PreviousLine))
			}
			if row.Line != "" {
				fmt.Fprintln(w, "  Now:", cell(row.Line))
			}
		}
	}
	for _, row := range r.Tests {
		if row.Since != nil {
			fmt.Fprintf(w, "%s %s\n", cell(row.ID), cell(row.Since.Text()))
		}
	}
	if r.Description != nil {
		fmt.Fprintln(w, cell(r.Description.Text))
	}
	if r.Stopped != "" {
		fmt.Fprintln(w, "The command stopped before the first test:", cell(r.Stopped))
	}
	for _, gap := range r.Gaps {
		fmt.Fprintln(w, "Cannot tell:", cell(gap))
	}
	for _, gap := range r.Unmeasured {
		fmt.Fprintln(w, "Not measured:", cell(gap))
	}
}
