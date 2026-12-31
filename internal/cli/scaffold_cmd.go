package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/adopt"
	reconbootstrap "reconc.dev/reconc/internal/bootstrap"
	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/stackdetect"
)

type initCLIOptions struct {
	request    reconbootstrap.InitRequest
	jsonOut    bool
	outputPath string
}

func runInit(args []string, version string, stdout, stderr io.Writer) error {
	options, err := parseInitOptions(args)
	if err != nil {
		return err
	}
	return runInitOperation(options, version, stdout, stderr)
}

func parseInitOptions(args []string) (initCLIOptions, error) {
	options := initCLIOptions{request: reconbootstrap.InitRequest{RepoRoot: checkoutRoot()}}
	repoSet := false
	profileSet := false
	outputSet := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch arg {
		case "--json":
			options.jsonOut = true
		case "--output":
			if outputSet {
				return options, initCLIError("--output may be specified only once")
			}
			value, ok := nextArgValue(args, &index, arg, argValueNoLeadingDash)
			if !ok {
				return options, initCLIError("--output requires a path")
			}
			options.outputPath = value
			outputSet = true
		case "--profile":
			if profileSet {
				return options, initCLIError("--profile may be specified only once")
			}
			value, ok := nextArgValue(args, &index, arg, argValueNoLeadingDash)
			if !ok {
				return options, initCLIError("--profile requires a value")
			}
			options.request.Profile = reconbootstrap.ProfileName(value)
			profileSet = true
		case "--pack":
			value, ok := nextArgValue(args, &index, arg, argValueNoLeadingDash)
			if !ok {
				return options, initCLIError("--pack requires a value")
			}
			options.request.Packs = append(options.request.Packs, value)
		case "--hook":
			value, ok := nextArgValue(args, &index, arg, argValueNoLeadingDash)
			if !ok {
				return options, initCLIError("--hook requires a value")
			}
			options.request.Hooks = append(options.request.Hooks, value)
			options.request.HooksExplicit = true
		case "--tests":
			value, ok := nextArgValue(args, &index, arg, argValueNoLeadingDash)
			if !ok || strings.TrimSpace(value) == "" {
				return options, initCLIError("--tests requires a command")
			}
			if options.request.Tests != "" {
				return options, initCLIError("--tests may be specified only once")
			}
			options.request.Tests = strings.TrimSpace(value)
		case "--no-tests":
			options.request.NoTests = true
		case "--no-hooks":
			options.request.NoHooks = true
		case "--accept-managed-blocks":
			options.request.AcceptManagedBlocks = true
		case "--force":
			return options, initCLIError("--force is unsupported; Reconc never overwrites user-owned content. Review hash-addressed candidates or use --accept-managed-blocks for byte-verified marker-only updates")
		case "--preset":
			value, ok := nextArgValue(args, &index, arg, argValueNoLeadingDash)
			if !ok {
				return options, initCLIError("--preset requires a value")
			}
			options.request.Packs = append(options.request.Packs, value)
			options.request.CompatibilityWarning = append(options.request.CompatibilityWarning,
				"--preset is deprecated and was mapped to --pack; use --pack on the next run")
		default:
			if strings.HasPrefix(arg, "-") {
				return options, initCLIError(fmt.Sprintf("unknown flag %q", arg))
			}
			if repoSet {
				return options, initCLIError(fmt.Sprintf("unexpected argument %q", arg))
			}
			options.request.RepoRoot = arg
			repoSet = true
		}
	}
	if options.request.NoHooks && options.request.HooksExplicit {
		return options, initCLIError("--hook and --no-hooks are mutually exclusive")
	}
	if options.request.NoTests && options.request.Tests != "" {
		return options, initCLIError("--tests and --no-tests are mutually exclusive")
	}
	return options, nil
}

