package cli

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"reconc.dev/reconc/internal/audit"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policyproof"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

func capturePolicyDecisionCandidate(repo string) (agentsession.CompletionStateSnapshot, error) {
	discovery, err := ingest.DiscoverPolicyRepo(repo)
	if err != nil {
		return agentsession.CompletionStateSnapshot{}, err
	}
	if !discovery.Discovered {
		return agentsession.CompletionStateSnapshot{}, fmt.Errorf("no policy markers discovered")
	}
	candidate, err := agentsession.CaptureCompletionState(discovery.RepoRoot)
	if err != nil {
		return agentsession.CompletionStateSnapshot{}, err
	}
	if candidate.EvidenceOverflow {
		detail := candidate.EvidenceOverflowReason
		if candidate.EvidenceOverflowLimit != "" {
			detail += "/" + candidate.EvidenceOverflowLimit
		}
		return agentsession.CompletionStateSnapshot{}, fmt.Errorf("persisted evidence is uncertified at %s", detail)
	}
	return candidate, nil
}

func attachClaimRemediation(report *runtime.CheckReport, repo string) {
	if report != nil && strings.TrimSpace(report.RepoRoot) != "" {
		repo = report.RepoRoot
	}
	runtime.AttachClaimRemediation(report, claimRemediationContext(repo))
}

func claimRemediationContext(repo string) runtime.ClaimRemediationContext {
	sessionID, _, err := agentsession.InspectActiveSessionState(repo)
	if err != nil {
		return runtime.UnavailableClaimRemediation(repo)
	}
	if sessionID == "" {
		return runtime.StandaloneClaimRemediation(repo)
	}
	return runtime.SessionClaimRemediation(repo, sessionID)
}

// errCandidateMoved means that a decision describes a state that is gone. The
// next attempt judges the present one from the beginning.
var errCandidateMoved = errors.New("repository, policy, or active-session state changed during policy evaluation")

func persistPolicyDecision(event string, before agentsession.CompletionStateSnapshot, report *runtime.CheckReport) error {
	after, err := agentsession.RecaptureCompletionState(before)
	if err != nil {
		return err
	}
	if moved := before.Moved(after); moved != "" {
		return fmt.Errorf("%w (%s); retry", errCandidateMoved, moved)
	}
	return policyproof.Store(before.RepoRoot, event, before.Fingerprint, report)
}

// auditEntryFromReport builds an audit.Entry from a finished
// runtime.CheckReport + the original ExecutionInputs. Captures what
// the evaluator saw and what it decided. Called by runCheck / runCI /
// runAssert only when auditing is enabled.
func auditEntryFromReport(event string, report *runtime.CheckReport, reconcVersion string, start time.Time) audit.Entry {
	ruleIDs := make([]string, 0, len(report.Violations))
	for _, v := range report.Violations {
		ruleIDs = append(ruleIDs, v.RuleID)
	}
	return audit.Entry{
		Event:          event,
		Decision:       string(report.Decision),
		OK:             report.OK,
		RuleIDs:        ruleIDs,
		ViolationCount: report.ViolationCount,
		BlockingCount:  report.BlockingViolationCount,
		WritePaths:     report.Inputs.WritePaths,
		ReadPaths:      report.Inputs.ReadPaths,
		Commands:       report.Inputs.Commands,
		Claims:         report.Inputs.Claims,
		RepoRoot:       report.RepoRoot,
		ReconcVersion:  reconcVersion,
		DurationMs:     time.Since(start).Milliseconds(),
	}
}

// maybeAudit appends one entry when audit logging is enabled. An enabled audit
// is an integrity contract, so publication failures fail the invoking command.
func maybeAudit(event string, report *runtime.CheckReport, reconcVersion string, start time.Time) error {
	if report == nil {
		return nil
	}
	// configEnabled=false: only RECONC_AUDIT env can enable today.
	// Once .reconc.yml grows an `audit.enabled` key, thread it through.
	if !audit.Enabled(report.RepoRoot, false) {
		return nil
	}
	entry := auditEntryFromReport(event, report, reconcVersion, start)
	return audit.Append(report.RepoRoot, entry, 0)
}
