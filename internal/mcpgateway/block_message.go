package mcpgateway

import (
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"reconc.dev/reconc/internal/action"
)

// maxExplainedCauses bounds the rules and budgets one blocked result names.
const maxExplainedCauses = 3

// blockedDecisionResult tells the caller which rule or budget blocked its call
// and what the policy author wrote about it. It uses policy text and budget
// identities only, never a part of the call.
func blockedDecisionResult(
	callID string,
	plan *action.CompiledPlan,
	decision action.EvaluationResult,
) *mcp.CallToolResult {
	causes := make([]string, 0, maxExplainedCauses)
	for _, candidate := range decision.Candidates {
		if candidate.Source != action.CandidateRule || candidate.Decision != action.DecisionBlock ||
			len(causes) == maxExplainedCauses {
			continue
		}
		cause := "Rule " + candidate.ID + " blocks it"
		if candidate.Reason == action.ReasonConditionIndeterminate {
			cause = "Rule " + candidate.ID + " cannot be decided for these arguments and therefore blocks"
		}
		if message := plan.RuleMessage(candidate.ID); message != "" {
			cause += ": " + strings.TrimSuffix(message, ".")
		}
		causes = append(causes, cause+".")
	}
	for _, budget := range decision.BudgetCandidates {
		if budget.Available || len(causes) == maxExplainedCauses {
			continue
		}
		cause := "Budget " + budget.BudgetID + " is exhausted."
		if limit := budget.Limits.Concurrent; limit != 0 && budget.Reserved.Concurrent >= limit {
			cause = fmt.Sprintf(
				"Budget %s allows %d concurrent call(s) and all slots are taken. A call that ended without a known "+
					"outcome keeps its slot until the operator stops the gateway and runs `reconc action reconcile`.",
				budget.BudgetID, limit,
			)
		}
		causes = append(causes, cause)
	}
	return blockedGatewayResultBecause(callID, decision.Reason, strings.Join(causes, " "))
}

func blockedGatewayResultBecause(callID string, reason action.ReasonCode, cause string) *mcp.CallToolResult {
	message := fmt.Sprintf("Reconc blocked this tool call (%s).", reason)
	if cause != "" {
		message += " " + cause
	}
	return safeGatewayResult("blocked", reason, message, callID, "not_dispatched", "blocked")
}

// blockedNextStep names the operator's next step for a block that no policy
// decision caused.
func blockedNextStep(reason action.ReasonCode) string {
	switch reason {
	case action.ReasonPolicyStale:
		return "The compiled policy does not match the repository; run `reconc refresh` there."
	case action.ReasonLedgerUnavailable, action.ReasonStateUnavailable, action.ReasonStateCorrupt,
		action.ReasonIdentityUnavailable:
		return "The gateway names the cause in its diagnostics on stderr."
	default:
		return ""
	}
}
