package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/actionstate"
	"reconc.dev/reconc/internal/retention"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

const (
	actionReconcileCommand      = "action reconcile"
	actionReconcileReportFormat = "1"
	actionReconcileUsage        = "Usage: reconc action reconcile [repo] [--reconc-home PATH] [--json]"
)

type actionReconcileReport struct {
	FormatVersion string                `json:"format_version"`
	Repository    string                `json:"repository"`
	Closed        []actionReconcileCall `json:"closed"`
}

type actionReconcileCall struct {
	CallID         string                        `json:"call_id"`
	PreviousStatus actionstate.ReservationStatus `json:"previous_status"`
	BudgetIDs      []string                      `json:"budget_ids"`
}

func runActionReconcile(args []string, stdout io.Writer) error {
	repository, home, jsonOutput := "", "", false
	seen := make(map[string]bool)
	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch {
		case isHelpFlag(argument):
			_, err := fmt.Fprintf(stdout, "%s\nClose calls that a stopped MCP gateway left open and return their concurrency slots.\n", actionReconcileUsage)
			return err
		case argument == "--json" || argument == "--reconc-home":
			if seen[argument] {
				return actionLogCLIError(actionReconcileCommand, argument+" may be specified only once")
			}
			seen[argument] = true
			if argument == "--json" {
				jsonOutput = true
				continue
			}
			value, ok := nextActionLogValue(args, &index, argument)
			if !ok || value == "" {
				return actionLogCLIError(actionReconcileCommand, "--reconc-home requires one path")
			}
			home = value
		case strings.HasPrefix(argument, "-"):
			return actionLogCLIError(actionReconcileCommand, fmt.Sprintf("unknown flag %q", argument))
		case repository != "":
			return actionLogCLIError(actionReconcileCommand, "accepts one repository")
		default:
			repository = argument
		}
	}
	if repository == "" {
		repository = "."
	}
	report, err := reconcileAbandonedActions(context.Background(), repository, home)
	if errors.Is(err, actionstate.ErrGatewayActive) {
		return actionLogCLIError(actionReconcileCommand, err.Error()+"; stop it, then run this command again")
	}
	if err != nil {
		return actionLogCLIError(actionReconcileCommand, err.Error())
	}
	if jsonOutput {
		if err := json.NewEncoder(stdout).Encode(report); err != nil {
			return actionLogCLIError(actionReconcileCommand, "write JSON output: "+err.Error())
		}
		return nil
	}
	var text strings.Builder
	if len(report.Closed) == 0 {
		text.WriteString("No open calls. Nothing to do.\n")
	} else {
		fmt.Fprintf(&text, "Closed %d open call(s). Concurrency slots are free; the reserved budget stays charged because the outcome is unknown.\n", len(report.Closed))
		for _, call := range report.Closed {
			fmt.Fprintf(&text, "  %s  was %s  budgets: %s\n", call.CallID, call.PreviousStatus, strings.Join(call.BudgetIDs, ", "))
		}
	}
	if _, err := io.WriteString(stdout, text.String()); err != nil {
		return actionLogCLIError(actionReconcileCommand, "write output: "+err.Error())
	}
	return nil
}

func reconcileAbandonedActions(ctx context.Context, repository, home string) (report actionReconcileReport, resultErr error) {
	root, err := agentsession.ResolveRepoRoot(repository)
	if err != nil {
		return report, err
	}
	resolvedHome, err := actionstate.ResolveHome(home)
	if err != nil {
		return report, err
	}
	report = actionReconcileReport{
		FormatVersion: actionReconcileReportFormat, Repository: root, Closed: []actionReconcileCall{},
	}
	state := filepath.Join(retention.ProjectDir(resolvedHome, root), "action", "state.json")
	if _, err := os.Lstat(state); errors.Is(err, os.ErrNotExist) {
		return report, nil
	} else if err != nil {
		return report, fmt.Errorf("inspect action state: %w", err)
	}
	lease, err := actionstate.AcquireRecoveryKey(ctx, resolvedHome)
	if err != nil {
		return report, err
	}
	defer func() { resultErr = errors.Join(resultErr, lease.Close()) }()
	store, err := actionstate.OpenStore(actionstate.StoreOptions{Home: resolvedHome, Repository: root, KeyLease: lease})
	if err != nil {
		return report, err
	}
	closed, err := store.RecoverAbandoned(ctx)
	if err != nil {
		return report, err
	}
	for _, reservation := range closed {
		report.Closed = append(report.Closed, actionReconcileCall{
			CallID: reservation.CallID, PreviousStatus: reservation.Status, BudgetIDs: reservation.BudgetIDs,
		})
	}
	return report, nil
}
