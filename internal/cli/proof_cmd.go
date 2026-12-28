package cli

import (
	"bytes"
	"fmt"
	"io"

	"reconc.dev/reconc/internal/atomicfile"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/proofbundle"
)

func runProof(args []string, version string, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "verify" {
		return runProofVerify(args[1:], version, stdout)
	}
	return runProofExport(args, version, stdout)
}

func runProofExport(args []string, version string, stdout io.Writer) error {
	options, err := parseProofExportOptions(args)
	if err != nil {
		return err
	}
	if options.format == "in-toto" {
		return exportStatement(options, version, stdout)
	}
	if discovery, err := ingest.DiscoverPolicyRepo(options.repo); err == nil && !discovery.Discovered {
		return &CLIError{ExitCode: 1, Message: "reconc proof: no policy markers found; run `reconc init .`"}
	}
	bundle, err := proofbundle.Generate(options.repo, version)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc proof: " + err.Error()}
	}
	body, err := renderProofExport(bundle, options.format)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc proof: render bundle: " + err.Error()}
	}
	if err := writeProofExport(body, options.outputPath, stdout); err != nil {
		return err
	}
	if !bundle.OK {
		return &CLIError{ExitCode: 2, Message: ""}
	}
	return nil
}

func exportStatement(options proofExportOptions, version string, stdout io.Writer) error {
	statement, err := proofbundle.GenerateStatement(options.repo, version)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc proof: " + err.Error()}
	}
	body, err := proofbundle.MarshalStatement(statement)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc proof: render statement: " + err.Error()}
	}
	if err := writeProofExport(body, options.outputPath, stdout); err != nil {
		return err
	}
	if statement.Predicate.Result == proofbundle.ResultFailed {
		return &CLIError{ExitCode: 2, Message: ""}
	}
	return nil
}

type proofExportOptions struct {
	repo       string
	format     string
	outputPath string
	repoSet    bool
}

func parseProofExportOptions(args []string) (proofExportOptions, error) {
	options := proofExportOptions{repo: repositoryRoot("."), format: "json"}
	for index := 0; index < len(args); index++ {
		switch argument := args[index]; argument {
		case "--format":
			value, ok := nextArgValue(args, &index, argument, argValueNoLeadingDash)
			if !ok {
				return options, &CLIError{ExitCode: 1, Message: "reconc proof: --format requires json, markdown, or in-toto"}
			}
			if value != "json" && value != "markdown" && value != "in-toto" {
				return options, &CLIError{ExitCode: 1, Message: "reconc proof: --format must be json, markdown, or in-toto"}
			}
			options.format = value
		case "--output":
			value, ok := nextArgValue(args, &index, argument, argValueNoLeadingDash)
			if !ok || value == "" {
				return options, &CLIError{ExitCode: 1, Message: "reconc proof: --output requires a path"}
			}
			options.outputPath = value
		default:
			if len(argument) > 0 && argument[0] == '-' {
				return options, &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc proof: unknown flag %q", argument)}
			}
			if options.repoSet {
				return options, &CLIError{ExitCode: 1, Message: "reconc proof: expected at most one repo path"}
			}
			options.repo, options.repoSet = repositoryRoot(argument), true
		}
	}
	return options, nil
}

func renderProofExport(bundle *proofbundle.Bundle, format string) ([]byte, error) {
	if format == "json" {
		return proofbundle.MarshalJSON(bundle)
	}
	var rendered bytes.Buffer
	if err := proofbundle.RenderMarkdown(&rendered, bundle); err != nil {
		return nil, err
	}
	return rendered.Bytes(), nil
}

func writeProofExport(body []byte, outputPath string, stdout io.Writer) error {
	if outputPath != "" {
		if _, err := atomicfile.WriteIfChanged(outputPath, body, 0o644); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc proof: write output: " + err.Error()}
		}
	}
	if _, err := stdout.Write(body); err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc proof: write stdout: " + err.Error()}
	}
	return nil
}
