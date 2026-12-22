package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"reconc.dev/reconc/internal/runtime"
)

type checkOptions struct {
	repo       string
	repoSet    bool
	format     string
	jsonOutput bool
	terse      bool
	outputPath string
	inputs     runtime.ExecutionInputs
	// automaticClaims come from the CI environment, not from an evidence flag.
	automaticClaims []string
}

func parseCheckOptions(args []string) (checkOptions, error) {
	options := checkOptions{repo: repositoryRoot("."), inputs: runtime.Empty()}
	for index := 0; index < len(args); index++ {
		if err := options.consume(args, &index); err != nil {
			return options, err
		}
	}
	return options, nil
}

func (options *checkOptions) consume(args []string, index *int) error {
	argument := args[*index]
	switch argument {
	case "--json":
		options.jsonOutput = true
	case "--terse":
		options.terse = true
	case "--auto-claim":
		if detectCIEnvironment() {
			options.automaticClaims = append(options.automaticClaims, "ci-green")
		}
	case "--format", "--output":
		return options.consumeOutputFlag(argument, args, index)
	case "--read", "--write", "--command", "--command-success", "--command-failure", "--claim":
		return options.consumeEvidenceFlag(argument, args, index)
	default:
		return options.consumeRepo(argument)
	}
	return nil
}

func (options *checkOptions) consumeOutputFlag(flag string, args []string, index *int) error {
	value, ok := nextArgValue(args, index, flag, argValueNoLeadingDash)
	if !ok || value == "" {
		return &CLIError{ExitCode: 1, Message: "reconc check: " + flag + " requires a value"}
	}
	if flag == "--format" {
		options.format = value
	} else {
		options.outputPath = value
	}
	return nil
}

func (options *checkOptions) consumeEvidenceFlag(flag string, args []string, index *int) error {
	value, ok := nextArgValue(args, index, flag, argValueLeadingDashAfterSeparator)
	if !ok {
		return &CLIError{ExitCode: 1, Message: "reconc check: " + flag + " requires a value"}
	}
	switch flag {
	case "--read":
		options.inputs.ReadPaths = append(options.inputs.ReadPaths, value)
	case "--write":
		options.inputs.WritePaths = append(options.inputs.WritePaths, value)
	case "--command":
		options.inputs.Commands = append(options.inputs.Commands, value)
	case "--command-success", "--command-failure":
		options.addCommandResult(flag, value)
	case "--claim":
		options.inputs.Claims = append(options.inputs.Claims, value)
	}
	return nil
}

func (options *checkOptions) addCommandResult(flag, command string) {
	outcome := runtime.CommandOutcomeSuccess
	if flag == "--command-failure" {
		outcome = runtime.CommandOutcomeFailure
	}
	options.inputs.Commands = append(options.inputs.Commands, command)
	options.inputs.CommandResults = append(options.inputs.CommandResults, runtime.CommandResult{
		Command: command, Outcome: outcome,
	})
}

func (options *checkOptions) consumeRepo(argument string) error {
	if len(argument) > 0 && argument[0] == '-' {
		return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc check: unknown flag %q", argument)}
	}
	if options.repoSet {
		return &CLIError{ExitCode: 1, Message: "reconc check: expected at most one repo path"}
	}
	options.repo, options.repoSet = repositoryRoot(argument), true
	return nil
}

func writeLegacyCheckReport(format policyReportFormat, outputPath string, output io.Writer, report *runtime.CheckReport) (resultErr error) {
	out, closeOutput, err := teeToFile(output, outputPath)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc check: open output file: " + err.Error()}
	}
	defer joinOutputCloseError(&resultErr, closeOutput)
	switch format {
	case reportTerse:
		return encodeCheckJSON(out, report.Terse(), false, "terse")
	case reportJSON:
		return encodeCheckJSON(out, report, true, "json")
	default:
		renderCheckText(report, out)
		return nil
	}
}

func encodeCheckJSON(output io.Writer, value interface{}, indent bool, name string) error {
	encoder := json.NewEncoder(output)
	if indent {
		encoder.SetIndent("", "  ")
	}
	if err := encoder.Encode(value); err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc check: " + name + " encode: " + err.Error()}
	}
	return nil
}
