package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"

	"reconc.dev/reconc/internal/completiongate"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/policyproof"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

// runCheck implements `reconc check [repo] [--read PATH...] [--write PATH...]
// [--command CMD...] [--command-success CMD...] [--command-failure CMD...]
// [--claim NAME...] [--json]`.
//
// Returns *CLIError exit 2 on a blocking decision, exit 1 on runtime
// errors, exit 0 on pass/warn.
func runCheck(args []string, reconcVersion string, stdout, stderr io.Writer) (resultErr error) {
	options, err := parseCheckOptions(args)
	if err != nil {
		return err
	}
	format, err := resolvePolicyReportFormat(options.format, options.jsonOutput, options.terse, true)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc check: " + err.Error()}
	}
	hypothetical := hasExplicitEvidence(options.inputs)
	record := !hypothetical && len(options.automaticClaims) == 0
	for attempt := 1; ; attempt++ {
		candidate, err := capturePolicyDecisionCandidate(options.repo)
		if err != nil {
			return writeCINativeFailure("check", reconcVersion, options.repo, format, options.outputPath, stdout, candidate, fmt.Errorf("capture candidate: %w", err))
		}
		if !candidate.SessionReportTrusted && candidate.SessionID != "" && !hypothetical {
			if err := agentsession.RewriteSessionReport(candidate.RepoRoot, candidate.SessionID); err != nil {
				return writeCINativeFailure("check", reconcVersion, options.repo, format, options.outputPath, stdout, candidate, fmt.Errorf("rewrite session report: %w", err))
			}
			if candidate, err = capturePolicyDecisionCandidate(options.repo); err != nil {
				return writeCINativeFailure("check", reconcVersion, options.repo, format, options.outputPath, stdout, candidate, fmt.Errorf("capture candidate: %w", err))
			}
		}
		start := time.Now()
		var report *runtime.CheckReport
		if hypothetical {
			options.inputs.Claims = append(options.inputs.Claims, options.automaticClaims...)
			report, err = evaluateHypothetical(candidate.RepoRoot, options.inputs)
		} else {
			candidate.Inputs.Claims = append(candidate.Inputs.Claims, options.automaticClaims...)
			report, err = evaluateCandidate(candidate)
		}
		if err != nil {
			return writeCINativeFailure("check", reconcVersion, options.repo, format, options.outputPath, stdout, candidate, err)
		}
		if record {
			err := persistPolicyDecision("check", candidate, report)
			if errors.Is(err, errCandidateMoved) && attempt < agentsession.ObservationAttempts {
				continue
			}
			if err != nil {
				return writeCINativeFailure("check", reconcVersion, options.repo, format, options.outputPath, stdout, candidate, fmt.Errorf("persist decision proof: %w", err))
			}
		}
		return finishCheckDecision(reconcVersion, options, format, stdout, candidate, report, start)
	}
}

func hasExplicitEvidence(inputs runtime.ExecutionInputs) bool {
	return len(inputs.ReadPaths)+len(inputs.WritePaths)+len(inputs.Commands)+len(inputs.CommandResults)+len(inputs.Claims) > 0
}

func finishCheckDecision(reconcVersion string, options checkOptions, format policyReportFormat, stdout io.Writer, candidate agentsession.CompletionStateSnapshot, report *runtime.CheckReport, start time.Time) error {
	if err := maybeAudit("check", report, reconcVersion, start); err != nil {
		return writeCINativeFailure("check", reconcVersion, options.repo, format, options.outputPath, stdout, candidate, fmt.Errorf("append audit evidence: %w", err))
	}
	var err error
	if format.ciNative() {
		err = writeCINativeDecision("check", reconcVersion, format, options.outputPath, stdout, candidate, nil, report)
	} else {
		err = writeLegacyCheckReport(format, options.outputPath, stdout, report)
	}
	if err != nil {
		return err
	}
	if report.Decision == runtime.DecisionBlock {
		return &CLIError{ExitCode: 2, Message: ""}
	}
	return nil
}

