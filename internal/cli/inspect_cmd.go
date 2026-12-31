package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"reconc.dev/reconc/internal/compiler"
	"reconc.dev/reconc/internal/completiongate"
	"reconc.dev/reconc/internal/hooks"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/parser"
	"reconc.dev/reconc/internal/runtime/agentsession"
	"reconc.dev/reconc/internal/tui"
	"reconc.dev/reconc/internal/usercli"
)

const maxCLILockfileBytes = 16 << 20

// runDoctor implements `reconc doctor [repo] [--json]`.
//
// The default doctor path runs discovery checks. Deep mode adds source parsing,
// lockfile validation, hook checks, and release-readiness diagnostics.
func runDoctor(args []string, version string, stdout, stderr io.Writer) (resultErr error) {
	repo := repositoryRoot(".")
	repoSet := false
	deep := false
	global := false
	jsonOut := false
	outputPath := ""
	i := 0
	for i < len(args) {
		a := args[i]
		switch a {
		case "--deep":
			deep = true
		case "--global":
			global = true
		case "--json":
			jsonOut = true
		case "--output":
			val, ok := nextArgValue(args, &i, a, argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc doctor: --output requires a path"}
			}
			outputPath = val
		default:
			if len(a) > 0 && a[0] == '-' {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc doctor: unknown flag %q", a)}
			}
			if repoSet {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc doctor: unexpected argument %q", a)}
			}
			repo = repositoryRoot(a)
			repoSet = true
		}
		i++
	}

	if global {
		if deep || repoSet {
			return &CLIError{ExitCode: 1, Message: "reconc doctor: --global cannot be combined with --deep or a repository operand"}
		}
		report, err := usercli.DiagnoseGlobal(version)
		if err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc doctor: " + err.Error()}
		}
		out, closeOutput, err := teeToFile(stdout, outputPath)
		if err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc doctor: open output file: " + err.Error()}
		}
		defer joinOutputCloseError(&resultErr, closeOutput)
		if jsonOut {
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			if err := encoder.Encode(report); err != nil {
				return &CLIError{ExitCode: 1, Message: "reconc doctor: json encode: " + err.Error()}
			}
		} else {
			renderGlobalDoctorText(out, report)
		}
		if report.Blocking() {
			return commitOutput(closeOutput, &CLIError{ExitCode: 1, Message: ""})
		}
		return nil
	}

	if deep {
		report, err := buildDoctorDeepReport(repo, version)
		if err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc doctor: " + err.Error()}
		}
		out, closeOutput, err := teeToFile(stdout, outputPath)
		if err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc doctor: open output file: " + err.Error()}
		}
		defer joinOutputCloseError(&resultErr, closeOutput)

		if jsonOut {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			if err := enc.Encode(report); err != nil {
				return &CLIError{ExitCode: 1, Message: "reconc doctor: json encode: " + err.Error()}
			}
		} else {
			renderDoctorDeepText(report, out)
		}
		if report.hasFail() {
			return commitOutput(closeOutput, &CLIError{ExitCode: 1, Message: ""})
		}
		return nil
	}

	result, err := ingest.DiscoverPolicyRepo(repo)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc doctor: " + err.Error()}
	}
	out, closeOutput, err := teeToFile(stdout, outputPath)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc doctor: open output file: " + err.Error()}
	}
	defer joinOutputCloseError(&resultErr, closeOutput)

	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(result); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc doctor: json encode: " + err.Error()}
		}
		return nil
	}

	if err := renderDoctorText(result, out); err != nil || !result.Discovered {
		return err
	}
	if note := olderHookBinary(result.RepoRoot, version); note != "" {
		fmt.Fprintf(out, "  Note: %s.\n", note)
	}
	return nil
}

func renderGlobalDoctorText(stdout io.Writer, report *usercli.GlobalDiagnostic) {
	fmt.Fprintln(stdout, "reconc doctor --global")
	fmt.Fprintf(stdout, "Status: %s\n", report.Status)
	if report.Owner == nil {
		fmt.Fprintln(stdout, "Owner: unowned")
	} else {
		fmt.Fprintf(stdout, "Owner: %s\n", *report.Owner)
	}
	fmt.Fprintf(stdout, "Running: %s\n", report.RunningPath)
	if report.ResolvedPath == nil {
		fmt.Fprintln(stdout, "PATH: unresolved")
	} else {
		fmt.Fprintf(stdout, "PATH: %s\n", *report.ResolvedPath)
	}
	for _, check := range report.Checks {
		fmt.Fprintf(stdout, "[%s] %s: %s\n", strings.ToUpper(check.Status), check.Name, check.Detail)
	}
	fmt.Fprintf(stdout, "Next: %s\n", report.NextAction)
}