func runInitOperation(options initCLIOptions, version string, stdout, stderr io.Writer) (resultErr error) {
	out, closeOutput, err := teeToFile(stdout, options.outputPath)
	if err != nil {
		return initCLIError("open output file: " + err.Error())
	}
	defer joinOutputCloseError(&resultErr, closeOutput)

	installed, err := ensureCurrentUserCLI("init", version)
	if err != nil {
		report := failedInitReport(options.request.RepoRoot, version, err.Error())
		if !options.jsonOut {
			return commitOutput(closeOutput, err)
		}
		if renderErr := renderInitResult(out, report, true); renderErr != nil {
			return renderErr
		}
		return commitOutput(closeOutput, initResultError(true, err))
	}
	var addedTests []reconbootstrap.TestRule
	if options.request.Tests != "" {
		if addedTests, err = addTestsToRecordedPolicy(&options.request, version); err != nil {
			return commitOutput(closeOutput, initResultError(options.jsonOut, err))
		}
	}
	if !options.jsonOut && inputIsTerminal(os.Stdin) && writerIsTerminal(stdout) {
		options.request.ConfirmTests = func(rules []reconbootstrap.TestRule) (bool, error) {
			return confirmTestRules(os.Stdin, stdout, rules)
		}
	}
	report, initErr := reconbootstrap.Initialize(options.request, version)
	if report != nil {
		if len(addedTests) > 0 {
			report.Changed = true
			report.Notes = append([]string{"Added the test rule. Written: .reconc.yml, " + ingest.LockfilePath + "."}, report.Notes...)
			if len(report.Tests) == 0 {
				report.Tests = addedTests
			}
		}
		report.Checks = append(report.Checks, reconbootstrap.Check{
			Name: "user-cli", Status: "PASS", Detail: installed.Detail,
		})
		if installed.Notice != "" {
			report.Notes = append(report.Notes, installed.Notice)
		}
		if !options.jsonOut && initErr != nil && report.NextAction == initErr.Error() {
			// The error is printed once, at the end.
			report.NextAction = ""
		}
	}
	if err := renderInitResult(out, report, options.jsonOut); err != nil {
		return err
	}
	if initErr != nil {
		return commitOutput(closeOutput, initResultError(options.jsonOut, initErr))
	}
	if report.Status != reconbootstrap.InitComplete {
		return commitOutput(closeOutput, &CLIError{ExitCode: 1, Message: ""})
	}
	return nil
}

// addTestsToRecordedPolicy adds the test rule of `--tests` to the policy of an
// earlier init that found no test command, and returns it. Every other line stays,
// and the setup is then completed as recorded. A policy with such a rule is left to
// init, which names the rule to edit.
func addTestsToRecordedPolicy(request *reconbootstrap.InitRequest, version string) ([]reconbootstrap.TestRule, error) {
	if _, err := reconbootstrap.LoadRepositoryReceipt(request.RepoRoot); err != nil {
		return nil, nil
	}
	added, err := adopt.AddTestRule(request.RepoRoot, request.Tests)
	if err != nil {
		return nil, fmt.Errorf("add the test rule: %w", err)
	}
	if !added {
		return nil, nil
	}
	rules := reconbootstrap.TestRules([]stackdetect.TestCommand{stackdetect.ExplicitTests(request.Tests)})
	request.Tests = ""
	if _, err := compiler.CompileRepoPolicy(request.RepoRoot, version); err != nil {
		return nil, fmt.Errorf("compile the added test rule: %w", err)
	}
	return rules, nil
}

