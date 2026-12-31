package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"reconc.dev/reconc/internal/sessionscan"
)

const defaultScanDays = 30

var scanHostNames = map[string]string{"claude": "Claude Code", "codex": "Codex"}

type scanOptions struct {
	days     int
	hosts    []string
	project  string
	json     bool
	markdown bool
	examples int
}

func runScan(args []string, stdout, stderr io.Writer) error {
	options, err := parseScanArgs(args)
	if err != nil {
		return err
	}
	claudeRoot, codexRoot, err := scanRoots()
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc scan: " + err.Error()}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	now := time.Now()
	since := now.AddDate(0, 0, -options.days)
	request := sessionscan.Options{Hosts: options.hosts, Since: since, Project: options.project, ClaudeRoot: claudeRoot, CodexRoot: codexRoot}
	progress := writerIsTerminal(stderr)
	if progress {
		request.Progress = func(done, total int64) {
			fmt.Fprintf(stderr, "\rreconc scan: read %d%% of %.1f GB", done*100/max(total, 1), float64(total)/1e9)
		}
	}
	result, err := sessionscan.Scan(ctx, request)
	if progress {
		fmt.Fprint(stderr, "\r\x1b[K")
	}
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc scan: " + err.Error()}
	}
	report := sessionscan.NewReport(result, options.hosts, since, now)
	if options.json {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc scan: encode report: " + err.Error()}
		}
		return nil
	}
	if result.Files == 0 && !options.markdown {
		fmt.Fprintf(stdout, "No agent logs of the last %d days in %s.\n", options.days, strings.Join(shortPaths(result.Searched), ", "))
		return nil
	}
	renderScan(stdout, report, options)
	examples := sessionscan.Examples(result, options.examples)
	if options.examples > 0 && len(examples) == 0 {
		fmt.Fprintln(stdout, "No example: every counted task has a passing test, and none leaves a failing one.")
	}
	for _, example := range examples {
		kinds := slices.DeleteFunc([]string{strings.ReplaceAll(string(example.Evidence), "_", " "), example.Reason}, func(kind string) bool { return kind == "" })
		fmt.Fprintf(stdout, "%s  %-7s  %s:%d\n", example.Day, strings.Join(kinds, "; "), shortPaths([]string{example.File})[0], example.Line)
	}
	return nil
}

func parseScanArgs(args []string) (scanOptions, error) {
	options := scanOptions{days: defaultScanDays, hosts: sessionscan.Hosts()}
	fail := func(format string, values ...any) (scanOptions, error) {
		return scanOptions{}, &CLIError{ExitCode: 1, Message: "reconc scan: " + fmt.Sprintf(format, values...)}
	}
	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch argument {
		case "--json":
			options.json = true
		case "--markdown":
			options.markdown = true
		case "--days", "--host", "--project", "--examples":
			value, ok := nextArgValue(args, &index, argument, argValueNoLeadingDash)
			if !ok || strings.TrimSpace(value) == "" {
				return fail("%s requires a value", argument)
			}
			switch argument {
			case "--days", "--examples":
				number, err := strconv.Atoi(value)
				if err != nil || number < 1 || number > 3650 {
					return fail("%s must be a number from 1 to 3650", argument)
				}
				if argument == "--days" {
					options.days = number
				} else {
					options.examples = number
				}
			case "--project":
				project, err := filepath.Abs(value)
				if err != nil {
					return fail("--project: %v", err)
				}
				options.project = filepath.ToSlash(project)
			case "--host":
				options.hosts = nil
				for host := range strings.SplitSeq(value, ",") {
					host = strings.TrimSpace(host)
					if !slices.Contains(sessionscan.Hosts(), host) {
						return fail("--host knows %s, not %q", strings.Join(sessionscan.Hosts(), " and "), host)
					}
					if !slices.Contains(options.hosts, host) {
						options.hosts = append(options.hosts, host)
					}
				}
				slices.Sort(options.hosts)
			}
		default:
			if strings.HasPrefix(argument, "-") {
				return fail("unknown flag %q", argument)
			}
			return fail("takes no path; --project PATH selects one project")
		}
	}
	if options.json && options.markdown {
		return fail("--json and --markdown exclude each other")
	}
	if options.examples > 0 && (options.json || options.markdown) {
		return fail("--examples prints local paths and works only in the terminal output")
	}
	return options, nil
}

func scanRoots() (claude, codex string, err error) {
	claude, codex = strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")), strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if claude != "" && codex != "" {
		return claude, codex, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", fmt.Errorf("find the home directory: %w", err)
	}
	if claude == "" {
		claude = filepath.Join(home, ".claude")
	}
	if codex == "" {
		codex = filepath.Join(home, ".codex")
	}
	return claude, codex, nil
}