// runStatus implements `reconc status [repo] [--json]`.
//
// One-line policy health summary. Returns exit 0 always (it's a
// diagnostic, not an enforcement command).
func runStatus(args []string, version string, stdout, stderr io.Writer) (resultErr error) {
	repo := repositoryRoot(".")
	repoSet := false
	jsonOut := false
	outputPath := ""
	i := 0
	for i < len(args) {
		a := args[i]
		switch a {
		case "--json":
			jsonOut = true
		case "--output":
			val, ok := nextArgValue(args, &i, a, argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc status: --output requires a path"}
			}
			outputPath = val
		default:
			if len(a) > 0 && a[0] == '-' {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc status: unknown flag %q", a)}
			}
			if repoSet {
				return &CLIError{ExitCode: 1, Message: "reconc status: expected at most one repo path"}
			}
			repo = repositoryRoot(a)
			repoSet = true
		}
		i++
	}

	discovery, err := ingest.DiscoverPolicyRepo(repo)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc status: " + err.Error()}
	}

	healthy := false
	ruleCount := 0
	sourceCount := 0
	lockfileFresh := false
	lockfileOutdated := false
	defaultMode := ""
	issues := []string{}
	var openPoints []string

	if !discovery.Discovered {
		issues = append(issues, "no policy markers found; run `reconc init`")
	} else {
		snapshot, err := inspectSessionPolicy(discovery)
		if snapshot != nil && snapshot.validation != nil {
			sourceCount = snapshot.validation.sourceCount
		}
		if err != nil {
			issues = append(issues, err.Error())
		} else {
			ruleCount = snapshot.lockSummary.RuleCount
			sourceCount = snapshot.lockSummary.SourceCount
			defaultMode = string(snapshot.lockSummary.DefaultMode)
			lockfileOutdated = snapshot.lockSummary.Outdated
			lockfileFresh = true
			healthy = true
		}
		if _, session, err := agentsession.HandoffSession(discovery.RepoRoot); err == nil {
			if session.UncertifiedTermination || len(session.Handoffs) > 0 {
				report, err := completiongate.Evaluate(discovery.RepoRoot, completiongate.Options{})
				if session.UncertifiedTermination && (err != nil || !report.OK && report.Decision != "open") {
					issues = append(issues, "the last Stop released work without proof; run `reconc done .`")
				}
				if err != nil {
					issues = append(issues, "cannot verify the finished work: "+err.Error())
				} else {
					for _, check := range report.Checks {
						if check.Status == completiongate.StatusOpen {
							openPoints = append(openPoints, check.Detail)
						}
					}
				}
			}
		}
	}
	agents := agentHookSummary{}
	if discovery.Discovered {
		if agents, err = summarizeAgentHooks(discovery.RepoRoot); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc status: " + err.Error()}
		}
		healthy = healthy && len(agents.broken) == 0
		issues = append(issues, agents.broken...)
	}

	olderBinary := ""
	var noted []string
	if discovery.Discovered {
		if lockfileFresh {
			noted = openTestLines(discovery.RepoRoot, openPoints...)
		}
		olderBinary = olderHookBinary(discovery.RepoRoot, version)
	}
	pausedUntil := ""
	if pause, err := agentsession.ReadHookPauseStatus(discovery.RepoRoot, time.Now()); discovery.Discovered && err == nil && pause.Active {
		pausedUntil = pause.ExpiresAt
	}

	out, closeOutput, err := teeToFile(stdout, outputPath)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc status: open output file: " + err.Error()}
	}
	defer joinOutputCloseError(&resultErr, closeOutput)

	if jsonOut {
		payload := map[string]interface{}{
			"repo_root":                  discovery.RepoRoot,
			"discovered":                 discovery.Discovered,
			"healthy":                    healthy,
			"rule_count":                 ruleCount,
			"source_count":               sourceCount,
			"lockfile_fresh":             lockfileFresh,
			"default_mode":               defaultMode,
			"issues":                     issues,
			"mcp_gateway_scope":          "explicit_routes_only",
			"mcp_external_configuration": "not_inspected",
			"mcp_bypass_routes":          "unenforced",
		}
		if len(openPoints) > 0 {
			payload["open"] = openPoints
		}
		if len(noted) > 0 {
			payload["open_tests"] = noted
		}
		if olderBinary != "" {
			payload["hook_binary"] = olderBinary
		}
		if pausedUntil != "" {
			payload["hooks_paused_until"] = pausedUntil
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(payload); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc status: json encode: " + err.Error()}
		}
		return nil
	}

	icon := "ISSUE"
	if healthy {
		icon = "OK"
	}
	parts := []string{
		fmt.Sprintf("%d rules", ruleCount),
		fmt.Sprintf("%d sources", sourceCount),
	}
	if lockfileOutdated {
		parts = append(parts, "policy unchanged since the lockfile was written; `reconc refresh .` updates the file")
	} else if lockfileFresh {
		parts = append(parts, "lockfile fresh")
	} else if discovery.Discovered {
		parts = append(parts, "lockfile stale or missing")
	}
	if len(issues) > 0 {
		parts = append(parts, fmt.Sprintf("%d issue(s): %s", len(issues), issues[0]))
	}
	if discovery.Discovered {
		parts = append(parts, agents.parts()...)
	}
	if olderBinary != "" {
		parts = append(parts, olderBinary)
	}
	fmt.Fprintf(out, "[%s] %s\n", icon, strings.Join(parts, ", "))
	if pausedUntil != "" {
		fmt.Fprintf(out, "paused: the hooks block nothing until %s; `reconc hook resume` ends it\n", pausedUntil)
	}
	for _, point := range openPoints {
		fmt.Fprintln(out, "open:", point)
	}
	writeOpenTests(out, noted)
	return nil
}

