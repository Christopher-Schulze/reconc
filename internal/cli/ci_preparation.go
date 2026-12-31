package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/runtime/agentsession"
)

type ciPreparation struct {
	candidate agentsession.CompletionStateSnapshot
	inputs    runtime.ExecutionInputs
	git       runtime.GitDiffMetadata
}

// errCommitWithoutPolicy means that a commit belongs to a branch without Reconc.
var errCommitWithoutPolicy = errors.New("this branch has no Reconc policy; the commit was not checked")

func prepareCIEvaluation(repo string, staged bool, base, head string, inputs runtime.ExecutionInputs) (ciPreparation, int, error) {
	result := ciPreparation{inputs: inputs}
	discovery, err := ingest.DiscoverPolicyRepo(repo)
	if err != nil {
		return result, 1, err
	}
	if staged && !runtime.PolicyInCommit(discovery.RepoRoot) {
		return result, 0, errCommitWithoutPolicy
	}
	if !discovery.Discovered {
		return result, 1, fmt.Errorf("no policy markers found; run `reconc init`")
	}
	result.candidate, err = agentsession.CaptureCompletionState(discovery.RepoRoot)
	if err != nil {
		return result, 1, fmt.Errorf("capture candidate: %w", err)
	}
	if result.candidate.EvidenceOverflow {
		return result, 2, evidenceOverflowError(result.candidate)
	}
	if staged {
		if !result.candidate.GitAvailable || !result.candidate.GitStatusOK {
			return result, 2, fmt.Errorf("the staged gate needs a readable Git status; restore it, then commit again")
		}
		if !result.candidate.WorktreeMatchesIndex {
			if result.inputs.Unstaged, err = changesLeftBehind(result.candidate); err != nil {
				return result, 2, err
			}
			result.inputs.NamedOnly = agentsession.NamedOnlyPaths(result.candidate.GitStatus)
			if result.inputs.StagedOutside, err = agentsession.StagedOutsideCommit(result.candidate.RepoRoot); err != nil {
				return result, 2, err
			}
		}
	}
	// The candidate already contains its session evidence and current staged
	// proofs. Loading either separately can pair an earlier proof with a newer
	// index while both completion barriers observe only the newer candidate.
	active := result.candidate.Inputs
	if !staged && base != "" {
		if head == "" {
			head = "HEAD"
		}
		if active.CommandResults, err = agentsession.CommitCommandResults(result.candidate.RepoRoot, head, active.CommandResults); err != nil {
			return result, 1, fmt.Errorf("judge recorded commands for %s: %w", head, err)
		}
	}
	mergeCIActiveEvidence(staged, active, &result.inputs)
	// A person who commits has read what no session records.
	result.inputs.ReadsUnknown = staged && result.candidate.SessionID == "" && len(result.inputs.ReadPaths) == 0
	result.git, err = addCIGitEvidence(result.candidate, staged, base, head, &result.inputs)
	return result, 1, err
}

// changesLeftBehind returns the changes that a commit does not contain. Most rules judge
// paths and recorded runs, and the evaluation knows which runs saw these changes. A rule
// that reads files itself reads them in the worktree, which then has to equal the index.
func changesLeftBehind(candidate agentsession.CompletionStateSnapshot) ([]string, error) {
	evaluator, _, err := runtime.NewEvaluator().CurrentCompiledPolicyEvaluator(candidate.RepoRoot)
	if err != nil {
		return nil, err
	}
	staged, other := agentsession.StagedPaths(candidate.GitStatus)
	if path := runtime.UnstagedPolicyChange(candidate.RepoRoot, other); path != "" {
		return nil, fmt.Errorf("%s changes the policy that judges this commit, but it is not staged; stage it too, or put it aside with `git stash push --keep-index --include-untracked`, then commit again", path)
	}
	triggered, err := evaluator.TriggeredRuleIDs(candidate.RepoRoot, runtime.ExecutionInputs{WritePaths: staged})
	if err != nil {
		return nil, err
	}
	inPart := slices.DeleteFunc(slices.Clone(other), func(path string) bool {
		_, both := slices.BinarySearch(staged, path)
		return !both
	})
	if triggered = evaluator.NeedWorktree(triggered, len(inPart) > 0); len(triggered) == 0 {
		return other, nil
	}
	missing := append(inPart, slices.DeleteFunc(slices.Clone(other), func(path string) bool { return slices.Contains(inPart, path) })...)
	shown := strings.Join(missing[:min(len(missing), 5)], ", ")
	if len(missing) > 5 {
		shown += fmt.Sprintf(" and %d more", len(missing)-5)
	}
	return nil, fmt.Errorf("rule %s judges the files of this commit and needs a worktree matching the index, but these changes are not staged: %s. Stage them, put them aside with `git stash push --keep-index --include-untracked`, or ignore them, then commit again or rerun reconc ci --staged", triggered[0], shown)
}