// runAssert implements `reconc assert <rule-id> [repo] [--var key=value ...]
// [--read PATH] [--write PATH] [--command CMD] [--claim NAME] [--json]`.
//
// Single-rule evaluation primitive. Replaces repo-specific assertion
// subcommands with one generic command driven by the lockfile.
//
// Exit codes: 0 = pass/warn (no blocking violation), 1 = error,
// 2 = blocking violation.
func runAssert(args []string, reconcVersion string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return &CLIError{ExitCode: 1, Message: "reconc assert: missing required <rule-id> argument"}
	}
	ruleID := ""
	repo := repositoryRoot(".")
	repoSet := false
	jsonOut := false
	vars := map[string]string{}
	inputs := runtime.Empty()

	// First positional is the rule id.
	ruleID = args[0]

	i := 1
	for i < len(args) {
		a := args[i]
		switch a {
		case "--json":
			jsonOut = true
		case "--var":
			val, ok := nextArgValue(args, &i, a, argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc assert: --var requires key=value"}
			}
			key, value, found := strings.Cut(val, "=")
			if !found || key == "" {
				return &CLIError{ExitCode: 1, Message: "reconc assert: --var must be key=value, got " + val}
			}
			vars[key] = value
		case "--read":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc assert: --read requires a value"}
			}
			inputs.ReadPaths = append(inputs.ReadPaths, val)
		case "--write":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc assert: --write requires a value"}
			}
			inputs.WritePaths = append(inputs.WritePaths, val)
		case "--command":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc assert: --command requires a value"}
			}
			inputs.Commands = append(inputs.Commands, val)
		case "--command-success":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc assert: --command-success requires a value"}
			}
			inputs.Commands = append(inputs.Commands, val)
			inputs.CommandResults = append(inputs.CommandResults, runtime.CommandResult{
				Command: val, Outcome: runtime.CommandOutcomeSuccess,
			})
		case "--command-failure":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc assert: --command-failure requires a value"}
			}
			inputs.Commands = append(inputs.Commands, val)
			inputs.CommandResults = append(inputs.CommandResults, runtime.CommandResult{
				Command: val, Outcome: runtime.CommandOutcomeFailure,
			})
		case "--claim":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc assert: --claim requires a value"}
			}
			inputs.Claims = append(inputs.Claims, val)
		default:
			if len(a) > 0 && a[0] == '-' {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc assert: unknown flag %q", a)}
			}
			if repoSet {
				return &CLIError{ExitCode: 1, Message: "reconc assert: expected at most one repo path"}
			}
			repo = repositoryRoot(a)
			repoSet = true
		}
		i++
	}

	startAssert := time.Now()
	report, err := runtime.AssertRuleByID(repo, ruleID, vars, inputs)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc assert: " + err.Error()}
	}
	report.Summary = whatIfSummary + report.Summary
	if err := maybeAudit("assert", report, reconcVersion, startAssert); err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc assert: append audit evidence: " + err.Error()}
	}

	if jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc assert: json encode: " + err.Error()}
		}
	} else {
		fmt.Fprintf(stdout, "Rule:      %s\n", ruleID)
		if len(vars) > 0 {
			vbuf := make([]string, 0, len(vars))
			for k, v := range vars {
				vbuf = append(vbuf, k+"="+v)
			}
			sort.Strings(vbuf)
			fmt.Fprintf(stdout, "Vars:      %s\n", strings.Join(vbuf, ", "))
		}
		renderCheckText(report, stdout)
	}

	if report.Decision == runtime.DecisionBlock {
		return &CLIError{ExitCode: 2, Message: ""}
	}
	return nil
}

// runFix implements `reconc fix [repo] [same evidence flags as check] [--json]`.
//
// Wraps check + BuildFixPlan to produce action-focused remediation
// output. Same exit codes as check (0 = pass/warn, 2 = block).
func runFix(args []string, reconcVersion string, stdout, stderr io.Writer) (resultErr error) {
	return runFixCommand("fix", args, false, reconcVersion, stdout, stderr)
}

