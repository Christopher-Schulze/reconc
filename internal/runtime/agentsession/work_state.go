package agentsession

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/workstate"
)

// maxProofHeads bounds the Git comparisons one evaluation spends on receipts
// from other commits. Receipts beyond it do not count.
const maxProofHeads = 4

// maxComparedPathBytes bounds the paths one Git command line names. It keeps
// clear of the 32,767 characters Windows allows.
const maxComparedPathBytes = 24 * 1024

// observedWorkState is a work state with the observation that produced it.
type observedWorkState struct {
	state     workstate.State
	untracked map[string]struct{}
	// differs keeps the paths that differ from another commit, by commit. It
	// belongs to this observation, which one evaluation reads in sequence.
	differs map[string][]string
	// scanCache keeps the hashes of files that several receipts name.
	scanCache *stopPolicyScanCache
}

// captureWorkState observes HEAD and the exact content of every changed path
// with one Git process.
func captureWorkState(root string) (observedWorkState, error) {
	return workStateFromSnapshot(root, completionPolicyGitSnapshotFor(root), nil)
}

// workStateFromSnapshot reuses a Git observation the caller already made. An
// observation that collapsed untracked files is taken again in full.
func workStateFromSnapshot(root string, snapshot stopPolicyGitSnapshot, scanCache *stopPolicyScanCache) (observedWorkState, error) {
	if !snapshot.StatusOK {
		return observedWorkState{}, errors.New("Git status is unavailable")
	}
	paths := dirtyPathsFromStatus(snapshot.Status)
	if snapshot.StatusMode != "all" && (snapshot.StatusMode == "no" || hasCollapsedDirectory(paths)) {
		return captureWorkState(root)
	}
	if len(paths) > workstate.MaxPaths {
		return observedWorkState{}, tooManyPathsError(len(paths))
	}
	if scanCache == nil {
		scanCache = &stopPolicyScanCache{}
	}
	head, err := headObjectID(snapshot.Head)
	if err != nil {
		return observedWorkState{}, err
	}
	observed := observedWorkState{
		state:     workstate.State{Head: head, Paths: make(map[string]string, len(paths))},
		untracked: untrackedStatusPaths(snapshot.Status),
		differs:   map[string][]string{},
		scanCache: scanCache,
	}
	for _, path := range paths {
		observed.state.Paths[path] = contentIdentity(root, path, scanCache)
	}
	return observed, nil
}

// tooManyPathsError means that no result can be bound to the present content.
type tooManyPathsError int

func (count tooManyPathsError) Error() string {
	return fmt.Sprintf("Git reports %d changed paths, more than a result can be bound to (%d paths or %d MB). Add generated files to .gitignore or commit them, then run the command again.",
		int(count), workstate.MaxPaths, commandreceipt.WorktreeMaxSize>>20)
}

// contentLimit says why the reported changes do not fit in a receipt, or "".
func contentLimit(status string) string {
	const identitySize = 75 // the hash of a path with its JSON punctuation
	count := len(dirtyPathsFromStatus(status))
	if count <= workstate.MaxPaths && len(status)+count*identitySize <= commandreceipt.WorktreeMaxSize {
		return ""
	}
	return tooManyPathsError(count).Error()
}

func hasCollapsedDirectory(paths []string) bool {
	for _, path := range paths {
		if strings.HasSuffix(path, "/") {
			return true
		}
	}
	return false
}

func headObjectID(fingerprint string) (string, error) {
	if strings.HasPrefix(fingerprint, "error:") {
		return "", errors.New(fingerprint)
	}
	if detached, ok := strings.CutPrefix(fingerprint, "detached:"); ok {
		return detached, nil
	}
	_, objectID, found := strings.Cut(fingerprint, "\n")
	if !found || objectID == "" {
		return "", errors.New("Git HEAD is unavailable")
	}
	if objectID == "missing" {
		return workstate.Unborn, nil
	}
	return objectID, nil
}

