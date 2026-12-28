package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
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
		case "--detail":
			options.Detail = true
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
	challenge.PartlyUnnoticed:     "the tests notice only a part of your change",
	challenge.Supported:           "the tests fail without your change",
	challenge.BaselineRed:         "the previous tests already failed before your change",
	challenge.NoCodeChange:        "no code changed that a test could notice",
	challenge.Inconclusive:        "no statement is possible",
	challenge.OldTestsDoNotBuild:  "the previous tests no longer build with your code",
}

// challengePartStatements replace the statement when the old code as a whole
// did not run with the new tests, so that only parts of the change answered.
var challengePartStatements = map[challenge.Result]string{
	challenge.NotLoaded: "the test command never loads the files that could be checked",
	challenge.Unnoticed: "no test notices the lines that could be checked",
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

// maxChallengeLines bounds the text answer; --json has everything.
const maxChallengeLines = 10

func renderChallenge(stdout io.Writer, report challengerun.Report) {
	style := newTextStyler(stdout)
	name := string(report.Result)
	switch {
	case report.Result.Finding():
		name = style.token(name, ansiYellow)
	case report.Result == challenge.Supported:
		name = style.token(name, ansiGreen)
	}
	fmt.Fprintf(stdout, "%s   %s\n", name, challengeHeadline(report))
	notes := challengeNotes(report)
	switch behavior := confirmedOldBehavior(report); {
	case report.Detail != nil && (report.Detailed || !partsConfirm(report)):
		renderChallengeParts(stdout, report.Detail, maxChallengeLines-1-len(notes))
	case behavior != nil:
		renderOldBehavior(stdout, behavior)
	default:
		renderChallengeCells(stdout, report)
	}
	for _, note := range notes {
		fmt.Fprintln(stdout, note)
	}
}

// partsConfirm reports a change whose checked parts all are noticed. The
// combinations say more about it than an empty list of places.
func partsConfirm(report challengerun.Report) bool {
	return report.Result != challenge.PartlyUnnoticed && report.Result != challenge.Unnoticed && report.Result != challenge.NotLoaded &&
		!slices.Contains(report.Also, challenge.PartlyUnnoticed) && (report.Cells.OldNew.Outcome == challenge.Red || confirmedOldBehavior(report) != nil)
}

func challengeHeadline(report challengerun.Report) string {
	statement := challengeStatements[report.Result]
	if report.Result == challenge.Inconclusive {
		statement = challengeReasons[report.Reason]
	}
	whole, buildOnly := report.Cells.Comparison()
	if text := challengePartStatements[report.Result]; text != "" && whole != challenge.Green {
		statement = text
	}
	if mixed := report.Cells.MixedBuild; mixed != nil {
		switch {
		case report.Result == challenge.PartlyUnnoticed && buildOnly:
			statement = "the tests distinguish the build inputs but pass with the entire code change taken back"
		case report.Result == challenge.Supported && mixed.Outcome == challenge.Red && report.Cells.OldNew.Outcome != challenge.Red:
			statement = "the tests require the code change with the new build inputs"
		}
	}
	if behavior := confirmedOldBehavior(report); behavior != nil {
		switch report.Result {
		case challenge.Supported:
			statement = "the tests fail with the old behavior behind the new names"
		case challenge.Unnoticed:
			statement = "the tests also pass with the old behavior behind the new names"
		}
	}
	if detail := report.Detail; detail != nil {
		size := fmt.Sprintf("checked %d of %d changed code lines", detail.CheckedLines, detail.CodeLines)
		if report.Result == challenge.Supported && whole != challenge.Red && confirmedOldBehavior(report) == nil && 2*detail.CheckedLines < detail.CodeLines {
			return "the tests notice the checked lines, but less than half is checked (" + size + ")"
		}
		return statement + " (" + size + ")"
	}
	if files := len(report.Files.Code) + len(report.Files.Mixed); files > 0 {
		return fmt.Sprintf("%s (%s, %s)", statement, countOf(report.ChangedLines, "line"), countOf(files, "file"))
	}
	return statement
}

// confirmedOldBehavior returns the old behavior with new names if it decided.
func confirmedOldBehavior(report challengerun.Report) *challenge.OldBehavior {
	if behavior := report.OldBehavior; behavior != nil && behavior.State == challenge.BehaviorConfirmed {
		return behavior
	}
	return nil
}

// renderOldBehavior names the functions or tests that the answer is about.
func renderOldBehavior(stdout io.Writer, behavior *challenge.OldBehavior) {
	named := map[challenge.Shows][]string{}
	for _, test := range behavior.Tests {
		named[test.Shows] = append(named[test.Shows], test.Name)
	}
	if behavior.NewTests.Outcome == challenge.Red {
		if tests := named[challenge.ShowsNew]; len(tests) > 0 {
			fmt.Fprintf(stdout, "  %-22s %s\n", "show the new behavior", boundedNames(tests))
		}
		if tests := named[challenge.ShowsOld]; len(tests) > 0 {
			fmt.Fprintf(stdout, "  %-22s %s\n", "guard the old one", boundedNames(tests))
		}
	} else {
		functions := make([]string, 0, len(behavior.Restored)+len(behavior.Emptied))
		for _, function := range append(append([]challenge.Function{}, behavior.Emptied...), behavior.Restored...) {
			functions = append(functions, function.Name)
		}
		fmt.Fprintf(stdout, "  %-22s %s\n", "no test notices", boundedNames(functions))
	}
	outside := behavior.Outside
	if outside == nil {
		return
	}
	noticed, open := 0, 0
	for _, part := range outside.Parts {
		switch part.State {
		case challenge.Noticed:
			noticed += part.Lines
		case challenge.PartUnnoticed, challenge.PartNotLoaded:
		default:
			open += part.Lines
		}
	}
	if noticed > 0 {
		fmt.Fprintf(stdout, "  %-22s %s outside of functions\n", "tests notice", countOf(noticed, "line"))
	}
	if open > 0 {
		fmt.Fprintf(stdout, "  %-22s %s outside of functions\n", "not taken back", countOf(open, "line"))
	}
}

var challengeBehaviorNotes = map[challenge.BehaviorState]string{
	challenge.BehaviorNoBuild:      "it does not build",
	challenge.BehaviorOldTestsFail: "old tests fail on it",
	challenge.BehaviorUnconfirmed:  "no old test could confirm it",
	challenge.BehaviorNotSettled:   "a run was unstable or did not end in time",
	challenge.BehaviorUnsupported:  "this works for Go, Python, and projects with the typescript package",
}

func renderChallengeCells(stdout io.Writer, report challengerun.Report) {
	for _, row := range []struct {
		label string
		cell  challenge.Cell
	}{{"old code, new tests", report.Cells.OldNew}, {"new code, old tests", report.Cells.NewOld}} {
		if row.cell.Outcome != "" && row.cell.Outcome != challenge.NotRun {
			perRun := time.Duration(row.cell.Millis/int64(max(1, row.cell.Runs))) * time.Millisecond
			fmt.Fprintf(stdout, "  %-22s %-9s %.1f s\n", row.label, row.cell.Outcome, perRun.Seconds())
		}
	}
}

func renderChallengeParts(stdout io.Writer, detail *challenge.Detail, room int) {
	var unnoticed []string
	other := map[challenge.PartState]int{}
	listed, behind := 0, 0
	for _, part := range detail.Parts {
		listed += part.Lines
		beyond := ""
		if part.Beyond {
			if part.State == challenge.NotTried {
				behind += part.Lines
				continue
			}
			beyond = "behind the limit: "
		}
		text := "no test fails without them"
		if part.Lines == 1 {
			text = "no test fails without it"
		}
		switch part.State {
		case challenge.PartNotLoaded:
			text = "the test command never loads this file"
		case challenge.PartUnnoticed:
		default:
			other[part.State] += part.Lines
			continue
		}
		unnoticed = append(unnoticed, fmt.Sprintf("  %-40s %-9s %s", part.Place(), countOf(part.Lines, "line"), beyond+text))
	}
	other[challenge.NotTried] += detail.CodeLines - listed
	var rest []string
	for _, state := range []struct {
		state challenge.PartState
		text  string
	}{
		{challenge.NotCheckable, "the code does not build without them"},
		{challenge.PartUnstable, "a repeated run gave another outcome"},
		{challenge.NotTried, "not tried in the time budget"},
	} {
		if lines := other[state.state]; lines > 0 {
			rest = append(rest, fmt.Sprintf("Not checked: %s, %s.", countOf(lines, "line"), state.text))
		}
	}
	if behind > 0 {
		rest = append(rest, fmt.Sprintf("Not checked: %s behind the limit of single parts; --detail shows them.", countOf(behind, "line")))
	}
	room -= len(rest)
	if len(unnoticed) > room {
		room = max(1, room-1)
		hidden := len(unnoticed) - room
		unnoticed = append(unnoticed[:room], fmt.Sprintf("  and %s; --json lists all", countOf(hidden, "more part")))
	}
	for _, line := range append(unnoticed, rest...) {
		fmt.Fprintln(stdout, line)
	}
}

func challengeNotes(report challengerun.Report) []string {
	var notes []string
	if summary := report.FailureSummary(); summary != "" {
		line := strings.TrimPrefix(summary, ". ")
		for _, cell := range report.FailingCells() {
			if !report.Reused && cell.FirstDiagnostic != "" {
				line += ": " + cell.FirstDiagnostic
				break
			}
		}
		notes = append(notes, line)
	}
	for _, also := range report.Also {
		note := "Also: " + challengeStatements[also]
		if also == challenge.OldTestsDoNotBuild {
			note += ": " + boundedNames(report.OldTestsNotBuilding)
		}
		notes = append(notes, note+".")
	}
	if report.Cells.NewOld.Outcome == challenge.Red && report.Cells.OldOld.Outcome != challenge.Green && report.Cells.OldOld.Outcome != challenge.Red {
		notes = append(notes, "The previous tests fail on your code; the runs did not settle whether they passed before.")
	}
	if behavior := report.OldBehavior; behavior != nil && challengeBehaviorNotes[behavior.State] != "" {
		notes = append(notes, "The old behavior behind the new names gave no answer: "+challengeBehaviorNotes[behavior.State]+".")
	}
	if report.Unclassified && report.Result != challenge.Inconclusive && confirmedOldBehavior(report) == nil {
		notes = append(notes, "No build check is known here, so a failure may be a build failure; name one with --build.")
	}
	if mixed := report.Cells.MixedBuild; mixed != nil {
		notes = append(notes, fmt.Sprintf("Old code with new tests: %s with new build inputs, %s with old inputs (%s).", mixed.Outcome, report.Cells.OldNew.Outcome, boundedNames(report.Files.Build)))
		if report.Cells.OldNew.Outcome == challenge.NoBuild {
			notes = append(notes, "Old build unavailable. Check that the earlier dependencies are installed locally.")
		}
	}
	if len(report.Files.Support) > 0 {
		notes = append(notes, fmt.Sprintf("Not challenged: %s.", boundedNames(report.Files.Support)))
	}
	if len(report.Interfering) > 0 {
		notes = append(notes, "Changed meanwhile: "+boundedNames(report.Interfering)+".")
	}
	if report.Explanation != "" {
		notes = append(notes, report.Explanation)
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
	return notes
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
func renderChallengeReceipts(stdout io.Writer, root string, decided map[string]bool) {
	receipts, err := challengerun.Current(context.Background(), root)
	if err != nil {
		return
	}
	for _, receipt := range receipts {
		if decided[receipt.RuleID] || receipt.Result == challenge.NoCodeChange {
			continue
		}
		statement := challengeStatements[receipt.Result]
		if receipt.Result == challenge.Inconclusive {
			statement = challengeReasons[receipt.Reason]
		}
		fmt.Fprintf(stdout, "challenge: [%s] %s, %s%s\n", receipt.RuleID, receipt.Result, statement, receipt.FailureSummary())
	}
}