func runFixCommand(command string, args []string, nextOnly bool, reconcVersion string, stdout, stderr io.Writer) (resultErr error) {
	repo := repositoryRoot(".")
	repoSet := false
	jsonOut := false
	outputPath := ""
	inputs := runtime.Empty()
	prefix := "reconc " + command + ": "

	i := 0
	for i < len(args) {
		a := args[i]
		switch a {
		case "--json":
			jsonOut = true
		case "--output":
			val, ok := nextArgValue(args, &i, a, argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: prefix + "--output requires a path"}
			}
			outputPath = val
		case "--read":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: prefix + "--read requires a value"}
			}
			inputs.ReadPaths = append(inputs.ReadPaths, val)
		case "--write":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: prefix + "--write requires a value"}
			}
			inputs.WritePaths = append(inputs.WritePaths, val)
		case "--command":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: prefix + "--command requires a value"}
			}
			inputs.Commands = append(inputs.Commands, val)
		case "--command-success":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: prefix + "--command-success requires a value"}
			}
			inputs.Commands = append(inputs.Commands, val)
			inputs.CommandResults = append(inputs.CommandResults, runtime.CommandResult{
				Command: val, Outcome: runtime.CommandOutcomeSuccess,
			})
		case "--command-failure":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: prefix + "--command-failure requires a value"}
			}
			inputs.Commands = append(inputs.Commands, val)
			inputs.CommandResults = append(inputs.CommandResults, runtime.CommandResult{
				Command: val, Outcome: runtime.CommandOutcomeFailure,
			})
		case "--claim":
			val, ok := nextArgValue(args, &i, a, argValueLeadingDashAfterSeparator)
			if !ok {
				return &CLIError{ExitCode: 1, Message: prefix + "--claim requires a value"}
			}
			inputs.Claims = append(inputs.Claims, val)
		default:
			if len(a) > 0 && a[0] == '-' {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("%sunknown flag %q", prefix, a)}
			}
			if repoSet {
				return &CLIError{ExitCode: 1, Message: prefix + "expected at most one repo path"}
			}
			repo = repositoryRoot(a)
			repoSet = true
		}
		i++
	}

	startFix := time.Now()
	report, err := evaluateEvidence(repo, inputs)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: prefix + err.Error()}
	}
	if err := maybeAudit(command, report, reconcVersion, startFix); err != nil {
		return &CLIError{ExitCode: 1, Message: prefix + "append audit evidence: " + err.Error()}
	}
	attachClaimRemediation(report, repo)
	var open []string
	if !hasExplicitEvidence(inputs) {
		open = takeOpenPoints(report)
	}
	plan := runtime.BuildFixPlan(report)
	if hasExplicitEvidence(inputs) {
		plan.Summary = whatIfSummary + plan.Summary
	}
	out, closeOutput, err := teeToFile(stdout, outputPath)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: prefix + "open output file: " + err.Error()}
	}
	defer joinOutputCloseError(&resultErr, closeOutput)
	if nextOnly {
		next := nextRemediation(plan)
		if len(inputs.WritePaths) > 0 {
			next = beforeWriteRemediation(plan, next)
		}
		if next == nil {
			if jsonOut {
				payload := map[string]interface{}{
					"summary":           plan.Summary,
					"remediation_count": 0,
				}
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				if err := enc.Encode(payload); err != nil {
					return err
				}
			} else {
				fmt.Fprintln(out, "No remediation needed.")
			}
		} else if jsonOut {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			if err := enc.Encode(whatIfRemediation{Remediation: next, WhatIf: true}); err != nil {
				return &CLIError{ExitCode: 1, Message: prefix + "json encode: " + err.Error()}
			}
		} else {
			fmt.Fprintln(out, strings.TrimSpace(whatIfSummary))
			writeNextRemediationText(out, next)
		}
		if report.Decision == runtime.DecisionBlock {
			return commitOutput(closeOutput, &CLIError{ExitCode: 2, Message: ""})
		}
		return nil
	}

	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(plan); err != nil {
			return &CLIError{ExitCode: 1, Message: prefix + "json encode: " + err.Error()}
		}
	} else {
		writeOpenPoints(out, open)
		fmt.Fprint(out, runtime.RenderFixPlanText(plan))
	}

	if len(open) > 0 && !slices.ContainsFunc(report.Violations, runtime.Violation.IsBlocking) {
		return commitOutput(closeOutput, &CLIError{ExitCode: 3})
	}
	if report.Decision == runtime.DecisionBlock {
		return commitOutput(closeOutput, &CLIError{ExitCode: 2, Message: ""})
	}
	return nil
}