// agentHookSummary is what a person wants to know about the agent hooks of a
// checkout: who is connected, and what cannot run, for example in a fresh clone.
type agentHookSummary struct {
	connected []string
	// lastSeen and lastKind name the newest event of any connected agent.
	lastSeen, lastKind string
	// broken are hooks that cannot run or that the host skips.
	broken []string
	// hints are steps in the host that Reconc cannot see.
	hints    []string
	outdated int
}

func summarizeAgentHooks(repo string) (agentHookSummary, error) {
	summary := agentHookSummary{}
	reports, err := hooks.InspectPlatforms(repo)
	if err != nil {
		return summary, err
	}
	liveness, livenessErr := agentsession.ReadHookLiveness(repo)
	for _, report := range reports {
		switch {
		case report.State == hooks.StateAbsent || report.State == hooks.StateUnsupported:
			continue
		case report.Outdated():
			summary.outdated++
		case report.State == hooks.StateDegraded:
			summary.broken = append(summary.broken, fmt.Sprintf("%s hook does not work: %s; %s", report.Kind, report.Detail, report.Advice()))
			continue
		case report.Skipped():
			issue := fmt.Sprintf("check the hooks of %s: %s", report.Kind, report.Detail)
			if advice := report.Advice(); advice != "" {
				issue += "; " + advice
			}
			summary.broken = append(summary.broken, issue)
			continue
		}
		if hint := report.Hint(); hint != "" {
			summary.hints = append(summary.hints, hint)
		}
		if report.Kind == hooks.KindGitPreCommit {
			continue
		}
		summary.connected = append(summary.connected, report.Kind)
		if live := liveness[hookRuntimeName(report.Kind)]; livenessErr == nil && live.LastSeen > summary.lastSeen {
			summary.lastSeen, summary.lastKind = live.LastSeen, report.Kind
		}
	}
	return summary, nil
}

// parts are the pieces of the one status line.
func (summary agentHookSummary) parts() []string {
	parts := []string{}
	switch count := len(summary.connected); {
	case count == 0 && len(summary.broken) == 0:
		return []string{"no agent connected; run `reconc hook install AGENT`"}
	case count > 3:
		parts = append(parts, fmt.Sprintf("%d agents connected", count))
	case count > 0:
		parts = append(parts, "agents: "+strings.Join(summary.connected, ", "))
	}
	switch {
	case summary.lastSeen != "":
		parts = append(parts, "last event "+eventAge(summary.lastSeen)+" from "+summary.lastKind)
	case len(summary.connected) > 0:
		parts = append(parts, "no event seen yet")
	}
	if summary.outdated > 0 {
		parts = append(parts, fmt.Sprintf("%d hook(s) of another Reconc version; `reconc hook install --outdated .` renews them", summary.outdated))
	}
	return parts
}