func evidenceOverflowError(candidate agentsession.CompletionStateSnapshot) error {
	detail := candidate.EvidenceOverflowReason
	if candidate.EvidenceOverflowLimit != "" {
		detail += "/" + candidate.EvidenceOverflowLimit
	}
	return fmt.Errorf("persisted evidence is uncertified at %s", detail)
}

func mergeCIActiveEvidence(staged bool, active runtime.ExecutionInputs, inputs *runtime.ExecutionInputs) {
	inputs.ReadPaths = append(inputs.ReadPaths, active.ReadPaths...)
	inputs.Commands = append(inputs.Commands, active.Commands...)
	// The latest result of a command decides, and what the caller states is the latest.
	stated := inputs.CommandResults
	inputs.CommandResults = nil
	defer func() { inputs.CommandResults = append(inputs.CommandResults, stated...) }()
	for _, result := range active.CommandResults {
		// A receipt that is bound to the present worktree content speaks for the index
		// as well, except for the changes that inputs.Unstaged names. Tool history
		// without such a binding cannot certify the index.
		if !staged || result.Content != nil || result.EvidenceEpoch == runtime.ExplicitEvidenceEpoch && result.Outcome == runtime.CommandOutcomeSuccess {
			inputs.CommandResults = append(inputs.CommandResults, result)
		}
	}
	inputs.Claims = append(inputs.Claims, active.Claims...)
}

// stagedCandidateGitCommand names the snapshot staged write paths come from.
const stagedCandidateGitCommand = "git status --porcelain=v1 -z --ignore-submodules=none --untracked-files=all (fingerprinted candidate)"

func addCIGitEvidence(candidate agentsession.CompletionStateSnapshot, staged bool, base, head string, inputs *runtime.ExecutionInputs) (runtime.GitDiffMetadata, error) {
	var paths []string
	var metadata runtime.GitDiffMetadata
	if staged && (base != "" || head != "") {
		return runtime.GitDiffMetadata{}, &rerrors.GitError{Message: "specify either --staged OR --base/--head, not both"}
	}
	if staged {
		// The staged changes come from the status snapshot the fingerprint
		// binds. A second Git call could observe another index.
		paths, _ = agentsession.StagedPaths(candidate.GitStatus)
		metadata = runtime.GitDiffMetadata{Mode: runtime.GitModeStaged, GitCommand: stagedCandidateGitCommand, WritePathCount: len(paths)}
	} else {
		var err error
		paths, metadata, err = runtime.CollectGitWritePaths(candidate.RepoRoot, staged, base, head)
		if err != nil {
			return runtime.GitDiffMetadata{}, err
		}
	}
	inputs.WritePaths = append(inputs.WritePaths, paths...)
	inputs.OtherRevision = !staged && head != "" && head != "HEAD" && !runtime.SameCommit(candidate.RepoRoot, head, "HEAD")
	inputs.GitPaths = make(map[string]struct{}, len(paths))
	for _, path := range paths {
		inputs.GitPaths[path] = struct{}{}
	}
	if inputs.WriteEpochs == nil {
		inputs.WriteEpochs = runtime.RelativizeEpochKeys(candidate.RepoRoot, candidate.Inputs.WriteEpochs)
	}
	if inputs.WriteEpochs == nil {
		inputs.WriteEpochs = map[string]uint64{}
	}
	epoch := candidate.EvidenceEpoch
	if epoch < runtime.ExplicitEvidenceEpoch-1 {
		epoch++
	}
	for _, path := range paths {
		if inputs.WriteEpochs[path] == 0 {
			inputs.WriteEpochs[path] = epoch
		}
	}
	return metadata, nil
}