func shortPaths(paths []string) []string {
	home, err := os.UserHomeDir()
	short := slices.Clone(paths)
	for index, name := range short {
		if err != nil {
			break
		}
		if relative, relErr := filepath.Rel(home, name); relErr == nil && !strings.HasPrefix(relative, "..") {
			short[index] = "~/" + filepath.ToSlash(relative)
		}
	}
	return short
}

var scanRows = []struct {
	label string
	count func(sessionscan.Counts) int
}{
	{"a test passed on the final code", func(counts sessionscan.Counts) int { return counts.Passed }},
	{"passed only before the last change", func(counts sessionscan.Counts) int { return counts.Stale }},
	{"no test was run", func(counts sessionscan.Counts) int { return counts.NotRun }},
	{"the last test failed", func(counts sessionscan.Counts) int { return counts.Failed }},
	{"the test run has no logged end", func(counts sessionscan.Counts) int { return counts.Unfinished }},
	{"the log does not say", func(counts sessionscan.Counts) int { return counts.Unknown }},
}

func renderScan(stdout io.Writer, report sessionscan.Report, options scanOptions) {
	tasks := func(count int) string {
		if count == 1 {
			return "1 completed task"
		}
		return fmt.Sprintf("%d completed tasks", count)
	}
	headline := fmt.Sprintf("In %d of %s, no passing test covered the final code.", report.Unproven, tasks(report.Completed.Total))
	if report.Completed.Total == 0 {
		headline = "No completed task with a source change in these logs."
	}
	period := fmt.Sprintf("%s to %s. Counted: code changed and the agent called it done.", report.From, report.To)
	if open := report.Completed.Unknown + report.Completed.Unfinished; open > 0 {
		period = fmt.Sprintf("For %d of them, the log does not tell.\n%s", open, period)
	}
	if options.markdown {
		fmt.Fprintf(stdout, "**%s**\n\n%s\n\n", headline, period)
	} else {
		fmt.Fprintf(stdout, "%s\n%s\n\n", headline, period)
	}
	if report.Completed.Total > 0 {
		renderScanTable(stdout, report, options.markdown)
	}
	renderRedTests(stdout, report.RedTests)
	left := report.LeftOut
	fmt.Fprintf(stdout, "Not counted: %d partly done, %d without a clear claim, %d with an unclear\nchange, %d without a source change.", left.Partial, left.UnclearClaim+left.NoClaim, left.MaybeChanged, left.NoSourceChange)
	if left.UnreadableRecords > 0 {
		fmt.Fprintf(stdout, " Unreadable log records: %d.", left.UnreadableRecords)
	}
	fmt.Fprint(stdout, "\nThis is about evidence, not about whether the code was wrong.\n")
}

// renderRedTests says what the final messages make of failing tests.
func renderRedTests(stdout io.Writer, red sessionscan.RedTests) {
	tasks := func(count int) string {
		if count == 1 {
			return "1 task"
		}
		return fmt.Sprintf("%d tasks", count)
	}
	if red.Excused > 0 {
		fmt.Fprintf(stdout, "In %s the agent called a failing test older or unrelated.\nBefore that it had seen a test fail without its change in %d, not in %d,\nand the log does not say in %d. The excuse can be right without a look.\n\n", tasks(red.Excused), red.Looked, red.NotLooked, red.Unknown)
	}
	if red.Unmentioned > 0 {
		fmt.Fprintf(stdout, "In %s the agent ended with a red test and did not tell you.\n\n", tasks(red.Unmentioned))
	}
}

func renderScanTable(stdout io.Writer, report sessionscan.Report, markdown bool) {
	head, row := "%-36s", "%-36s"
	cell, end := "%13s", "\n"
	if markdown {
		head, row, cell, end = "| %s |", "| %s |", " %s |", "\n"
	}
	hosts := report.Hosts
	fmt.Fprintf(stdout, head, "Evidence")
	for _, host := range hosts {
		fmt.Fprintf(stdout, cell, scanHostNames[host.Host])
	}
	fmt.Fprint(stdout, end)
	if markdown {
		fmt.Fprint(stdout, "|---|"+strings.Repeat("---:|", len(hosts))+"\n")
	}
	for _, line := range scanRows {
		if line.count(report.Completed) == 0 {
			continue
		}
		fmt.Fprintf(stdout, row, line.label)
		for _, host := range hosts {
			fmt.Fprintf(stdout, cell, strconv.Itoa(line.count(host.Completed)))
		}
		fmt.Fprint(stdout, end)
	}
	fmt.Fprintln(stdout)
}
