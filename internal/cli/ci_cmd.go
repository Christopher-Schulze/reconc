package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/proofbundle"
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
	options, err := parseCIOptions(args)
	if err != nil {
		return err
	}
	if pause, pauseErr := agentsession.ReadHookPauseStatus(options.repo, time.Now()); pauseErr == nil && pause.Active {
		fmt.Fprintf(stderr, "reconc ci: skipped; %s\n", hookPauseLine(pause))
		return nil
	}
	format, err := resolveCIFormat(options)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc ci: " + err.Error()}
	}
	for attempt := 1; ; attempt++ {
		prepared, exitCode, err := prepareCIEvaluation(options.repo, options.staged, options.base, options.head, options.inputs)
		if errors.Is(err, errCommitWithoutPolicy) {
			// The Git hook serves every branch of the repository.
			fmt.Fprintf(stderr, "reconc ci: %s\n", err)
			return nil
		}
		if err != nil {
			return writeCINativeFailureCode("ci", reconcVersion, options.repo, format, options.outputPath, stdout, prepared.candidate, exitCode, err)
		}
		candidate := prepared.candidate
		start := time.Now()
		report, err := runtime.CheckRepoPolicy(candidate.RepoRoot, prepared.inputs)
		if err != nil {
			return writeCINativeFailure("ci", reconcVersion, options.repo, format, options.outputPath, stdout, candidate, err)
		}
		decisionEvent := "ci"
		if options.staged {
			decisionEvent = stagedCIDecisionEvent
			if candidate.WorktreeMatchesIndex {
				runtime.AttachStagedCommandRemediation(report)
			} else {
				runtime.AttachPartialCommitRemediation(report)
			}
		}
		err = persistPolicyDecision(decisionEvent, candidate, report)
		if errors.Is(err, errCandidateMoved) && attempt < agentsession.ObservationAttempts {
			continue
		}
		if err != nil {
			return writeCINativeFailure("ci", reconcVersion, options.repo, format, options.outputPath, stdout, candidate, fmt.Errorf("persist decision proof: %w", err))
		}
		return finishCIDecision(reconcVersion, options.repo, format, options.outputPath, stdout, candidate, prepared.git, report, start)
	}
}

func resolveCIFormat(options ciOptions) (policyReportFormat, error) {
	if options.format != string(reportInToto) || options.jsonOutput {
		format, err := resolvePolicyReportFormat(options.format, options.jsonOutput, false, false)
		if err != nil && options.format != "" && !options.jsonOutput {
			err = fmt.Errorf("--format must be text, json, sarif, junit, or in-toto")
		}
		return format, err
	}
	if options.staged {
		return "", fmt.Errorf("--format in-toto describes a commit; use --base instead of --staged")
	}
	return reportInToto, nil
}

func writeCIStatement(version, head, outputPath string, stdout io.Writer, candidate agentsession.CompletionStateSnapshot, report *runtime.CheckReport) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := gitexec.CommandContext(ctx, candidate.RepoRoot, nil, "diff", "--quiet", head, "HEAD", "--").Run(); err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc ci: --format in-toto describes the checked-out commit, and --head has other content"}
	}
	statement, err := proofbundle.StatementForRange(candidate, version, report)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc ci: " + err.Error()}
	}
	body, err := proofbundle.MarshalStatement(statement)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc ci: render statement: " + err.Error()}
	}
	return writeProofExport(body, outputPath, stdout)
}

func finishCIDecision(reconcVersion, repo string, format policyReportFormat, outputPath string, stdout io.Writer, candidate agentsession.CompletionStateSnapshot, gitMeta runtime.GitDiffMetadata, report *runtime.CheckReport, start time.Time) error {
	if err := maybeAudit("ci", report, reconcVersion, start); err != nil {
		return writeCINativeFailure("ci", reconcVersion, repo, format, outputPath, stdout, candidate, fmt.Errorf("append audit evidence: %w", err))
	}
	if format == reportInToto {
		if err := writeCIStatement(reconcVersion, gitMeta.Head, outputPath, stdout, candidate, report); err != nil {
			return err
		}
		if report.Decision == runtime.DecisionBlock {
			return &CLIError{ExitCode: 2, Message: ""}
		}
		return nil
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
	} else if gitMeta.Mode == runtime.GitModeStaged && len(report.Violations) == 0 {
		// The Git hook prints this at every commit.
		fmt.Fprintf(out, "reconc: commit checked, %d file(s), no open rule.\n", gitMeta.WritePathCount)
		if note := report.NotChecked(); note != "" {
			fmt.Fprintln(out, note)
		}
		if note := report.LeftBehindNote(); note != "" {
			fmt.Fprintln(out, note)
		}
	} else {
		fmt.Fprintf(out, "Git:       %s (%d path(s))\n", gitMeta.GitCommand, gitMeta.WritePathCount)
		renderCheckText(report, out)
	}
	return nil
}
