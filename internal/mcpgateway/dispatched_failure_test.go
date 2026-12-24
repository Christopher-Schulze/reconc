package mcpgateway

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"reconc.dev/reconc/internal/action"
)

// Once a call left the gateway, its result must not say that it was not
// dispatched, its reason must name the real cause under a required ledger, and
// an answered error must return the concurrency slot.
func TestGatewayReportsDispatchedFailuresHonestly(t *testing.T) {
	for _, test := range []struct {
		name          string
		mode          string
		budget        bool
		wantReason    action.ReasonCode
		wantDispatch  string
		wantOpenCalls int
	}{
		{name: "error answer", mode: "protocol-error", wantReason: action.ReasonDownstreamError, wantDispatch: "failed"},
		{name: "error answer with budget", mode: "protocol-error", budget: true, wantReason: action.ReasonDownstreamError, wantDispatch: "failed"},
		{name: "server exit", mode: "exit-on-call", wantReason: action.ReasonDownstreamUnknown, wantDispatch: "unknown"},
		{name: "server exit with budget", mode: "exit-on-call", budget: true, wantReason: action.ReasonDownstreamUnknown, wantDispatch: "unknown", wantOpenCalls: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			t.Setenv(fakeProcessEnvironment, "1")
			t.Setenv(fakeMarkerEnvironment, filepath.Join(directory, "invoked"))
			t.Setenv(fakeModeEnvironment, test.mode)
			t.Setenv(fakeCancellationMarkerEnvironment, filepath.Join(directory, "cancelled"))
			plan, evaluator := testGatewayRequiredLedgerPlan(t, test.budget)
			harness := newGatewayLifecycleHarness(t, plan, evaluator, "", "", nil, 5*time.Second)
			result, err := harness.session.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "echo", Arguments: json.RawMessage(`{"value":"hello"}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Reason   action.ReasonCode `json:"reason_code"`
				Dispatch string            `json:"dispatch_status"`
			}
			if err := json.Unmarshal(body, &envelope); err != nil || !result.IsError ||
				envelope.Reason != test.wantReason || envelope.Dispatch != test.wantDispatch {
				t.Fatalf("dispatched failure = %s, %v", body, err)
			}
			status, err := harness.gateway.state.Status(context.Background())
			if err != nil || status.LiveReservations != test.wantOpenCalls {
				t.Fatalf("open reservations = %d, %v; want %d", status.LiveReservations, err, test.wantOpenCalls)
			}
			report, err := harness.gateway.ledger.Verify(context.Background())
			if err != nil || !report.CallsEvaluated {
				t.Fatalf("ledger = %#v, %v", report, err)
			}
			if test.mode == "exit-on-call" {
				_ = harness.Close()
				harness.closeErr = nil
			}
		})
	}
}

func testGatewayRequiredLedgerPlan(t *testing.T, budget bool) (*action.CompiledPlan, *action.Evaluator) {
	t.Helper()
	budgets := []action.Budget{}
	if budget {
		budgets = append(budgets, action.Budget{
			ID: "echo-calls", Selector: action.Selector{ToolIDs: []string{"echo-tool"}},
			Limits: action.BudgetLimits{CallCount: 9, Concurrent: 1},
			Reset:  action.BudgetResetNever, OnExhaustion: action.DecisionBlock,
			SourceIdentity: "test-policy",
		})
	}
	compiled, err := action.CompilePlan(action.Plan{
		Tools: []action.Tool{{
			ID: "echo-tool", Transport: action.TransportMCPStdio,
			ServerLabel: "fake", Tool: "echo", Effect: action.Effect{Kind: action.EffectExternal},
			Origin: action.OriginActions, SourceIdentity: "test-policy",
		}},
		Rules: []action.Rule{}, Budgets: budgets, Approvals: []action.ApprovalDisclosure{},
		Detectors: []action.DetectorPolicy{}, Defaults: action.FrozenDefaults(),
		Ledger: &action.LedgerPolicy{
			Mode: action.LedgerRequired, ToolIdentity: action.LedgerDeclarationID,
			SelectedFields: []action.LedgerField{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	evaluator, err := action.NewEvaluator(compiled)
	if err != nil {
		t.Fatal(err)
	}
	return compiled, evaluator
}