// contentIdentity names the exact bytes, kind, and executable bit of one path.
func contentIdentity(root, path string, scanCache *stopPolicyScanCache) string {
	full := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Lstat(full)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "missing"
		}
		return "error:" + err.Error()
	}
	if info.IsDir() {
		entries := gitIndexEntries(root, []string{path})
		if strings.HasPrefix(entries[path], "160000 ") {
			return submoduleContentHash(full)
		}
		return worktreePathHashWithScan(root, path, entries[path], scanCache)
	}
	hash := worktreePathHashWithScan(root, path, "", scanCache)
	if executableMode(info) {
		return "executable:" + hash
	}
	return hash
}

func executableFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && executableMode(info)
}

// executableMode follows Git, which records only the owner's executable bit
// and none on Windows.
func executableMode(info fs.FileInfo) bool {
	return goruntime.GOOS != "windows" && info.Mode().IsRegular() && info.Mode()&0o100 != 0
}

func trustedContentIdentity(identity string) bool {
	return completionDirtyFilesTrusted([]gitDirtyFile{{WorktreeHash: strings.TrimPrefix(identity, "executable:")}})
}

// changedSince lists the paths whose present content is not proven equal to
// the recorded state. It fails when the recorded commit cannot be compared.
func changedSince(root string, recorded workstate.State, current observedWorkState) ([]string, error) {
	var differs []string
	if recorded.Head != current.state.Head {
		known := false
		if differs, known = current.differs[recorded.Head]; !known {
			paths, err := pathsDifferingFromCommit(root, recorded.Head, current)
			if err != nil {
				return nil, err
			}
			current.differs[recorded.Head] = paths
			differs = paths
		}
	}
	return workstate.Changed(recorded, workstate.Observation{
		Current:         current.state,
		DiffersFromHead: differs,
		Untracked: func(path string) bool {
			_, untracked := current.untracked[path]
			return untracked
		},
		Identity: func(path string) string { return contentIdentity(root, path, current.scanCache) },
		Trusted:  trustedContentIdentity,
	}), nil
}

// pathsDifferingFromCommit lists the tracked paths whose observed content
// differs from another commit. Only paths Git reported as changed can differ
// from HEAD, so the two commits and those paths answer it without reading the
// rest of the worktree again.
func pathsDifferingFromCommit(root, head string, current observedWorkState) ([]string, error) {
	base, err := comparableTree(root, head)
	if err != nil {
		return nil, err
	}
	dirty, size := []string{}, 0
	for path := range current.state.Paths {
		if _, untracked := current.untracked[path]; !untracked {
			dirty = append(dirty, ":(literal)"+path)
			size += len(":(literal)") + len(path) + 3
		}
	}
	if size > maxComparedPathBytes {
		return differingPaths(root, "diff", base, "--")
	}
	tree, err := comparableTree(root, current.state.Head)
	if err != nil {
		return nil, err
	}
	between, err := differingPaths(root, "diff-tree", "-r", base, tree, "--")
	if err != nil || len(dirty) == 0 {
		return between, err
	}
	slices.Sort(dirty)
	differs, err := differingPaths(root, "diff", append([]string{base, "--"}, dirty...)...)
	if err != nil {
		return nil, err
	}
	for _, path := range between {
		if _, changed := current.state.Paths[path]; !changed {
			differs = append(differs, path)
		}
	}
	return differs, nil
}

// comparableTree returns an object Git can compare for a recorded HEAD.
func comparableTree(root, head string) (string, error) {
	if head == workstate.Unborn {
		empty, err := gitCommandOutput(root, "hash-object", "-t", "tree", os.DevNull)
		return strings.TrimSpace(empty), err
	}
	if _, err := hex.DecodeString(head); err != nil || head == "" {
		// A receipt must never turn into a Git option or revision expression.
		return "", errors.New("recorded HEAD is not an object ID")
	}
	return head, nil
}