// whatIfRemediation is the answer of `reconc next` to a what-if question.
type whatIfRemediation struct {
	*runtime.Remediation
	WhatIf bool `json:"what_if"`
}

// runNext shows the first open step, or with --all the plan of every step.
func runNext(args []string, reconcVersion string, stdout, stderr io.Writer) error {
	if index := slices.Index(args, "--all"); index >= 0 {
		return runFixCommand("next", slices.Delete(slices.Clone(args), index, index+1), false, reconcVersion, stdout, stderr)
	}
	if hasExplicitNextEvidence(args) {
		return runFixCommand("next", args, true, reconcVersion, stdout, stderr)
	}
	return runCandidateNext(args, stdout)
}

func hasExplicitNextEvidence(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--read", "--write", "--command", "--command-success", "--command-failure", "--claim":
			return true
		}
	}
	return false
}

func runCandidateNext(args []string, stdout io.Writer) (resultErr error) {
	repo := repositoryRoot(".")
	repoSet := false
	jsonOut := false
	outputPath := ""
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch arg {
		case "--json":
			jsonOut = true
		case "--output":
			value, ok := nextArgValue(args, &index, arg, argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc next: --output requires a path"}
			}
			outputPath = value
		default:
			if strings.HasPrefix(arg, "-") {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc next: unknown flag %q", arg)}
			}
			if repoSet {
				return &CLIError{ExitCode: 1, Message: "reconc next: accepts at most one repo path"}
			}
			repo = repositoryRoot(arg)
			repoSet = true
		}
	}

	candidate, err := capturePolicyDecisionCandidate(repo)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc next: capture candidate: " + err.Error()}
	}
	out, closeOutput, err := teeToFile(stdout, outputPath)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc next: open output file: " + err.Error()}
	}
	defer joinOutputCloseError(&resultErr, closeOutput)

	record, found, err := policyproof.LoadLatest(candidate.RepoRoot)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc next: load latest policy decision: " + err.Error()}
	}
	// A blocking CI decision for exactly this candidate judged a range or an
	// index that the candidate evaluation below does not see.
	if found && strings.HasPrefix(record.Event, "ci") && candidate.Fingerprint == record.CandidateFingerprint && record.Report.Decision == runtime.DecisionBlock {
		if record.Event == stagedCIDecisionEvent && candidate.WorktreeMatchesIndex {
			runtime.AttachStagedCommandRemediation(record.Report)
		}
		return writeNextStep(out, closeOutput, record.Report, candidate.RepoRoot, jsonOut)
	}
	completion, err := completiongate.Evaluate(candidate.RepoRoot, completiongate.Options{Candidate: &candidate})
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc next: " + err.Error()}
	}
	if completion.OK {
		if jsonOut {
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			return encoder.Encode(map[string]interface{}{"state": "clear", "remediation": nil})
		}
		fmt.Fprintln(out, "No remediation needed. Finish with `reconc done`.")
		return nil
	}
	if completion.Decision == "open" {
		if jsonOut {
			if err := json.NewEncoder(out).Encode(completion); err != nil {
				return &CLIError{ExitCode: 1, Message: "reconc next: " + err.Error()}
			}
		} else {
			renderCompletionBlock(out, completion)
		}
		return commitOutput(closeOutput, &CLIError{ExitCode: 3})
	}
	failed := completion.FirstFailure()
	if completion.PolicyReport != nil && completion.PolicyReport.Decision == runtime.DecisionBlock &&
		(strings.HasPrefix(failed.ID, "policy/current/") || strings.HasPrefix(failed.ID, completiongate.ChallengeCheckPrefix)) {
		if !jsonOut {
			writeOpenPoints(out, takeOpenPoints(completion.PolicyReport))
		} else {
			takeOpenPoints(completion.PolicyReport)
		}
		return writeNextStep(out, closeOutput, completion.PolicyReport, candidate.RepoRoot, jsonOut)
	}
	if jsonOut {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(map[string]string{
			"state": "blocked", "check": failed.ID, "detail": failed.Detail, "next_action": completion.NextAction,
		}); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc next: json encode: " + err.Error()}
		}
	} else {
		style := newTextStyler(out)
		fmt.Fprintf(out, "next: [blocking] %s\nwhy: %s\ndo: %s\n", style.ruleID(failed.ID), failed.Detail, completion.NextAction)
	}
	return commitOutput(closeOutput, &CLIError{ExitCode: 2, Message: ""})
}

