package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

const stagedCIDecisionEvent = "ci-staged"

// runCI implements `reconc ci [repo] (--staged | --base REF [--head REF])
// [--read PATH ...] [--command CMD ...] [--claim NAME ...] [--json]`.
//
// Derives write_paths from a git diff (staged OR base..head range),
// merges with explicit --read/--command/--claim flags, and runs check.
// Exit codes: 0 = pass/warn, 1 = error, 2 = blocking violation.
//
// The most common shapes:
//   - reconc ci --staged                  (used by git pre-commit hook)
//   - reconc ci --base main               (used by PR / CI pipelines)
//   - reconc ci --base main --head HEAD   (explicit range)
func runCI(args []string, reconcVersion string, stdout, stderr io.Writer) (resultErr error) {
	if len(args) > 0 && args[0] == "verify-evidence" {
		return runCIVerifyEvidence(args[1:], stdout)
	}
	options, help, err := parseCIOptions(args, stdout)
	if err != nil || help {
		return err
	}
	if pause, pauseErr := agentsession.ReadHookPauseStatus(options.repo, time.Now()); pauseErr == nil && pause.Active {
		fmt.Fprintf(stderr, "reconc ci: skipped; %s\n", hookPauseLine(pause))
		return nil
	}
	format, err := resolvePolicyReportFormat(options.format, options.jsonOutput, false, false)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc ci: " + err.Error()}
	}
	prepared, exitCode, err := prepareCIEvaluation(options.repo, options.staged, options.base, options.head, options.inputs)
	if err != nil {
		return writeCINativeFailureCode("ci", reconcVersion, options.repo, format, options.outputPath, stdout, prepared.candidate, exitCode, err)
	}
	candidate, inputs, gitMeta := prepared.candidate, prepared.inputs, prepared.git

	startCI := time.Now()
	report, err := runtime.CheckRepoPolicy(candidate.RepoRoot, inputs)
	if err != nil {
		return writeCINativeFailure("ci", reconcVersion, options.repo, format, options.outputPath, stdout, candidate, err)
	}
	return finishCIDecision(reconcVersion, options.repo, format, options.outputPath, options.staged, stdout, candidate, gitMeta, report, startCI)
}

func finishCIDecision(reconcVersion, repo string, format policyReportFormat, outputPath string, staged bool, stdout io.Writer, candidate agentsession.CompletionStateSnapshot, gitMeta runtime.GitDiffMetadata, report *runtime.CheckReport, start time.Time) error {
	decisionEvent := "ci"
	if staged {
		runtime.AttachStagedCommandRemediation(report)
		decisionEvent = stagedCIDecisionEvent
	}
	if err := persistPolicyDecision(decisionEvent, candidate, report); err != nil {
		return writeCINativeFailure("ci", reconcVersion, repo, format, outputPath, stdout, candidate, fmt.Errorf("persist decision proof: %w", err))
	}
	if err := maybeAudit("ci", report, reconcVersion, start); err != nil {
		return writeCINativeFailure("ci", reconcVersion, repo, format, outputPath, stdout, candidate, fmt.Errorf("append audit evidence: %w", err))
	}
	if format.ciNative() {
		if err := writeCINativeDecision("ci", reconcVersion, format, outputPath, stdout, candidate, ciGit(gitMeta), report); err != nil {
			return err
		}
		if report.Decision == runtime.DecisionBlock {
			return &CLIError{ExitCode: 2, Message: ""}
		}
		return nil
	}
	if err := writeLegacyCIReport(format, outputPath, stdout, gitMeta, report); err != nil {
		return err
	}
	if report.Decision == runtime.DecisionBlock {
		return &CLIError{ExitCode: 2, Message: ""}
	}
	return nil
}

func writeLegacyCIReport(format policyReportFormat, outputPath string, stdout io.Writer, gitMeta runtime.GitDiffMetadata, report *runtime.CheckReport) (resultErr error) {
	out, closeOutput, err := teeToFile(stdout, outputPath)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc ci: open output file: " + err.Error()}
	}
	defer joinOutputCloseError(&resultErr, closeOutput)

	if format == reportJSON {
		// Embed git metadata into the JSON output for auditability.
		payload := map[string]interface{}{
			"report": report,
			"git":    gitMeta,
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(payload); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc ci: json encode: " + err.Error()}
		}
	} else {
		fmt.Fprintf(out, "Git:       %s (%d path(s))\n", gitMeta.GitCommand, gitMeta.WritePathCount)
		renderCheckText(report, out)
	}
	return nil
}
