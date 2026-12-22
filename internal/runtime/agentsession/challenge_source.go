package agentsession

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/policy"
	"reconc.dev/reconc/internal/runtime"
)

// challengeSource answers rules that require a challenge from the receipts of
// the repository. It reads nothing before the first question.
type challengeSource struct {
	root      string
	sessionID string
	startHead string
	claims    []string
	observe   func() (observedWorkState, error)
	receipts  func() ([]challenge.Receipt, error)
}

func newChallengeSource(root string, state SessionState, claims []string, snapshot stopPolicyGitSnapshot, scanCache *stopPolicyScanCache) *challengeSource {
	return &challengeSource{
		root: root, sessionID: state.SessionID, startHead: state.StartHead, claims: claims,
		observe: sync.OnceValues(func() (observedWorkState, error) {
			if !snapshot.StatusOK {
				return observedWorkState{}, errors.New("the Git status is unavailable")
			}
			return workStateFromSnapshot(root, snapshot, scanCache)
		}),
		receipts: sync.OnceValues(func() ([]challenge.Receipt, error) { return challenge.Load(root, time.Now()) }),
	}
}

// Challenge returns the newest receipt that judged the present content of the
// rule against the base of this session.
func (source *challengeSource) Challenge(rule policy.Rule, relevant func([]string) ([]string, error)) (runtime.ChallengeEvidence, bool, error) {
	digest, err := runtime.CommandRuleDigest(rule)
	if err != nil {
		return runtime.ChallengeEvidence{}, false, err
	}
	stored, err := source.receipts()
	if err != nil {
		return runtime.ChallengeEvidence{}, false, err
	}
	stored = slices.DeleteFunc(slices.Clone(stored), func(receipt challenge.Receipt) bool {
		return receipt.RuleID != rule.ID || receipt.RuleDigest != digest
	})
	if len(stored) == 0 {
		return runtime.ChallengeEvidence{}, false, nil
	}
	current, err := source.observe()
	if err != nil {
		// Without the present content no receipt is proven to fit.
		return runtime.ChallengeEvidence{}, false, nil
	}
	heads := map[string]bool{}
	for _, receipt := range stored {
		if !receipt.AnswersSince(source.startHead, current.state.Head) {
			continue
		}
		if head := receipt.State.Head; head != current.state.Head && !heads[head] {
			if len(heads) == maxProofHeads {
				continue
			}
			heads[head] = true
		}
		changed, err := changedSince(source.root, receipt.State, current)
		if err != nil {
			continue
		}
		stale, err := relevant(changed)
		if err != nil {
			return runtime.ChallengeEvidence{}, false, err
		}
		if len(stale) > 0 {
			continue
		}
		accepted, err := source.accepted(rule.ID, receipt)
		return runtime.ChallengeEvidence{Receipt: receipt, Accepted: accepted}, true, err
	}
	return runtime.ChallengeEvidence{}, false, nil
}

// accepted reports whether an effective operator claim names this finding.
func (source *challengeSource) accepted(ruleID string, receipt challenge.Receipt) (bool, error) {
	claim := runtime.OperatorChallengeClaimPrefix + ruleID
	if !slices.Contains(source.claims, claim) {
		return false, nil
	}
	file, err := loadClaimGrantFile(source.root)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(file.OperatorGrants, func(grant operatorClaimGrant) bool {
		return grant.SessionID == source.sessionID && grant.Claim == claim && grant.Finding == receipt.Finding()
	}), nil
}

// findingToAccept returns the finding an operator claim would accept. It is
// empty for a claim that names no rule with a challenge requirement.
func findingToAccept(root string, state SessionState, claim string) (string, error) {
	ruleID, found := strings.CutPrefix(claim, runtime.OperatorChallengeClaimPrefix)
	if !found {
		return "", nil
	}
	evaluator, _, err := runtime.NewEvaluator().CurrentCompiledPolicyEvaluator(root)
	if err != nil {
		return "", err
	}
	rules := evaluator.CommandSuccessRules()
	index := slices.IndexFunc(rules, func(rule policy.Rule) bool { return rule.ID == ruleID && rule.Challenge != nil })
	if index < 0 {
		return "", nil
	}
	rule := rules[index]
	source := newChallengeSource(root, state, nil, completionPolicyGitSnapshotFor(root), nil)
	evidence, found, err := source.Challenge(rule, func(paths []string) ([]string, error) { return evaluator.CommandRulePaths(rule, paths) })
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("no challenge is recorded for the present content; run `reconc challenge . --rule %s` first, so the user knows what to accept", ruleID)
	}
	if slices.Contains(rule.Challenge.Accept, string(evidence.Receipt.Result)) {
		return "", fmt.Errorf("the rule already accepts the result %s; there is nothing to approve", evidence.Receipt.Result)
	}
	return evidence.Receipt.Finding(), nil
}

// challengeReceiptGeneration identifies the receipts an evaluation could read.
func challengeReceiptGeneration(root string) string {
	return receiptGeneration(challenge.ReceiptDir(root), challenge.MaxReceiptFiles)
}

// receiptGeneration identifies every receipt of one private directory.
func receiptGeneration(directory string, limit int) string {
	entries, err := boundedio.ReadDirNoSymlink(directory, limit)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ""
		}
		return "error:" + err.Error()
	}
	var names strings.Builder
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "start-") || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return "error:" + err.Error()
		}
		fmt.Fprintf(&names, "%s:%d:%d\n", entry.Name(), info.Size(), info.ModTime().UnixNano())
	}
	if names.Len() == 0 {
		return ""
	}
	return hashBytes([]byte(names.String()))
}
