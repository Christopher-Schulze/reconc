package mcpgateway

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"reconc.dev/reconc/internal/action"
)

func TestBlockedCallNamesTheRuleAndItsMessage(t *testing.T) {
	directory := t.TempDir()
	t.Setenv(fakeProcessEnvironment, "1")
	t.Setenv(fakeMarkerEnvironment, filepath.Join(directory, "invoked"))
	t.Setenv(fakeModeEnvironment, "normal")
	t.Setenv(fakeCancellationMarkerEnvironment, filepath.Join(directory, "cancelled"))
	source, _ := testGatewayPlan(t, action.DecisionBlock)
	declared := source.Plan()
	if len(declared.Rules) != 1 {
		t.Fatalf("fixture rules = %d", len(declared.Rules))
	}
	declared.Rules[0].Message = "Production is frozen until Friday."
	plan, err := action.CompilePlan(declared)
	if err != nil {
		t.Fatal(err)
	}
	evaluator, err := action.NewEvaluator(plan)
	if err != nil {
		t.Fatal(err)
	}
	harness := newGatewayLifecycleHarness(t, plan, evaluator, "", "", nil, 5*time.Second)
	result, err := harness.session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "echo", Arguments: json.RawMessage(`{"value":"secret-argument"}`),
	})
	if err != nil || !result.IsError || len(result.Content) != 1 {
		t.Fatalf("blocked call = %#v, %v", result, err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, declared.Rules[0].ID) || !strings.Contains(text, declared.Rules[0].Message) ||
		strings.Contains(text, "secret-argument") {
		t.Fatalf("blocked call says %q", text)
	}
}

// A block names what ends it: without that the caller only tries again.
func TestBlockedCallsNameTheNextStep(t *testing.T) {
	budget := func(reset action.BudgetReset, window uint32, start int64) action.EvaluationResult {
		return action.EvaluationResult{Reason: action.ReasonBudgetExhausted, BudgetCandidates: []action.BudgetCandidate{{
			BudgetID: "calls", Reset: reset, WindowSeconds: window, Scope: action.BudgetScope{WindowStartUnix: start},
		}}}
	}
	for _, test := range []struct {
		name     string
		decision action.EvaluationResult
		want     string
	}{
		{"undeclared tool", action.EvaluationResult{Reason: action.ReasonToolUnclassified}, "adds it to actions.tools"},
		{"window", budget(action.BudgetResetFixedWindow, 3600, 7200), "Budget calls is exhausted for this tool; it has room again from 1970-01-01T03:00:00Z."},
		{"run", budget(action.BudgetResetOperatorRun, 0, 0), "until the operator starts the gateway with another --run."},
		{"session", budget(action.BudgetResetOperatorSession, 0, 0), "until the operator starts the gateway with another --session."},
		{"never", budget(action.BudgetResetNever, 0, 0), "for good, because it never resets."},
	} {
		result := blockedDecisionResult("act_aaaaaaaaaaaaaaaaaaaaaaaaaa", nil, test.decision)
		if text := result.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, test.want) {
			t.Errorf("%s: %q, want %q", test.name, text, test.want)
		}
	}
}
