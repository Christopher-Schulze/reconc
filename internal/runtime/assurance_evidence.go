package runtime

import (
	"slices"

	"reconc.dev/reconc/internal/assurance"
)

// SuccessfulAssuranceCommandEvidence lists results in order of completion, so
// a later failure supersedes an earlier success. It shares normalized causal evidence between
// runtime evaluation and completion input capture.
func SuccessfulAssuranceCommandEvidence(results []CommandResult, repoRoot string) []assurance.CommandEvidence {
	return successfulAssuranceEvidence(newCommandEvidenceIndex(ExecutionInputs{CommandResults: results}, repoRoot))
}

func successfulAssuranceEvidence(index *commandEvidenceIndex) []assurance.CommandEvidence {
	evidence := make([]assurance.CommandEvidence, 0, len(index.results))
	for _, result := range index.results {
		spellings := []string{result.raw, result.normalized, stripTrailingRedirects(result.normalized)}
		for index, command := range spellings {
			if !slices.Contains(spellings[:index], command) {
				evidence = append(evidence, assuranceCommandEvidence(command, result))
			}
		}
	}
	return evidence
}

func assuranceCommandEvidence(command string, result normalizedCommandEvidence) assurance.CommandEvidence {
	evidence := assurance.CommandEvidence{Command: command, EvidenceEpoch: result.epoch, Failed: result.outcome != CommandOutcomeSuccess}
	if content := result.content; content != nil {
		evidence.ContentBound = true
		evidence.ContentUnknown = content.Unknown
		evidence.ChangedPaths = append(append([]string(nil), content.ChangedSince...), content.ChangedDuringRun...)
	}
	return evidence
}