// takeOpenPoints removes what a checked handoff left open. The other
// requirements are the next steps, the open points stay visible beside them.
func takeOpenPoints(report *runtime.CheckReport) []string {
	var open []string
	var pending []runtime.Violation
	for _, violation := range report.Violations {
		if detail := agentsession.OpenDetail(report.RepoRoot, "", violation); detail != "" {
			open = append(open, violation.RuleID+": "+detail)
			continue
		}
		pending = append(pending, violation)
	}
	if len(open) > 0 {
		report.Violations = pending
	}
	return open
}

func writeOpenPoints(out io.Writer, open []string) {
	for _, point := range open {
		fmt.Fprintln(out, "open:", point)
	}
}

func writeNextStep(out io.Writer, closeOutput func(bool) error, report *runtime.CheckReport, repo string, jsonOut bool) error {
	attachClaimRemediation(report, repo)
	next := nextRemediation(runtime.BuildFixPlan(report))
	if next == nil {
		return &CLIError{ExitCode: 1, Message: "reconc next: blocking decision contains no remediation"}
	}
	if jsonOut {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(next); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc next: json encode: " + err.Error()}
		}
	} else {
		writeNextRemediationText(out, next)
	}
	return commitOutput(closeOutput, &CLIError{ExitCode: 2, Message: ""})
}

// runCan implements `reconc can write <path> [repo] [--json|--why]` (W41).
//
// Ultra-terse binary yes/no. Designed for fast-path agent decisions
// before writing a file.
//
// Default text output:
//
//	yes
//	no: <rule-id> <recommended_action>
//
// Exit codes: 0 = yes, 2 = no, 1 = error.
func runCan(args []string, reconcVersion string, stdout, stderr io.Writer) error {
	if len(args) < 2 {
		return &CLIError{ExitCode: 1, Message: "reconc can: usage: reconc can write <path> [repo] [--why|--json]"}
	}
	action := args[0]
	path := args[1]
	repo := repositoryRoot(".")
	repoSet := false
	showWhy := false
	jsonOut := false
	for i := 2; i < len(args); i++ {
		a := args[i]
		switch a {
		case "--why":
			showWhy = true
		case "--json":
			jsonOut = true
		default:
			if len(a) > 0 && a[0] == '-' {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc can: unknown flag %q", a)}
			}
			if repoSet {
				return &CLIError{ExitCode: 1, Message: "reconc can: expected at most one repo path"}
			}
			repo = repositoryRoot(a)
			repoSet = true
		}
	}

	if action != "write" {
		return &CLIError{ExitCode: 1, Message: "reconc can: action must be 'write' (other actions not yet supported)"}
	}
	if strings.TrimSpace(path) == "" {
		return &CLIError{ExitCode: 1, Message: "reconc can: the path is empty"}
	}

	inputs := runtime.Empty()
	inputs.WritePaths = []string{path}
	if !repoSet {
		inputs.WritePaths = fromHere(repo, path)
	}
	startCan := time.Now()
	evaluator := runtime.NewEvaluator()
	report, err := evaluator.CheckRepoPolicyForPreWrite(repo, inputs)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc can: " + err.Error()}
	}
	if report.Decision != runtime.DecisionBlock {
		if err := requireBoundApproval(evaluator, report, inputs); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc can: " + err.Error()}
		}
	}
	if err := maybeAudit("can", report, reconcVersion, startCan); err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc can: append audit evidence: " + err.Error()}
	}

	yes := report.Decision != runtime.DecisionBlock
	if jsonOut {
		payload := map[string]interface{}{
			"yes":      yes,
			"what_if":  true,
			"decision": report.Decision,
			"action":   action,
			"path":     path,
		}
		if !yes && len(report.Violations) > 0 {
			v := report.Violations[0]
			payload["rule_id"] = v.RuleID
			payload["why"] = v.Explanation
			payload["recommended_action"] = v.RecommendedAction
			payload["message"] = v.Message
		}
		enc := json.NewEncoder(stdout)
		_ = enc.Encode(payload)
	} else {
		style := newTextStyler(stdout)
		if yes {
			fmt.Fprintln(stdout, style.decision("yes"))
		} else {
			v := report.Violations[0]
			fmt.Fprintf(stdout, "%s: %s %s\n", style.decision("no"), style.ruleID(v.RuleID), v.Advice())
			if showWhy {
				fmt.Fprintf(stdout, "why: %s\n", v.Explanation)
			}
		}
	}

	if !yes {
		return &CLIError{ExitCode: 2, Message: ""}
	}
	return nil
}

