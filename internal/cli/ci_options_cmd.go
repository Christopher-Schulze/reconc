package cli

import (
	"fmt"

	"reconc.dev/reconc/internal/runtime"
)

type ciOptions struct {
	repo                   string
	repoSet                bool
	format                 string
	jsonOutput             bool
	staged                 bool
	outputPath             string
	base                   string
	head                   string
	explicitCommandOutcome bool
	inputs                 runtime.ExecutionInputs
}

func parseCIOptions(args []string) (ciOptions, error) {
	options := ciOptions{repo: repositoryRoot("."), inputs: runtime.Empty()}
	for index := 0; index < len(args); index++ {
		if err := options.consume(args, &index); err != nil {
			return options, err
		}
	}
	if options.staged && options.explicitCommandOutcome {
		return options, &CLIError{ExitCode: 1, Message: "reconc ci: --command-success and --command-failure are not accepted with --staged; run commands through reconc exec --staged"}
	}
	return options, nil
}

func (options *ciOptions) consume(args []string, index *int) error {
	argument := args[*index]
	switch argument {
	case "--json":
		options.jsonOutput = true
	case "--staged":
		options.staged = true
	case "--auto-claim":
		if detectCIEnvironment() {
			options.inputs.Claims = append(options.inputs.Claims, "ci-green")
		}
	case "--format", "--output", "--base", "--head":
		return options.consumeValueFlag(argument, args, index)
	case "--read", "--command", "--command-success", "--command-failure", "--claim":
		return options.consumeEvidenceFlag(argument, args, index)
	default:
		return options.consumeRepo(argument)
	}
	return nil
}

func (options *ciOptions) consumeValueFlag(flag string, args []string, index *int) error {
	value, ok := nextArgValue(args, index, flag, argValueNoLeadingDash)
	if !ok || value == "" {
		return &CLIError{ExitCode: 1, Message: "reconc ci: " + flag + " requires a value"}
	}
	switch flag {
	case "--format":
		options.format = value
	case "--output":
		options.outputPath = value
	case "--base":
		options.base = value
	case "--head":
		options.head = value
	}
	return nil
}

func (options *ciOptions) consumeEvidenceFlag(flag string, args []string, index *int) error {
	value, ok := nextArgValue(args, index, flag, argValueLeadingDashAfterSeparator)
	if !ok {
		return &CLIError{ExitCode: 1, Message: "reconc ci: " + flag + " requires a value"}
	}
	switch flag {
	case "--read":
		options.inputs.ReadPaths = append(options.inputs.ReadPaths, value)
	case "--command":
		options.inputs.Commands = append(options.inputs.Commands, value)
	case "--command-success", "--command-failure":
		options.addCommandResult(flag, value)
	case "--claim":
		options.inputs.Claims = append(options.inputs.Claims, value)
	}
	return nil
}

func (options *ciOptions) addCommandResult(flag, command string) {
	outcome := runtime.CommandOutcomeSuccess
	if flag == "--command-failure" {
		outcome = runtime.CommandOutcomeFailure
	}
	options.explicitCommandOutcome = true
	options.inputs.Commands = append(options.inputs.Commands, command)
	options.inputs.CommandResults = append(options.inputs.CommandResults, runtime.CommandResult{
		Command: command, Outcome: outcome, EvidenceEpoch: runtime.ExplicitEvidenceEpoch,
	})
}

func (options *ciOptions) consumeRepo(argument string) error {
	if len(argument) > 0 && argument[0] == '-' {
		return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc ci: unknown flag %q", argument)}
	}
	if options.repoSet {
		return &CLIError{ExitCode: 1, Message: "reconc ci: expected at most one repo path"}
	}
	options.repo, options.repoSet = repositoryRoot(argument), true
	return nil
}
