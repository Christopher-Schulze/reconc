package cli

import (
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

// whatIfSummary marks a report that judged only the given flags. Such an
// answer is never recorded and never changes `reconc done`.
const whatIfSummary = "What-if for the given flags only, not recorded. "

// evaluateCandidate judges everything that differs from HEAD with the recorded
// evidence: the question Stop, `reconc next`, and `reconc done` answer.
func evaluateCandidate(candidate agentsession.CompletionStateSnapshot) (*runtime.CheckReport, error) {
	report, err := runtime.CheckRepoPolicy(candidate.RepoRoot, candidate.Inputs)
	if err != nil {
		return nil, err
	}
	if report.Decision != runtime.DecisionBlock {
		report.Summary += " TASK and proof checks: run `reconc done`."
	}
	return report, nil
}

// evaluateHypothetical judges only the given evidence.
func evaluateHypothetical(repo string, inputs runtime.ExecutionInputs) (*runtime.CheckReport, error) {
	report, err := runtime.CheckRepoPolicy(repo, inputs)
	if err != nil {
		return nil, err
	}
	report.Summary = whatIfSummary + report.Summary
	return report, nil
}

// evaluateEvidence chooses the scope: evidence flags ask a what-if question,
// and no flags ask about the current candidate.
func evaluateEvidence(repo string, inputs runtime.ExecutionInputs) (*runtime.CheckReport, error) {
	if hasExplicitEvidence(inputs) {
		return evaluateHypothetical(repo, inputs)
	}
	candidate, err := capturePolicyDecisionCandidate(repo)
	if err != nil {
		return nil, err
	}
	return evaluateCandidate(candidate)
}