// requireBoundApproval turns the report into a refusal when a rule admits the
// write only with a signed approval, as the hook does before the write.
func requireBoundApproval(evaluator *runtime.Evaluator, report *runtime.CheckReport, inputs runtime.ExecutionInputs) error {
	compiled, _, err := evaluator.CurrentCompiledPolicyEvaluator(report.RepoRoot)
	if err != nil {
		return err
	}
	normalized, err := runtime.NormalizeReplayInputs(report.RepoRoot, inputs)
	if err != nil {
		return err
	}
	rules, err := compiled.BoundApprovalRuleIDs(report.RepoRoot, normalized.WritePaths)
	if err != nil || len(rules) == 0 {
		return err
	}
	report.Decision = runtime.DecisionBlock
	report.Violations = []runtime.Violation{{
		RuleID: rules[0], Kind: policy.KindRequireClaim, Mode: policy.ModeBlock, MatchedPaths: normalized.WritePaths,
		Explanation:       "Rule '" + rules[0] + "' admits this change only with a signed approval of the operator for exactly this write.",
		RecommendedAction: "Ask the operator for a signed approval of this change.",
	}}
	return nil
}

func nextRemediation(plan *runtime.FixPlan) *runtime.Remediation {
	if plan == nil || len(plan.Remediations) == 0 {
		return nil
	}
	for i := range plan.Remediations {
		if plan.Remediations[i].Priority == "blocking" {
			return &plan.Remediations[i]
		}
	}
	return &plan.Remediations[0]
}

// beforeWriteRemediation answers a question about a write that has not happened:
// what forbids it or has to come first goes before what follows it.
func beforeWriteRemediation(plan *runtime.FixPlan, next *runtime.Remediation) *runtime.Remediation {
	for _, kind := range []policy.Kind{policy.KindDenyWrite, policy.KindRequireRead} {
		for i := range plan.Remediations {
			if one := &plan.Remediations[i]; one.Priority == "blocking" && one.Kind == kind {
				return one
			}
		}
	}
	return next
}

func writeNextRemediationText(writer io.Writer, remediation *runtime.Remediation) {
	if remediation == nil {
		fmt.Fprintln(writer, "No remediation needed.")
		return
	}
	style := newTextStyler(writer)
	fmt.Fprintf(writer, "next: [%s|%s] %s\n", remediation.Priority, remediation.Kind, style.ruleID(remediation.RuleID))
	fmt.Fprintf(writer, "why: %s\n", remediation.Why)
	fmt.Fprintf(writer, "do: %s\n", remediation.Advice())
}

func renderCheckText(r *runtime.CheckReport, w io.Writer) {
	style := newTextStyler(w)
	fmt.Fprintf(w, "Decision:  %s\n", style.decision(string(r.Decision)))
	fmt.Fprintf(w, "Repo:      %s\n", r.RepoRoot)
	fmt.Fprintf(w, "Lockfile:  %s\n", r.LockfilePath)
	fmt.Fprintf(w, "Default:   %s\n", r.DefaultMode)
	fmt.Fprintf(w, "Summary:   %s\n", r.Summary)
	if r.NextAction != "" {
		fmt.Fprintf(w, "Next:      %s\n", r.NextAction)
	}
	if r.ViolationCount == 0 {
		return
	}
	fmt.Fprintf(w, "\nViolations (%d total, %d blocking):\n", r.ViolationCount, r.BlockingViolationCount)
	for i, v := range r.Violations {
		fmt.Fprintf(w, "  %d. [%s | %s] %s\n", i+1, v.Mode, v.Kind, style.ruleID(v.RuleID))
		fmt.Fprintf(w, "     %s\n", v.Explanation)
		fmt.Fprintf(w, "     -> %s\n", v.Advice())
	}
}