func differingPaths(root, command string, arguments ...string) ([]string, error) {
	output, err := gitCommandOutput(root, append([]string{command, "--name-only", "-z", "--relative",
		"--no-renames", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none"}, arguments...)...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, path := range strings.Split(output, "\x00") {
		if path != "" && !stopPolicyRuntimeStateRecord(path) {
			paths = append(paths, filepath.ToSlash(path))
		}
	}
	return paths, nil
}

// worktreeStartKey names one host tool call. Without a call ID the command
// itself correlates the two events.
func worktreeStartKey(payload *HookPayload) string {
	call := strings.TrimSpace(payload.ToolUseID)
	if call == "" {
		call = "command\x00" + payload.Command()
	}
	sum := sha256.Sum256([]byte(payload.SessionID + "\x00" + call))
	return hex.EncodeToString(sum[:])
}

// observeCommandStart records the content before an admitted command that the
// policy expects as proof. Other commands cost no Git process. A failure only
// leaves the result bound by event order; it never refuses the command.
func observeCommandStart(root string, payload *HookPayload, evaluator *runtime.Evaluator) {
	if payload == nil || !payload.IsCommandTool() || payload.SessionID == "" {
		return
	}
	compiled, _, err := evaluator.CurrentCompiledPolicyEvaluator(root)
	located := startedCommand(root, payload)
	if err != nil || !compiled.ExpectsCommandSuccess(root, located) {
		return
	}
	epoch := uint64(0)
	if state, stateErr := loadSessionStateWithLockResolved(root, payload.SessionID); stateErr == nil {
		epoch = state.EvidenceEpoch
	}
	current, err := captureWorkState(root)
	if err != nil {
		return
	}
	key := worktreeStartKey(payload)
	ambiguous := false
	if strings.TrimSpace(payload.ToolUseID) == "" {
		_, exists, loadErr := commandproof.LoadWorktreeStart(root, key)
		ambiguous = exists || loadErr != nil
	}
	_ = commandproof.SaveWorktreeStart(root, key, commandproof.WorktreeStart{
		Command: payload.Command(), Located: located, Epoch: epoch, State: current.state,
		StartedAt: time.Now().UTC(), Ambiguous: ambiguous,
	})
}

// commandContentBinding is what the end of a host command proves.
type commandContentBinding struct {
	observed bool
	bound    bool
	epoch    uint64
	// located is the command spelled from the repository root.
	located string
}

// finishCommandObservation pairs a command result with its start record. A
// success or failure becomes a repository receipt; an unfinished run proves
// neither and only drops the record.
func finishCommandObservation(root string, payload *HookPayload, outcome string) (commandContentBinding, error) {
	if payload == nil || !payload.IsCommandTool() {
		return commandContentBinding{}, nil
	}
	key := worktreeStartKey(payload)
	start, found, err := commandproof.LoadWorktreeStart(root, key)
	if err != nil || !found {
		return commandContentBinding{located: finishedCommand(root, payload)}, err
	}
	removeErr := commandproof.RemoveWorktreeStart(root, key)
	if start.Command != payload.Command() {
		return commandContentBinding{observed: true, epoch: start.Epoch, located: finishedCommand(root, payload)}, removeErr
	}
	binding := commandContentBinding{observed: true, epoch: start.Epoch, located: start.Located}
	if outcome == commandUnfinished || start.Ambiguous {
		return binding, removeErr
	}
	binding.bound, err = storeWorktreeResult(root, start.State, commandRun{command: start.Located, outcome: outcome, startedAt: start.StartedAt})
	return binding, errors.Join(removeErr, err)
}

// commandRun is one ended command.
type commandRun struct {
	command   string
	outcome   string
	startedAt time.Time
}

// storeWorktreeResult publishes a receipt for the content at the end of the
// command and names every path that changed while it ran.
func storeWorktreeResult(root string, before workstate.State, run commandRun) (bool, error) {
	after, err := captureWorkState(root)
	if err != nil {
		return false, nil
	}
	changed, err := changedSince(root, before, after)
	if err != nil {
		return false, nil
	}
	return publishWorktreeResult(root, after.state, changed, run)
}

// storeStagedWorktreeResult publishes a receipt for a run whose caller proved
// an unchanged HEAD, index, and worktree.
func storeStagedWorktreeResult(root, head string, run commandRun) (bool, error) {
	snapshot := completionPolicyGitSnapshotFor(root)
	if !snapshot.StatusOK || !gitWorktreeMatchesIndex(snapshot.Status) {
		return false, nil
	}
	after, err := workStateFromSnapshot(root, snapshot, nil)
	if err != nil || !strings.EqualFold(after.state.Head, head) {
		return false, nil
	}
	return publishWorktreeResult(root, after.state, nil, run)
}

func publishWorktreeResult(root string, state workstate.State, changed []string, run commandRun) (bool, error) {
	err := commandproof.StoreWorktreeProof(commandreceipt.WorktreeProof{
		RepoRoot: root, State: state, ChangedDuringRun: changed,
		Command: run.command, Outcome: run.outcome, StartedAt: run.startedAt.UTC(), CompletedAt: time.Now().UTC(),
	})
	if errors.Is(err, commandproof.ErrWorktreeProofTooLarge) {
		// The result still counts by the order of events.
		return false, nil
	}
	return err == nil, err
}

// sortByCompletion puts results of the session, repository receipts, and staged
// proofs into one order. A result without a time stays before all others.
func sortByCompletion(results []runtime.CommandResult) {
	slices.SortStableFunc(results, func(a, b runtime.CommandResult) int { return a.CompletedAt.Compare(b.CompletedAt) })
}

// bindCommandResults replaces the order of events by the content of the
// repository for every result that has a receipt. Results without one keep
// their causal epoch.
func bindCommandResults(root string, inputs *runtime.ExecutionInputs, recorded []CommandResult, snapshot stopPolicyGitSnapshot, scanCache *stopPolicyScanCache) error {
	for index, result := range settledCommandResults(recorded) {
		if result.ContentBound && index < len(inputs.CommandResults) {
			// The receipt carries this result. Without it nothing proves the
			// content, so the recorded copy alone never does.
			inputs.CommandResults[index].Content = &runtime.ContentBinding{Unknown: true}
		}
	}
	if !snapshot.StatusOK {
		return nil
	}
	proofs, err := commandproof.LoadWorktreeProofs(root, time.Now())
	if err != nil {
		return err
	}
	inputs.ContentUnknown = contentLimit(snapshot.Status)
	if len(proofs) == 0 {
		return nil
	}
	current, err := workStateFromSnapshot(root, snapshot, scanCache)
	if err != nil {
		return nil
	}
	latest := uint64(0)
	for _, epoch := range inputs.WriteEpochs {
		latest = max(latest, epoch)
	}
	// The newest receipts choose the commits worth a comparison.
	heads := map[string]struct{}{current.state.Head: {}}
	for _, proof := range slices.Backward(proofs) {
		if len(heads) <= maxProofHeads {
			heads[proof.State.Head] = struct{}{}
		}
	}
	for _, proof := range proofs {
		if _, compared := heads[proof.State.Head]; !compared {
			continue
		}
		stale, err := changedSince(root, proof.State, current)
		if err != nil {
			continue
		}
		binding := &runtime.ContentBinding{ChangedSince: stale, ChangedDuringRun: proof.ChangedDuringRun}
		epoch := uint64(0)
		if len(stale) == 0 && len(proof.ChangedDuringRun) == 0 {
			epoch = latest
		}
		inputs.CommandResults = append(inputs.CommandResults, runtime.CommandResult{
			Command: proof.Command, Outcome: proof.Outcome, EvidenceEpoch: epoch, Content: binding, CompletedAt: proof.CompletedAt,
		})
	}
	sortByCompletion(inputs.CommandResults)
	return nil
}

// worktreeProofGeneration identifies the receipts an evaluation could read.
func worktreeProofGeneration(root string) string {
	return receiptGeneration(commandproof.WorktreeProofDir(root), commandproof.MaxReceiptFiles)
}
