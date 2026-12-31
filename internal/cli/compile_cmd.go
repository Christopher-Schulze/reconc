package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/ingest"
)

// runCompile implements `reconc compile [repo] [--json]`.
//
// Loads sources, parses rules, computes the digest, and writes
// .reconc/policy.lock.json. Returns a CLIError with exit 1 on any
// pipeline failure (PolicySourceError, RuleValidationError, etc.).
func runCompile(args []string, version string, stdout, stderr io.Writer) error {
	return runCompileCommand("compile", args, version, stdout, stderr)
}

// runRefresh implements the explicit policy-refresh command. It intentionally
// shares the compiler pipeline with `compile`; the distinct name makes every
// read-only command's remediation precise without hiding repository writes.
func runRefresh(args []string, version string, stdout, stderr io.Writer) error {
	return runCompileCommand("refresh", args, version, stdout, stderr)
}

func runCompileCommand(command string, args []string, version string, stdout, stderr io.Writer) (resultErr error) {
	repo := repositoryRoot(".")
	repoSet := false
	jsonOut := false
	strictConflicts := false
	outputPath := ""
	i := 0
	for i < len(args) {
		a := args[i]
		switch a {
		case "--json":
			jsonOut = true
		case "--strict-conflicts":
			strictConflicts = true
		case "--output":
			val, ok := nextArgValue(args, &i, a, argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc " + command + ": --output requires a path"}
			}
			outputPath = val
		default:
			if len(a) > 0 && a[0] == '-' {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc %s: unknown flag %q", command, a)}
			}
			if repoSet {
				return &CLIError{ExitCode: 1, Message: "reconc " + command + ": expected at most one repo path"}
			}
			repo = repositoryRoot(a)
			repoSet = true
		}
		i++
	}

	compiled, err := compiler.CompileRepoPolicy(repo, version)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc " + command + ": " + err.Error()}
	}
	out, closeOutput, err := teeToFile(stdout, outputPath)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc " + command + ": open output file: " + err.Error()}
	}
	defer joinOutputCloseError(&resultErr, closeOutput)

	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(compiled); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc " + command + ": json encode: " + err.Error()}
		}
		if strictConflicts && len(compiled.Conflicts) > 0 {
			return commitOutput(closeOutput, &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc %s: %d rule conflict(s) detected under --strict-conflicts", command, len(compiled.Conflicts))})
		}
		return nil
	}

	content := fmt.Sprintf("%d rules", compiled.RuleCount)
	if compiled.ActionToolCount+compiled.ActionRuleCount > 0 {
		content += fmt.Sprintf(", %d action tools and %d action rules", compiled.ActionToolCount, compiled.ActionRuleCount)
	}
	fmt.Fprintf(out, "Compiled %s from %d sources into %s for %s\n",
		content, compiled.SourceCount, compiled.LockfilePath, compiled.RepoRoot)
	fmt.Fprintf(out, "Default mode:  %s\n", compiled.DefaultMode)
	fmt.Fprintf(out, "Source digest: %s\n", compiled.SourceDigest)
	if note := olderHookBinary(compiled.RepoRoot, version); note != "" {
		fmt.Fprintf(out, "Note: %s.\n", note)
	}
	if warnings := ingest.NotableWarnings(compiled.Warnings); len(warnings) > 0 {
		fmt.Fprintf(out, "Warnings (%d):\n", len(warnings))
		for _, w := range warnings {
			fmt.Fprintf(out, "  - %s\n", w)
		}
	}
	if len(compiled.Conflicts) > 0 {
		fmt.Fprintf(out, "Conflicts (%d):\n", len(compiled.Conflicts))
		for _, cf := range compiled.Conflicts {
			fmt.Fprintf(out, "  - [%s] %s\n", cf.Kind, cf.Description)
		}
	}
	if strictConflicts && len(compiled.Conflicts) > 0 {
		return commitOutput(closeOutput, &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc %s: %d rule conflict(s) detected under --strict-conflicts", command, len(compiled.Conflicts))})
	}
	return nil
}
