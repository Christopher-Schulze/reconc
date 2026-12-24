package mcpgateway

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"fmt"
	"testing"
	"time"

	"reconc.dev/reconc/internal/action"
	"reconc.dev/reconc/internal/actionledger"
)

// A call that needs an approval the gateway cannot request is over. Its ledger
// lifecycle must end too.
func TestGatewayClosesACallWhoseApprovalCannotBeRequested(t *testing.T) {
	prepareRawFixture(t, "normal", true)
	privateKey := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x72}, ed25519.SeedSize))
	registry := writeGatewayApprovalRegistry(t, privateKey.Public().(ed25519.PublicKey))
	declared, _ := testGatewayApprovalPlanWithLimits(t, action.PhasePreCall, action.BudgetLimits{CallCount: 100, ApprovalCount: 100})
	source := declared.Plan()
	source.Ledger.Mode = action.LedgerRequired
	plan, err := action.CompilePlan(source)
	if err != nil {
		t.Fatal(err)
	}
	evaluator, err := action.NewEvaluator(plan)
	if err != nil {
		t.Fatal(err)
	}
	harness := newRawGatewayHarnessWithOptions(t, plan, evaluator, rawGatewayOptions{
		approvalAuthorities: registry, approvalPolicyID: "post-result-policy", callTimeout: 30 * time.Second,
	})
	initializeRawGateway(t, harness, gatewayProtocolCurrent)
	for id := 2; id < 2+MaxPendingApprovals+1; id++ {
		answer := harness.exchange(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"echo","arguments":{"value":"v"}}}`, id))
		t.Logf("%d: %.160s", id, answer.Result)
	}
	records, _, err := harness.gateway.ledger.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	statuses, err := actionledger.BuildCallStatuses(records)
	if err != nil {
		t.Fatal(err)
	}
	open := 0
	for _, status := range statuses {
		if !status.TerminalComplete {
			open++
		}
	}
	if len(statuses) != MaxPendingApprovals+1 || open != MaxPendingApprovals {
		t.Fatalf("ledger holds %d calls, %d of them open; want %d and only the %d pending ones open",
			len(statuses), open, MaxPendingApprovals+1, MaxPendingApprovals)
	}
}
