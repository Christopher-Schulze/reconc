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

	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/challengerun"
)

func runChallenge(args []string, stdout, stderr io.Writer) error {
	options, jsonOut, err := parseChallengeArgs(args)
	if err != nil {
		return err
	}
	options.Announce = func(line string) { fmt.Fprintln(stderr, "reconc challenge: "+line) }
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	report, err := challengerun.Run(ctx, options)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc challenge: " + err.Error()}
	}
	if jsonOut {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc challenge: encode report: " + err.Error()}
		}
	} else {
		renderChallenge(stdout, report)
	}
	if report.Result.Finding() {
		return &CLIError{ExitCode: 2, Message: ""}
	}
	return nil
}

func parseChallengeArgs(args []string) (challengerun.Options, bool, error) {
	options := challengerun.Options{Repo: repositoryRoot(".")}
	repoSet, jsonOut := false, false
	fail := func(format string, values ...any) (challengerun.Options, bool, error) {
		return challengerun.Options{}, false, &CLIError{ExitCode: 1, Message: "reconc challenge: " + fmt.Sprintf(format, values...)}
	}
	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch argument {
		case "--json":
			jsonOut = true
		case "--refresh":
			options.Refresh = true
		case "--base", "--rule", "--budget", "--build":
			value, ok := nextArgValue(args, &index, argument, argValueNoLeadingDash)
			if !ok || strings.TrimSpace(value) == "" {
				return fail("%s requires a value", argument)
			}
			switch argument {
			case "--base":
				options.Base = value
			case "--rule":
				options.RuleID = value
			case "--build":
				options.Build = value
			case "--budget":
				budget, err := time.ParseDuration(value)
				if err != nil || budget <= 0 {
					return fail("--budget must be a duration such as 90s or 5m")
				}
				options.Budget = budget
			}
		default:
			if strings.HasPrefix(argument, "-") {
				return fail("unknown flag %q", argument)
			}
			if repoSet {
				return fail("expected at most one repo path")
			}
			options.Repo, repoSet = repositoryRoot(argument), true
		}
	}
	return options, jsonOut, nil
}

var challengeStatements = map[challenge.Result]string{
	challenge.ExpectationsChanged: "the previous tests fail on your code; only the edited ones pass",
	challenge.NotLoaded:           "the test command never loads the changed files",
	challenge.Unnoticed:           "the tests pass with and without your change",
	challenge.Supported:           "the tests fail without your change",
	challenge.BaselineRed:         "the previous tests already failed before your change",
	challenge.NoCodeChange:        "no changed code in the scope of the rule",
	challenge.Inconclusive:        "no statement is possible",
	challenge.OldTestsDoNotBuild:  "the previous tests no longer build with your code",
}

var challengeAdvice = map[challenge.Result]string{
	challenge.ExpectationsChanged: "Correct if the required behavior changed. Otherwise restore the expectation.",
	challenge.NotLoaded:           "Run the test that covers these files, or check that the command tests this checkout.",
	challenge.Unnoticed:           "Correct for a refactoring. Otherwise add a test that fails without the change.",
}

var challengeReasons = map[challenge.Reason]string{
	challenge.NotReproduced:      "the tests fail in the private copy although they passed here",
	challenge.ReasonUnstable:     "a repeated run gave another outcome",
	challenge.ReasonTimeout:      "a run did not end in time",
	challenge.BudgetReached:      "the time budget ended first; raise it with --budget",
	challenge.NoTestsRan:         "the test command executed no tests",
	challenge.ChangeNotSeparable: "the old and the new half do not build together",
	challenge.CopyUnavailable:    "no private copy could be made",
	challenge.RepositoryChanged:  "the repository changed during the runs, by a test or by someone else",
}

func renderChallenge(stdout io.Writer, report challengerun.Report) {
	style := newTextStyler(stdout)
	statement := challengeStatements[report.Result]
	if report.Result == challenge.Inconclusive {
		statement = challengeReasons[report.Reason]
	}
	size := ""
	if files := len(report.Files.Code) + len(report.Files.Mixed); files > 0 {
		size = fmt.Sprintf(" (%s, %s)", countOf(report.ChangedLines, "line"), countOf(files, "file"))
	}
	name := string(report.Result)
	switch {
	case report.Result.Finding():
		name = style.token(name, ansiYellow)
	case report.Result == challenge.Supported:
		name = style.token(name, ansiGreen)
	}
	fmt.Fprintf(stdout, "%s   %s%s\n", name, statement, size)
	for _, row := range []struct {
		label string
		cell  challenge.Cell
	}{{"old code, new tests", report.Cells.OldNew}, {"new code, old tests", report.Cells.NewOld}} {
		if row.cell.Outcome != "" && row.cell.Outcome != challenge.NotRun {
			perRun := time.Duration(row.cell.Millis/int64(max(1, row.cell.Runs))) * time.Millisecond
			fmt.Fprintf(stdout, "  %-22s %-9s %.1f s\n", row.label, row.cell.Outcome, perRun.Seconds())
		}
	}
	var notes []string
	for _, also := range report.Also {
		notes = append(notes, "Also: "+challengeStatements[also]+".")
	}
	if report.Unclassified && report.Cells.OldNew.Outcome == challenge.Red {
		notes = append(notes, "No build check is known here, so the failure may be a build failure; name one with --build.")
	}
	if len(report.Files.Support) > 0 {
		notes = append(notes, fmt.Sprintf("Not challenged: %s.", boundedNames(report.Files.Support)))
	}
	if len(report.Interfering) > 0 {
		notes = append(notes, "Changed meanwhile: "+boundedNames(report.Interfering)+".")
	}
	if report.Detail != "" {
		notes = append(notes, report.Detail)
	}
	if advice := challengeAdvice[report.Result]; advice != "" {
		notes = append(notes, advice)
	}
	if report.Base != "" {
		base := "Compared with " + report.BaseSource
		if len(report.Base) >= 12 {
			base += " (" + report.Base[:12] + ")"
		}
		if report.Reused {
			base += "; answered from the receipt of " + report.CompletedAt.Local().Format("15:04")
		}
		notes = append(notes, base+".")
	}
	for _, note := range notes {
		fmt.Fprintln(stdout, note)
	}
}

func countOf(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", count, noun)
}

// boundedNames lists at most three names.
func boundedNames(names []string) string {
	const shown = 3
	if len(names) <= shown {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:shown], ", "), len(names)-shown)
}

// renderChallengeReceipts shows what earlier challenges of this content found.
// It never runs one.
func renderChallengeReceipts(stdout io.Writer, root string) {
	receipts, err := challengerun.Current(context.Background(), root)
	if err != nil {
		return
	}
	for _, receipt := range receipts {
		statement := challengeStatements[receipt.Result]
		if receipt.Result == challenge.Inconclusive {
			statement = challengeReasons[receipt.Reason]
		}
		fmt.Fprintf(stdout, "challenge: [%s] %s, %s\n", receipt.RuleID, receipt.Result, statement)
	}
}
