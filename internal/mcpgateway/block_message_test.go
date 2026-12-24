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