// eventAge tells how long ago an event was, or its time when it is not in the
// past. Each route records its time at most every six hours.
func eventAge(lastSeen string) string {
	seen, err := time.Parse(time.RFC3339, lastSeen)
	age := time.Since(seen)
	switch {
	case err != nil || age < 0:
		return lastSeen
	case age < 6*time.Hour:
		return "within the last 6 hours"
	case age < 48*time.Hour:
		return fmt.Sprintf("%d hours ago", int(age.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(age.Hours()/24))
}

// runTUI implements `reconc tui [repo] [--json]`.
//
// This is a dependency-free terminal dashboard: it gives a useful inspection
// view without pulling in a framework or making daily usage heavier.
func runTUI(args []string, stdout, stderr io.Writer) (resultErr error) {
	repo := repositoryRoot(".")
	repoSet := false
	jsonOut := false
	outputPath := ""
	i := 0
	for i < len(args) {
		a := args[i]
		switch a {
		case "--json":
			jsonOut = true
		case "--output":
			val, ok := nextArgValue(args, &i, a, argValueNoLeadingDash)
			if !ok {
				return &CLIError{ExitCode: 1, Message: "reconc tui: --output requires a path"}
			}
			outputPath = val
		default:
			if len(a) > 0 && a[0] == '-' {
				return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc tui: unknown flag %q", a)}
			}
			if repoSet {
				return &CLIError{ExitCode: 1, Message: "reconc tui: expected at most one repo path"}
			}
			repo = repositoryRoot(a)
			repoSet = true
		}
		i++
	}

	view, err := tui.Build(repo)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc tui: " + err.Error()}
	}
	out, closeOutput, err := teeToFile(stdout, outputPath)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc tui: open output file: " + err.Error()}
	}
	defer joinOutputCloseError(&resultErr, closeOutput)

	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(view); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc tui: json encode: " + err.Error()}
		}
		return nil
	}
	width := 0
	if columns, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && columns >= 20 && columns <= 1000 {
		width = columns
	}
	fmt.Fprint(out, tui.RenderTextWidth(view, width))
	return nil
}

type readOnlyPolicyValidation struct {
	ruleCount    int
	sourceCount  int
	sourceDigest string
	conflicts    int
}

func validatePolicyReadOnly(repoRoot string) (*readOnlyPolicyValidation, error) {
	bundle, err := ingest.LoadPolicySources(repoRoot)
	if err != nil {
		return nil, err
	}
	parsed, err := parser.ParseRuleDocuments(bundle)
	if err != nil {
		return nil, err
	}
	return validatePolicyReadOnlySnapshot(bundle, parsed)
}

func validatePolicyReadOnlySnapshot(bundle *ingest.SourceBundle, parsed *parser.ParsedPolicy) (*readOnlyPolicyValidation, error) {
	if bundle == nil {
		return nil, fmt.Errorf("policy source bundle is nil")
	}
	if parsed == nil {
		return nil, fmt.Errorf("parsed policy is nil")
	}
	conflicts := compiler.DetectConflicts(parsed.Rules)
	sourceDigest, err := compiler.ComputeSourceDigest(bundle)
	if err != nil {
		return nil, fmt.Errorf("compute source digest: %w", err)
	}
	return &readOnlyPolicyValidation{
		ruleCount:    len(parsed.Rules),
		sourceCount:  len(bundle.Sources),
		sourceDigest: sourceDigest,
		conflicts:    len(conflicts),
	}, nil
}

func renderDoctorText(r ingest.DiscoveryResult, w io.Writer) error {
	fmt.Fprintf(w, "reconc doctor (which policy files were found)\n")
	fmt.Fprintf(w, "  start path:  %s\n", r.StartPath)
	fmt.Fprintf(w, "  repo root:   %s\n", r.RepoRoot)
	fmt.Fprintf(w, "  discovered:  %v\n", r.Discovered)
	fmt.Fprintf(w, "  entry file:  %s\n", renderEntryFile(r))
	fmt.Fprintf(w, "  config:      %s\n", renderOptional(r.ConfigPath))
	fmt.Fprintf(w, "  policies:    %d file(s)\n", len(r.PolicyPaths))
	fmt.Fprintf(w, "  lockfile:    %s\n", renderOptional(r.LockfilePath))
	if warnings := ingest.NotableWarnings(r.Warnings); len(warnings) > 0 {
		fmt.Fprintf(w, "  warnings (%d):\n", len(warnings))
		for _, wn := range warnings {
			fmt.Fprintf(w, "    - %s\n", wn)
		}
	}
	fmt.Fprintln(w, "  `reconc doctor --deep` checks the lockfile, the hooks and the rules.")
	return nil
}

func renderEntryFile(r ingest.DiscoveryResult) string {
	// Prefer AGENTS.md, then start.md, then CLAUDE.md (legacy).
	if r.AgentsPath != nil {
		return *r.AgentsPath
	}
	if r.StartMDPath != nil {
		return *r.StartMDPath
	}
	if r.ClaudePath != nil {
		return *r.ClaudePath + " (legacy)"
	}
	return "<none>"
}

func renderOptional(p *string) string {
	if p == nil {
		return "<not present>"
	}
	return *p
}
