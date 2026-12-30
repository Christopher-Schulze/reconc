package bootstrap

import (
	"fmt"
	"sort"
	"strings"
)

// ManagedAcceptanceReport is the bounded result of explicitly promoting pure
// marker-only candidate changes. Non-managed conflicts remain untouched.
type ManagedAcceptanceReport struct {
	Updated           []string `json:"updated"`
	RemovedCandidates []string `json:"removed_candidates"`
	Remaining         []string `json:"remaining"`
	// applied are the changed files with their content before.
	applied []removalMutation
}

// undo gives the accepted files their former content back. A file that changed since then
// stays, and undo names it.
func (report *ManagedAcceptanceReport) undo(root string) error {
	reversed := make([]removalMutation, 0, len(report.applied))
	for _, mutation := range report.applied {
		body, mode, info, err := readRemovalSnapshot(mutation.path, maxBinaryBytes)
		if err != nil {
			return fmt.Errorf("read %s to undo its change: %w", mutation.relative, err)
		}
		if bytesSHA256(body) != bytesSHA256(mutation.after) {
			return fmt.Errorf("%s changed again during the setup; its Reconc entries are still there", mutation.relative)
		}
		reversed = append(reversed, removalMutation{relative: mutation.relative, path: mutation.path, before: body, after: mutation.before, mode: mode, identity: info})
	}
	if _, _, _, err := applyRemovalTransaction(root, reversed); err != nil {
		return fmt.Errorf("undo the changes of the setup: %w", err)
	}
	return nil
}

// HasManagedCandidates reports whether a plan contains at least one conflict
// whose component owns a marker-delimited block.
func HasManagedCandidates(plan *Plan) bool {
	if plan == nil {
		return false
	}
	for _, action := range plan.Actions {
		start, _ := managedMarkersForAction(action)
		if action.State == ActionConflict && start != "" {
			return true
		}
	}
	return false
}

// acceptManagedCandidatesLocked is the lock-free core; the caller must hold
// the repository transaction lock.
func acceptManagedCandidatesLocked(plan *Plan, report *Report) (*ManagedAcceptanceReport, error) {
	result := &ManagedAcceptanceReport{Updated: []string{}, RemovedCandidates: []string{}, Remaining: []string{}}
	if err := ValidatePlan(plan); err != nil {
		return result, err
	}
	if report == nil || report.PlanDigest != plan.PlanDigest || report.RepoRoot != plan.RepoRoot || report.Status != ApplyDrift {
		return result, fmt.Errorf("managed candidate acceptance requires the matching drift report")
	}
	reported := map[string]bool{}
	for _, candidate := range report.Candidates {
		reported[candidate] = true
	}
	mutations := []removalMutation{}
	accepted := 0
	for _, action := range plan.Actions {
		if action.State != ActionConflict {
			continue
		}
		start, end := managedMarkersForAction(action)
		merged := mergesHookSettings(plan.Selection, action.Component)
		if start == "" && !merged || !reported[action.CandidatePath] {
			result.Remaining = append(result.Remaining, action.Path)
			continue
		}
		target, err := safeBootstrapTarget(plan.RepoRoot, action.Path)
		if err != nil {
			return result, err
		}
		candidate, err := safeBootstrapTarget(plan.RepoRoot, action.CandidatePath)
		if err != nil {
			return result, err
		}
		current, currentMode, currentInfo, err := readRemovalSnapshot(target, maxBinaryBytes)
		if err != nil {
			return result, fmt.Errorf("read managed acceptance target %s: %w", action.Path, err)
		}
		if bytesSHA256(current) == action.ExistingSHA256 && currentMode.Perm()&0o200 == 0 {
			return result, fmt.Errorf("%s is read-only; make it writable and run the command again", action.Path)
		}
		if bytesSHA256(current) != action.ExistingSHA256 || !modeSatisfies(currentMode, action.Mode) {
			return result, fmt.Errorf("managed acceptance target drifted since planning: %s", action.Path)
		}
		desired, desiredMode, desiredInfo, err := readRemovalSnapshot(candidate, maxBinaryBytes)
		if err != nil {
			return result, fmt.Errorf("read managed acceptance candidate %s: %w", action.CandidatePath, err)
		}
		if bytesSHA256(desired) != action.DesiredSHA256 || !modeSatisfies(desiredMode, action.Mode) {
			return result, fmt.Errorf("managed acceptance candidate is not plan-exact: %s", action.CandidatePath)
		}
		if !merged {
			stripped, found, err := stripReceiptManagedBlock(string(desired), start, end)
			if err != nil {
				return result, fmt.Errorf("inspect managed candidate %s: %w", action.CandidatePath, err)
			}
			// The block brings its own blank line and ends a last line without one.
			if !found || strings.TrimRight(stripped, "\r\n") != strings.TrimRight(string(current), "\r\n") {
				return result, fmt.Errorf("candidate %s changes content outside its Reconc managed block", action.CandidatePath)
			}
		}
		// The candidate goes first. The next setup writes it again if this one dies here, but
		// would not look for it once the target is done.
		mutations = append(mutations,
			removalMutation{relative: action.CandidatePath, path: candidate, before: desired, mode: desiredMode, remove: true, identity: desiredInfo},
			removalMutation{relative: action.Path, path: target, before: current, after: desired, mode: currentMode, identity: currentInfo},
		)
		accepted++
	}
	if accepted == 0 {
		return result, fmt.Errorf("drift report has no pure marker-only managed candidate")
	}
	removed, updated, rolledBack, err := applyRemovalTransaction(plan.RepoRoot, mutations)
	if err != nil {
		return result, fmt.Errorf("accept managed bootstrap candidates (rolled back %v): %w", rolledBack, err)
	}
	for _, mutation := range mutations {
		if !mutation.remove {
			result.applied = append(result.applied, mutation)
		}
	}
	result.Updated = updated
	result.RemovedCandidates = removed
	sort.Strings(result.Updated)
	sort.Strings(result.RemovedCandidates)
	sort.Strings(result.Remaining)
	return result, nil
}