func renderInitResult(stdout io.Writer, report *reconbootstrap.InitReport, jsonOut bool) error {
	if report == nil {
		return initCLIError("internal error: init report is nil")
	}
	if jsonOut {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			return initCLIError("json encode: " + err.Error())
		}
		return nil
	}
	style := newTextStyler(stdout)
	if report.Status == reconbootstrap.InitComplete {
		renderCompletedInit(stdout, style, report)
		return nil
	}
	fmt.Fprintf(stdout, "Reconc init: %s\n", style.decision(string(report.Status)))
	fmt.Fprintf(stdout, "Repository: %s\n", report.RepoRoot)
	if report.Profile != "" {
		fmt.Fprintf(stdout, "Profile: %s\n", report.Profile)
	}
	fmt.Fprintf(stdout, "Policy packs: %s\n", displayBootstrapList(report.PolicyPacks))
	fmt.Fprintf(stdout, "Harness packs: %s\n", displayHarnessPacks(report.HarnessPacks))
	fmt.Fprintf(stdout, "Hooks: %s\n", displayBootstrapList(report.Hooks))
	if report.PlanDigest != nil {
		fmt.Fprintf(stdout, "Plan: %s\n", *report.PlanDigest)
	}
	if report.PlanPath != nil {
		fmt.Fprintf(stdout, "Plan file: %s\n", *report.PlanPath)
	}
	if report.ReceiptPath != nil {
		fmt.Fprintf(stdout, "Receipt: %s\n", *report.ReceiptPath)
	}
	fmt.Fprintf(stdout, "Changed: %t\n", report.Changed)
	fmt.Fprintf(stdout, "Candidates: %s\n", displayBootstrapList(report.Candidates))
	for _, warning := range report.Warnings {
		fmt.Fprintf(stdout, "Warning: %s\n", warning)
	}
	for _, check := range report.Checks {
		fmt.Fprintf(stdout, "  %s  %s: %s\n", style.statusTag(check.Status, 4), check.Name, check.Detail)
	}
	if report.NextAction != "" {
		fmt.Fprintf(stdout, "Next: %s\n", report.NextAction)
	}
	return nil
}

// renderCompletedInit keeps a finished setup short. --json has every detail.
func renderCompletedInit(stdout io.Writer, style textStyler, report *reconbootstrap.InitReport) {
	fmt.Fprintf(stdout, "Reconc init: %s\n", style.decision(string(report.Status)))
	fmt.Fprintf(stdout, "Repository: %s\n", report.RepoRoot)
	fmt.Fprintf(stdout, "Profile: %s, packs: %s\n", report.Profile, displayBootstrapList(report.PolicyPacks))
	if len(report.HarnessPacks) > 0 {
		fmt.Fprintf(stdout, "Harness packs: %s\n", displayHarnessPacks(report.HarnessPacks))
	}
	fmt.Fprintf(stdout, "Hooks: %s\n", displayBootstrapList(report.Hooks))
	if len(report.Tests) > 0 {
		fmt.Fprintf(stdout, "Tests: %s must pass before an agent may finish.\n", testCommandList(report.Tests))
		fmt.Fprintf(stdout, "  Undo: delete %s in .reconc.yml, then run `reconc refresh .`\n", testRuleList(report.Tests))
		fmt.Fprintln(stdout, "  Do the tests notice a change? After a green run, `reconc challenge .` answers.")
	}
	if report.TestNote != "" {
		fmt.Fprintf(stdout, "Tests: %s.\n", report.TestNote)
	}
	for _, note := range report.Notes {
		fmt.Fprintln(stdout, note)
	}
	for _, warning := range report.Warnings {
		fmt.Fprintf(stdout, "Warning: %s\n", warning)
	}
	for _, check := range report.Checks {
		if check.Status != "PASS" {
			fmt.Fprintf(stdout, "  %s  %s: %s\n", style.statusTag(check.Status, 4), check.Name, check.Detail)
		}
	}
	// An agent that was connected after the first init is not in its report.
	agents, err := summarizeAgentHooks(report.RepoRoot)
	defer func() {
		for _, hint := range agents.hints {
			fmt.Fprintf(stdout, "  %s\n", hint)
		}
	}()
	if err == nil && len(agents.broken) > 0 {
		for _, issue := range agents.broken {
			fmt.Fprintf(stdout, "Next: %s\n", issue)
		}
		return
	}
	if len(agents.connected) > 0 || slices.ContainsFunc(report.Hooks, func(kind string) bool { return kind != hooks.KindGitPreCommit }) {
		fmt.Fprintln(stdout, "You are done. Start your agent.")
		return
	}
	if installed := installedAgents(); len(installed) > 0 {
		fmt.Fprintf(stdout, "Next: connect your agent with `reconc hook install %s`.\n", installed[0])
		if len(installed) > 1 {
			fmt.Fprintf(stdout, "  Also found on this computer: %s.\n", strings.Join(installed[1:], ", "))
		}
		return
	}
	kinds := []string{}
	for _, platform := range hooks.RepositoryAgentPlatforms() {
		kinds = append(kinds, platform.Kind)
	}
	fmt.Fprintf(stdout, "Next: connect your agent with `reconc hook install AGENT`. AGENT is one of %s, or kimi-code.\n", strings.Join(kinds, ", "))
}

