package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"reconc.dev/reconc/internal/hooks"
)

type hookRenewal struct {
	*hooks.InstallReport
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

// runHookRenew implements `reconc hook install --outdated [repo] [--json]`. It
// installs every connected hook again that another Reconc version wrote.
func runHookRenew(args []string, version string, stdout, stderr io.Writer) error {
	repo, repoSet, jsonOut := repositoryRoot("."), false, false
	for _, argument := range args {
		switch {
		case argument == "--outdated":
		case argument == "--json":
			jsonOut = true
		case strings.HasPrefix(argument, "-"):
			return &CLIError{ExitCode: 1, Message: fmt.Sprintf("reconc hook install: %s cannot be combined with --outdated", argument)}
		case repoSet:
			return &CLIError{ExitCode: 1, Message: "reconc hook install: --outdated takes no kind and at most one repo path"}
		default:
			repo, repoSet = repositoryRoot(argument), true
		}
	}
	kinds, err := hooks.OutdatedKinds(repo)
	if err != nil {
		return &CLIError{ExitCode: 1, Message: "reconc hook install: " + err.Error()}
	}
	renewals, failures := make([]hookRenewal, 0, len(kinds)), []error{}
	for _, kind := range kinds {
		report, err := hooks.Install(kind, repo, false)
		if report == nil {
			report = &hooks.InstallReport{Kind: kind}
		}
		renewal := hookRenewal{InstallReport: report, Success: err == nil}
		if err != nil {
			renewal.Error = err.Error()
			failures = append(failures, fmt.Errorf("%s: %w", kind, err))
		}
		renewals = append(renewals, renewal)
	}
	if jsonOut {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(struct {
			Hooks []hookRenewal `json:"hooks"`
		}{renewals}); err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc hook install: json encode: " + err.Error()}
		}
	} else {
		summary, err := summarizeAgentHooks(repo)
		if err != nil {
			return &CLIError{ExitCode: 1, Message: "reconc hook install: " + err.Error()}
		}
		// What no renewal repairs.
		left := summary.broken
		if note := olderHookBinary(repo, version); note != "" {
			left = append(left, note)
		}
		if len(renewals) > 0 || len(left) == 0 {
			writeHookRenewals(stdout, renewals)
		}
		for _, issue := range left {
			fmt.Fprintf(stdout, "Not renewed: %s\n", issue)
		}
	}
	for _, renewal := range renewals {
		for _, edit := range renewal.DroppedUserEdits {
			fmt.Fprintf(stderr, "reconc hook install: %s: replaced a changed Reconc entry: %s\n", renewal.Kind, edit)
		}
	}
	if len(failures) > 0 {
		return &CLIError{ExitCode: 1, Message: "reconc hook install: " + errors.Join(failures...).Error()}
	}
	return nil
}

func writeHookRenewals(stdout io.Writer, renewals []hookRenewal) {
	if len(renewals) == 0 {
		fmt.Fprintln(stdout, "Every connected hook is current.")
		return
	}
	agents := false
	for _, renewal := range renewals {
		if !renewal.Success {
			fmt.Fprintf(stdout, "%s: failed: %s\n", renewal.Kind, renewal.Error)
			continue
		}
		agents = agents || renewal.Kind != hooks.KindGitPreCommit
		fmt.Fprintf(stdout, "%s: renewed %s\n", renewal.Kind, renewal.TargetPath)
	}
	if agents {
		fmt.Fprintln(stdout, "Next: restart the agents in this repository. A host that asks to trust hooks, such as Codex under /hooks, asks again for the changed ones.")
	}
}
