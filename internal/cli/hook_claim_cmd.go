package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"reconc.dev/reconc/internal/runtime/agentsession"
)

func runHookClaim(args []string, stdout, stderr io.Writer) (resultErr error) {
	repo := ""
	claim := ""
	sessionID := ""
	jsonOut := false
	revoke := false
	outputPath := ""
	forValue := ""
	forSet := false
	userApproved := false
	approvalQuote := ""
	quoteSet := false
	positional := 0
	i := 0
	for i < len(args) {
		a := args[i]
		switch a {
		case "--json":
			jsonOut = true
		case "--revoke":
			revoke = true
		case "--user-approved":
			userApproved = true
		case "--approval-quote":
			if i+1 >= len(args) {
				return &CLIError{ExitCode: 1, Message: "reconc hook claim: --approval-quote requires the quoted words"}
			}
			approvalQuote, quoteSet = args[i+1], true
			i++
		case "--for":
			val, ok := nextArgValue(args, &i, a, argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc hook claim: --for requires a duration"}
			}
			forValue, forSet = val, true
		case "--output":
			val, ok := nextArgValue(args, &i, a, argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc hook claim: --output requires a path"}
			}
			outputPath = val
		case "--session":
			if i+1 >= len(args) {
				return &CLIError{ExitCode: 1, Message: "reconc hook claim: --session requires a value"}
			}
			sessionID = args[i+1]
			i++
		default:
			if len(a) > 0 && a[0] == '-' {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc hook claim: unknown flag %q", a)}
			}
			switch positional {
			case 0:
				repo = repositoryRoot(a)
			case 1:
				claim = a
			default:
				return &CLIError{ExitCode: 1, Message: "reconc hook claim: too many positional arguments (expected <repo> <claim-name>)"}
			}
			positional++
		}
		i++
	}
	if repo == "" || claim == "" {
		return &CLIError{ExitCode: 1, Message: "reconc hook claim: usage: reconc hook claim <repo> <claim-name> [--for DURATION] [--user-approved] [--approval-quote TEXT] [--revoke] [--session ID] [--json]"}
	}
	if quoteSet {
		if !userApproved {
			return &CLIError{ExitCode: 1, Message: "reconc hook claim: --approval-quote requires --user-approved"}
		}
		if _, err := agentsession.NormalizeClaimApprovalQuote(approvalQuote); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc hook claim: " + err.Error()}
		}
	}
	var duration time.Duration
	if userApproved && (!forSet || revoke || !strings.HasPrefix(strings.TrimSpace(claim), agentsession.OperatorClaimPrefix)) {
		return &CLIError{ExitCode: 1, Message: "reconc hook claim: --user-approved requires an operator:* claim and --for DURATION, and cannot be combined with --revoke"}
	}
	if forSet {
		if revoke {
			return &CLIError{ExitCode: 1, Message: "reconc hook claim: --for cannot be combined with --revoke"}
		}
		parsed, err := time.ParseDuration(forValue)
		if err != nil {
			return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc hook claim: invalid --for %q: %v", forValue, err)}
		}
		// Validate before the operator types a confirmation code.
		if err := agentsession.ValidateTimedOperatorClaim(claim, parsed); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc hook claim: " + err.Error()}
		}
		duration = parsed
	}

	var report *agentsession.ClaimReport
	var err error
	if revoke {
		// Revoking only lowers authority, so it needs no operator presence.
		report, err = agentsession.RevokeClaim(repo, claim, sessionID)
	} else {
		action := "reconc hook claim " + strings.TrimSpace(claim)
		if forSet {
			action += " --for " + duration.String()
		}
		if !userApproved && strings.HasPrefix(strings.TrimSpace(claim), agentsession.OperatorClaimPrefix) {
			if err := confirmOperatorPresence(action, stderr); err != nil {
				return err
			}
		}
		if quoteSet {
			report, err = agentsession.RecordQuotedOperatorClaimFor(repo, claim, sessionID, duration, time.Now(), approvalQuote)
		} else if forSet {
			report, err = agentsession.RecordOperatorClaimFor(repo, claim, sessionID, duration, time.Now())
		} else {
			report, err = agentsession.RecordClaim(repo, claim, sessionID)
		}
	}
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc hook claim: " + err.Error()}
	}
	out, closeOutput, err := teeToFile(stdout, outputPath)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc hook claim: open output file: " + err.Error()}
	}
	defer joinOutputCloseError(&resultErr, closeOutput)

	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	fmt.Fprintln(out, agentsession.DescribeClaimReport(report))
	return nil
}