// agentPrograms names the program of each agent that has a command line.
var agentPrograms = []struct{ kind, program string }{
	{hooks.KindClaudeCode, "claude"}, {hooks.KindCodex, "codex"}, {hooks.KindGitHubCopilot, "copilot"}, {hooks.KindCursor, "cursor-agent"},
	{hooks.KindOpenCode, "opencode"}, {hooks.KindDevinCLI, "devin"}, {hooks.KindKilo, "kilo"},
	{hooks.KindGrok, "grok"}, {hooks.KindOMP, "omp"}, {hooks.KindDSH, "dsh"}, {hooks.KindPi, "pi"}, {hooks.KindZCode, "zcode"}, {hooks.KindKimiCode, "kimi"},
}

// installedAgents only suggests: what a repository installs never depends on the
// computer it was set up on.
func installedAgents() []string {
	kinds := []string{}
	for _, agent := range agentPrograms {
		if _, err := exec.LookPath(agent.program); err == nil {
			kinds = append(kinds, agent.kind)
		}
	}
	return kinds
}

func testCommandList(rules []reconbootstrap.TestRule) string {
	commands := make([]string, len(rules))
	for index, rule := range rules {
		commands[index] = "`" + rule.Commands[0] + "`"
	}
	return strings.Join(commands, " and ")
}

func testRuleList(rules []reconbootstrap.TestRule) string {
	names := make([]string, len(rules))
	for index, rule := range rules {
		names[index] = rule.ID
	}
	return strings.Join(names, ", ")
}

func confirmTestRules(input io.Reader, output io.Writer, rules []reconbootstrap.TestRule) (bool, error) {
	fmt.Fprintf(output, "Require %s to pass before an agent may finish? [Y/n] ", testCommandList(rules))
	line, err := bufio.NewReader(io.LimitReader(input, 33)).ReadString('\n')
	if err != nil && err != io.EOF {
		return false, err
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "" || answer == "y" || answer == "yes", nil
}

func failedInitReport(repo, version, next string) *reconbootstrap.InitReport {
	return &reconbootstrap.InitReport{
		FormatVersion: reconbootstrap.InitFormatVersion, Operation: "init",
		Status: reconbootstrap.InitRefused, CurrentVersion: version, RepoRoot: repo,
		PolicyPacks: []string{}, Hooks: []string{}, Tests: []reconbootstrap.TestRule{}, Notes: []string{}, Checks: []reconbootstrap.Check{},
		HarnessPacks: []reconbootstrap.HarnessPackSelection{},
		Actions:      []reconbootstrap.Action{}, Candidates: []string{}, Warnings: []string{},
		NextAction: next,
	}
}

func displayHarnessPacks(packs []reconbootstrap.HarnessPackSelection) string {
	if len(packs) == 0 {
		return "none"
	}
	values := make([]string, len(packs))
	for index, pack := range packs {
		values[index] = pack.Name + "@" + pack.Version + "#" + pack.Digest[:12]
	}
	return strings.Join(values, ", ")
}

func initResultError(jsonOut bool, err error) error {
	if jsonOut {
		return &CLIError{ExitCode: 1, Message: ""}
	}
	return initCLIError(err.Error())
}

func initCLIError(message string) error {
	return &CLIError{ExitCode: 1, Message: "reconc init: " + message}
}
