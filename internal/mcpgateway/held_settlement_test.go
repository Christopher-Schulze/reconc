package mcpgateway

import (
	"context"
	"testing"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/actionledger"
)

// One append fails after the approval transition was recorded, as when another
// gateway holds the ledger lock for too long. The next attempt completes the
// call, and later calls are not refused for it.
func TestPostApprovalCleanupSurvivesOneFailedAppend(t *testing.T) {
	harness, diagnostics := newDenialRecoveryHarness(t, action.PhasePostResult, action.DecisionRequireApproval)
	gateway, ctx := harness.gateway, context.Background()
	prepareDetachedPendingApprovals(t, gateway, action.PhasePostResult, 1)
	restore := obstructRecoveryLedger(t, gateway)
	if err := gateway.shutdownPending(ctx); err == nil {
		t.Fatal("the cleanup ignored a missing ledger")
	}
	restore()
	for _, cleanup := range gateway.pendingShutdownCleanup {
		if cleanup.approvalRecorded {
			continue
		}
		call := callFromPending(cleanup.pending)
		if err := call.ledger.approval(ctx, call.decision, cleanup.result.Evidence); err != nil {
			t.Fatal(err)
		}
		cleanup.approvalRecorded = true
	}
	restore = obstructRecoveryLedger(t, gateway)
	if err := gateway.shutdownPending(ctx); err == nil {
		t.Fatal("the cleanup ignored a missing ledger")
	}
	restore()
	if err := gateway.shutdownPending(ctx); err != nil {
		t.Fatalf("the cleanup does not recover: %v\n%s", err, diagnostics)
	}
	_, report, err := gateway.ledger.Snapshot(ctx)
	if err != nil || report.Integrity != actionledger.StatusVerified || !report.CallsComplete {
		t.Fatalf("ledger = %+v, %v", report, err)
	}
}
