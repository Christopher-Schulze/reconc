package agentsession

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"reconc.dev/reconc/internal/commandproof"
	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/runtime"
	"reconc.dev/reconc/internal/testresult"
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
	// uncertain holds the tracked paths that Git reports as changed but that
	// may still hold the content of HEAD, because the index holds another one.
	uncertain map[string]struct{}
	// dropped holds the paths of HEAD that are no longer in the index.
	dropped map[string]struct{}
	// differs keeps the comparison with other commits, by commit. One command
	// reads it in sequence.
	differs map[string]commitDifference
	// scanCache keeps the hashes of files that several receipts name.
	scanCache *stopPolicyScanCache
}

// commitDifference is what comparing the observed content with a commit gave.
type commitDifference struct {
	paths []string
	// copies are files Git no longer tracks that still hold what the commit
	// held, as after `git rm --cached` or a mixed reset.
	copies map[string]struct{}
	err    error
}

// captureWorkState observes HEAD and the exact content of every changed path
// with one Git process.
func captureWorkState(root string) (observedWorkState, error) {
	return workStateFromSnapshot(root, completionPolicyGitSnapshotFor(root), nil)
}

// workStateFromSnapshot reuses a Git observation the caller already made and
// lists the files of untracked directories that it names only as a whole.
func workStateFromSnapshot(root string, snapshot stopPolicyGitSnapshot, scanCache *stopPolicyScanCache) (observedWorkState, error) {
	if !snapshot.StatusOK {
		return observedWorkState{}, errors.New("git status is unavailable")
	}
	if scanCache == nil {
		scanCache = &stopPolicyScanCache{}
	}
	snapshot, complete := scanCache.withUntrackedFiles(root, snapshot)
	if !complete {
		return captureWorkState(root)
	}
	paths := dirtyPathsFromStatus(snapshot.Status)
	if len(paths) > workstate.MaxPaths {
		return observedWorkState{}, fmt.Errorf("bind content: %s", tooManyPaths(len(paths)))
	}
	head, err := headObjectID(snapshot.Head)
	if err != nil {
		return observedWorkState{}, err
	}
	observed := observedWorkState{
		state:     workstate.State{Head: head, Paths: make(map[string]string, len(paths))},
		untracked: untrackedStatusPaths(snapshot.Status),
		uncertain: map[string]struct{}{},
		dropped:   map[string]struct{}{},
		scanCache: scanCache,
	}
	for origin, record := range statusRecords(snapshot.Status) {
		if origin {
			observed.dropped[filepath.ToSlash(record)] = struct{}{}
			continue
		}
		path := filepath.ToSlash(record[min(3, len(record)):])
		if len(record) < 4 || record[0] != ' ' && record[1] != ' ' {
			observed.uncertain[path] = struct{}{}
		}
		if record[0] == 'D' {
			observed.dropped[path] = struct{}{}
		}
	}
	for _, path := range paths {
		observed.state.Paths[path] = contentIdentity(root, path, scanCache)
	}
	digest, err := observed.state.Digest()
	if err != nil {
		return observedWorkState{}, err
	}
	observed.differs = scanCache.differencesFor(snapshot.Status + "\x00" + digest)
	return observed, nil
}

// differencesFor returns the comparisons with other commits that belong to one
// observation. Another status or other content starts anew.
func (c *stopPolicyScanCache) differencesFor(observation string) map[string]commitDifference {
	if identity := hashBytes([]byte(observation)); c.differences == nil || c.differencesOf != identity {
		c.differences, c.differencesOf = map[string]commitDifference{}, identity
	}
	return c.differences
}

// tooManyPaths tells that no result can be bound to the present content.
func tooManyPaths(count int) string {
	return fmt.Sprintf("Git reports %d changed paths, more than a result can be bound to (%d paths or %d MB). Add generated files to .gitignore or commit them, then run the command again.",
		count, workstate.MaxPaths, commandreceipt.WorktreeMaxSize>>20)
}

// contentLimit says why the reported changes do not fit in a receipt, or "".
func contentLimit(status string) string {
	const identitySize = 75 // the hash of a path with its JSON punctuation
	count := len(dirtyPathsFromStatus(status))
	if count <= workstate.MaxPaths && len(status)+count*identitySize <= commandreceipt.WorktreeMaxSize {
		return ""
	}
	return tooManyPaths(count)
}

// withUntrackedFiles returns the observation that lists every untracked file.
// It asks Git once per attempt; the identity of each new directory's content is
// part of what an attempt compares at its end.
func (c *stopPolicyScanCache) withUntrackedFiles(root string, snapshot stopPolicyGitSnapshot) (stopPolicyGitSnapshot, bool) {
	switch {
	case snapshot.StatusMode == "all":
		return snapshot, true
	case snapshot.StatusMode != "normal":
		return snapshot, false
	case c.collapsed == snapshot && c.expanded.StatusMode == "all":
		return c.expanded, true
	}
	status, ok := listUntrackedFiles(root, snapshot.Status)
	if !ok {
		return snapshot, false
	}
	c.collapsed, c.expanded = snapshot, snapshot
	c.expanded.Status, c.expanded.StatusMode = status, "all"
	return c.expanded, true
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
		return "", errors.New("git HEAD is unavailable")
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
		entries := gitIndexEntriesWithScan(root, []string{path}, nil)
		if strings.HasPrefix(entries[path], "160000 ") {
			return submoduleContentHash(full)
		}
		// Git's own files in a nested repository are not its content.
		if identity := submoduleContentHash(full); strings.HasSuffix(path, "/") && trustedContentIdentity(identity) {
			return identity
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
	current.compareWith(root, []string{recorded.Head})
	difference := current.differs[recorded.Head]
	if difference.err != nil {
		return nil, difference.err
	}
	changed := workstate.Changed(recorded, workstate.Observation{
		Current:         current.state,
		DiffersFromHead: difference.paths,
		Untracked: func(path string) bool {
			_, untracked := current.untracked[path]
			return untracked
		},
		Identity: func(path string) string { return contentIdentity(root, path, current.scanCache) },
		Trusted:  trustedContentIdentity,
	})
	return slices.DeleteFunc(changed, func(path string) bool {
		_, known := recorded.Paths[path]
		_, copied := difference.copies[path]
		return copied && !known
	}), nil
}

// compareWith compares the observed content with every commit that is not
// compared yet, each in its own Git processes at the same time.
func (current observedWorkState) compareWith(root string, heads []string) {
	compared := make([]commitDifference, len(heads))
	unknown := func(head string) bool {
		_, known := current.differs[head]
		return !known && (head != current.state.Head || len(current.untrackedAmong(nil)) > 0)
	}
	var comparisons sync.WaitGroup
	for index, head := range heads {
		if unknown(head) {
			comparisons.Go(func() { compared[index] = current.differenceFrom(root, head) })
		}
	}
	comparisons.Wait()
	for index, head := range heads {
		if unknown(head) {
			current.differs[head] = compared[index]
		}
	}
}

func (current observedWorkState) differenceFrom(root, head string) commitDifference {
	var between, paths []string
	if head != current.state.Head {
		var err error
		if between, err = pathsBetweenCommits(root, head, current.state.Head); err == nil {
			paths, err = pathsDifferingFromCommit(root, head, between, current)
		}
		if err != nil {
			return commitDifference{err: err}
		}
	}
	return commitDifference{paths: paths, copies: current.copiesOf(root, head, current.untrackedAmong(between))}
}

// untrackedAmong returns the untracked files that another commit can hold: Git
// tracked them in HEAD, or the two commits differ there.
func (current observedWorkState) untrackedAmong(between []string) []string {
	var candidates []string
	for _, paths := range [][]string{between, slices.Collect(maps.Keys(current.dropped))} {
		for _, path := range paths {
			if _, untracked := current.untracked[path]; untracked {
				candidates = append(candidates, path)
			}
		}
	}
	slices.Sort(candidates)
	return slices.Compact(candidates)
}

// copiesOf returns the candidates that hold exactly what the commit holds. A
// link and whatever cannot be proven equal is left out.
func (current observedWorkState) copiesOf(root, head string, candidates []string) map[string]struct{} {
	candidates = slices.DeleteFunc(candidates, func(path string) bool {
		identity := current.state.Paths[path]
		return strings.HasPrefix(identity, "symlink:") || !trustedContentIdentity(identity)
	})
	size := 0
	for _, path := range candidates {
		size += len(path) + 3
	}
	if len(candidates) == 0 || size > maxComparedPathBytes || head == workstate.Unborn {
		return nil
	}
	listing, err := gitCommandOutput(root, append([]string{"--literal-pathspecs", "ls-tree", "-z", head, "--"}, candidates...)...)
	if err != nil {
		return nil
	}
	committed := map[string]string{}
	var files []string
	for _, record := range nulRecords(listing) {
		entry, path, _ := strings.Cut(record, "\t")
		fields := strings.Fields(entry)
		mode := "100644"
		if strings.HasPrefix(current.state.Paths[path], "executable:") {
			mode = "100755"
		}
		if len(fields) == 3 && fields[0] == mode && !strings.ContainsAny(path, "\r\n") {
			committed[path] = fields[2]
			files = append(files, path)
		}
	}
	if len(files) == 0 {
		return nil
	}
	output, err := gitCommandOutput(root, append([]string{"hash-object", "--"}, files...)...)
	present := strings.Fields(output)
	if err != nil || len(present) != len(files) {
		return nil
	}
	copies := map[string]struct{}{}
	for index, path := range files {
		if present[index] == committed[path] {
			copies[path] = struct{}{}
		}
	}
	return copies
}

// pathsBetweenCommits lists the paths that differ between two commits.
func pathsBetweenCommits(root, one, other string) ([]string, error) {
	base, err := comparableTree(root, one)
	if err != nil {
		return nil, err
	}
	tree, err := comparableTree(root, other)
	if err != nil {
		return nil, err
	}
	return differingPaths(root, "diff-tree", "-r", base, tree, "--")
}

// pathsDifferingFromCommit lists the tracked paths whose observed content
// differs from another commit, between which and HEAD the given paths differ. A
// path outside of what Git reports as changed
// holds the content of HEAD, so the two commits decide. A changed path differs
// from HEAD and so from a commit with the same content as HEAD; only the
// others are compared with their files.
func pathsDifferingFromCommit(root, head string, between []string, current observedWorkState) ([]string, error) {
	base, err := comparableTree(root, head)
	if err != nil {
		return nil, err
	}
	differs, open := map[string]struct{}{}, map[string]struct{}{}
	for _, path := range between {
		if _, changed := current.state.Paths[path]; changed {
			open[path] = struct{}{}
		} else {
			differs[path] = struct{}{}
		}
	}
	files, size := []string{}, 0
	for path := range current.state.Paths {
		if _, untracked := current.untracked[path]; untracked {
			continue
		}
		_, committed := open[path]
		if _, uncertain := current.uncertain[path]; !committed && !uncertain {
			differs[path] = struct{}{}
			continue
		}
		files = append(files, ":(literal)"+path)
		size += len(":(literal)") + len(path) + 3
	}
	if size > maxComparedPathBytes {
		return differingPaths(root, "diff", base, "--")
	}
	if len(files) > 0 {
		slices.Sort(files)
		compared, err := differingPaths(root, "diff", append([]string{base, "--"}, files...)...)
		if err != nil {
			return nil, err
		}
		for _, path := range compared {
			differs[path] = struct{}{}
		}
	}
	return sortedKeys(differs), nil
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
	// The evaluation that admitted the command has just validated the plan.
	compiled, loaded := evaluator.LoadedCompiledPolicyEvaluator(root)
	if !loaded {
		var err error
		if compiled, _, err = evaluator.CurrentCompiledPolicyEvaluator(root); err != nil {
			return
		}
	}
	located := startedCommand(root, payload)
	if !compiled.ExpectsCommandSuccess(root, located) {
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
	// receipt names the repository receipt of the result, or is empty.
	receipt string
	epoch   uint64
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
		// Another hook, such as a command proxy, replaced the text of this
		// call. The host names the call, so the observation before it holds.
		start.Located = finishedCommand(root, payload)
	}
	binding := commandContentBinding{observed: true, epoch: start.Epoch, located: start.Located}
	if outcome == commandUnfinished || start.Ambiguous {
		return binding, removeErr
	}
	run := commandRun{command: start.Located, outcome: outcome, startedAt: start.StartedAt}
	if outcome == runtime.CommandOutcomeFailure {
		var output strings.Builder
		for _, field := range []string{"stdout", "stderr", "output"} {
			if part, ok := payload.ToolResponse[field].(string); ok {
				output.WriteString(part)
				output.WriteByte('\n')
			}
		}
		output.WriteString(payload.Error)
		run.failures = testresult.Names(testresult.TextFailures(output.String()))
	}
	binding.receipt, err = storeWorktreeResult(root, start.State, run)
	return binding, errors.Join(removeErr, err)
}

// commandRun is one ended command.
type commandRun struct {
	failures  []string
	command   string
	outcome   string
	startedAt time.Time
}

// storeWorktreeResult publishes a receipt for the content at the end of the
// command and names every path that changed while it ran. It returns the name of
// the receipt, which is empty without one.
func storeWorktreeResult(root string, before workstate.State, run commandRun) (string, error) {
	after, err := captureWorkState(root)
	if err != nil {
		return "", nil
	}
	changed, err := changedSince(root, before, after)
	if err != nil {
		return "", nil
	}
	return publishWorktreeResult(root, after.state, changed, run)
}

// storeStagedWorktreeResult publishes a receipt for a run whose caller proved
// an unchanged HEAD, index, and worktree.
func storeStagedWorktreeResult(root, head string, run commandRun) (string, error) {
	snapshot := completionPolicyGitSnapshotFor(root)
	if !snapshot.StatusOK || !gitWorktreeMatchesIndex(snapshot.Status) {
		return "", nil
	}
	after, err := workStateFromSnapshot(root, snapshot, nil)
	if err != nil || !strings.EqualFold(after.state.Head, head) {
		return "", nil
	}
	return publishWorktreeResult(root, after.state, nil, run)
}

func publishWorktreeResult(root string, state workstate.State, changed []string, run commandRun) (string, error) {
	proof := commandreceipt.WorktreeProof{
		RepoRoot: root, State: state, ChangedDuringRun: changed,
		Failures: run.failures,
		Command:  strings.TrimSpace(run.command), Outcome: run.outcome, StartedAt: run.startedAt.UTC(), CompletedAt: time.Now().UTC(),
	}
	err := commandproof.StoreWorktreeProof(proof)
	if errors.Is(err, commandproof.ErrWorktreeProofTooLarge) {
		// The result still counts by the order of events.
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if run.outcome == runtime.CommandOutcomeSuccess {
		if err := noteGreenRun(root, run.command, changed); err != nil {
			// The note stays and names a test that passes. The next green run ends it.
			slog.Debug("the note about open tests was not updated", slog.String("error", err.Error()))
		}
	}
	return proof.Identity()
}

// sortByCompletion puts results of the session, repository receipts, and staged
// proofs into one order. A result without a time stays before all others.
func sortByCompletion(results []runtime.CommandResult) {
	slices.SortStableFunc(results, func(a, b runtime.CommandResult) int { return a.CompletedAt.Compare(b.CompletedAt) })
}

// bindCommandResults replaces the order of events by the content of the
// repository for every result that has a receipt. Results without one keep
// their causal epoch.
//
// verified is the time of the passing Stop that judged exactly the present
// content, or zero. Its evidence stays good after the receipt has expired.
func bindCommandResults(root string, inputs *runtime.ExecutionInputs, state SessionState, verified time.Time, snapshot stopPolicyGitSnapshot, scanCache *stopPolicyScanCache) error {
	var proofs []commandreceipt.WorktreeProof
	var err error
	if snapshot.StatusOK {
		if proofs, err = loadProofsOf(root, state.origins); err != nil {
			return err
		}
	}
	for index, result := range settledCommandResults(state.CommandResults) {
		if result.ContentBound && index < len(inputs.CommandResults) {
			// The receipt carries this result. Without it only a passing Stop on the
			// present content can vouch for a success, and a later failure stands.
			judged := false
			if !verified.IsZero() {
				later := inputs.CommandResults[index].CompletedAt.After(verified)
				judged = !later && result.Outcome == runtime.CommandOutcomeSuccess ||
					later && result.Outcome != runtime.CommandOutcomeSuccess && !hasReceipt(proofs, result)
			}
			inputs.CommandResults[index].Content = &runtime.ContentBinding{Unknown: !judged}
		}
	}
	if !snapshot.StatusOK {
		return nil
	}
	inputs.ContentUnknown = contentLimit(snapshot.Status)
	if len(proofs) == 0 {
		return nil
	}
	current, err := workStateFromSnapshot(root, snapshot, scanCache)
	if err != nil {
		if inputs.ContentUnknown == "" && scanCache != nil {
			// A new directory is one entry until its files are counted.
			if full, ok := scanCache.withUntrackedFiles(root, snapshot); ok {
				inputs.ContentUnknown = contentLimit(full.Status)
			}
		}
		return nil
	}
	for path, identity := range current.state.Paths {
		if !trustedContentIdentity(identity) && (inputs.UnboundPath == "" || path < inputs.UnboundPath) {
			inputs.UnboundPath = path
			inputs.ContentUnknown = unboundContent([]gitDirtyFile{{Path: path, WorktreeHash: strings.TrimPrefix(identity, "executable:")}})
		}
	}
	latest := uint64(0)
	for _, epoch := range inputs.WriteEpochs {
		latest = max(latest, epoch)
	}
	for _, receipt := range currentReceipts(root, proofs, current) {
		binding := &runtime.ContentBinding{ChangedSince: receipt.stale, ChangedDuringRun: receipt.proof.ChangedDuringRun, Failures: receipt.proof.Failures}
		epoch := uint64(0)
		if receipt.proven() {
			epoch = latest
		}
		inputs.CommandResults = append(inputs.CommandResults, runtime.CommandResult{
			Command: receipt.proof.Command, Outcome: receipt.proof.Outcome, EvidenceEpoch: epoch, Content: binding, CompletedAt: receipt.proof.CompletedAt,
		})
	}
	sortByCompletion(inputs.CommandResults)
	return nil
}

// loadProofsOf returns the receipts of a checkout and of those its work came from, in
// order of completion. A receipt names the content of a run, so the same comparison
// decides about all of them: a commit that brought anything else makes it stale.
func loadProofsOf(root string, origins []string) ([]commandreceipt.WorktreeProof, error) {
	now := time.Now()
	proofs, err := commandproof.LoadWorktreeProofs(root, now)
	if err != nil || len(origins) == 0 {
		return proofs, err
	}
	for _, origin := range origins {
		// Without them the work stays unproven.
		if others, err := commandproof.LoadWorktreeProofs(origin, now); err == nil {
			proofs = append(proofs, others...)
		}
	}
	slices.SortStableFunc(proofs, func(a, b commandreceipt.WorktreeProof) int { return a.CompletedAt.Compare(b.CompletedAt) })
	return proofs, nil
}

// hasReceipt reports whether a receipt holds a recorded result, or a later one of the
// same command on the same content.
func hasReceipt(proofs []commandreceipt.WorktreeProof, result CommandResult) bool {
	return result.Receipt != "" && slices.ContainsFunc(proofs, func(proof commandreceipt.WorktreeProof) bool {
		if proof.Command != result.Command {
			return false
		}
		name, err := proof.Identity()
		return err == nil && name == result.Receipt
	})
}

// comparedReceipt is a receipt with the paths that changed since its run.
type comparedReceipt struct {
	proof commandreceipt.WorktreeProof
	stale []string
}

// proven reports whether the run saw exactly the present content.
func (receipt comparedReceipt) proven() bool {
	return len(receipt.stale) == 0 && len(receipt.proof.ChangedDuringRun) == 0
}

// currentReceipts compares receipts, which are in order of completion, with the
// present content. The last run of a command on current content decides, so a
// success on exactly the present content settles its command: older receipts
// of it are left out and need no comparison with their commits. The newest of
// the others choose the commits worth one.
func currentReceipts(root string, proofs []commandreceipt.WorktreeProof, current observedWorkState) []comparedReceipt {
	settled, heads := map[string]bool{}, map[string]struct{}{}
	var open []commandreceipt.WorktreeProof
	for _, proof := range slices.Backward(proofs) {
		if settled[proof.Command] {
			continue
		}
		if proof.State.Head != current.state.Head {
			if len(heads) < maxProofHeads {
				heads[proof.State.Head] = struct{}{}
			}
		} else if proof.Outcome == runtime.CommandOutcomeSuccess {
			stale, err := changedSince(root, proof.State, current)
			settled[proof.Command] = err == nil && comparedReceipt{proof: proof, stale: stale}.proven()
		}
		open = append(open, proof)
	}
	current.compareWith(root, slices.Collect(maps.Keys(heads)))
	receipts := make([]comparedReceipt, 0, len(open))
	for _, proof := range slices.Backward(open) {
		if _, compared := heads[proof.State.Head]; !compared && proof.State.Head != current.state.Head {
			continue
		}
		if stale, err := changedSince(root, proof.State, current); err == nil {
			receipts = append(receipts, comparedReceipt{proof: proof, stale: stale})
		}
	}
	return receipts
}

// CommitCommandResults judges recorded results for the content of a commit
// instead of the worktree. A run on uncommitted content proves nothing for it.
func CommitCommandResults(root, commit string, recorded []runtime.CommandResult) ([]runtime.CommandResult, error) {
	proofs, err := commandproof.LoadWorktreeProofs(root, time.Now())
	if err != nil {
		return nil, err
	}
	worktree, err := captureWorkState(root)
	if err != nil {
		return nil, err
	}
	resolved, err := gitCommandOutput(root, "rev-parse", "--verify", "--end-of-options", commit+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("resolve judged commit: %w", err)
	}
	commit = strings.TrimSpace(resolved)
	checkedOut := commit == worktree.state.Head
	results := slices.DeleteFunc(slices.Clone(recorded), func(result runtime.CommandResult) bool {
		if result.Content == nil && result.EvidenceEpoch == runtime.ExplicitEvidenceEpoch {
			// A staged proof speaks for the index, which is the commit only
			// when nothing differs from it.
			return !checkedOut || len(worktree.state.Paths) > 0
		}
		return result.Content != nil && !result.Content.Unknown || result.Content == nil && !checkedOut
	})
	differs := map[string][]string{commit: nil}
	for _, proof := range slices.Backward(proofs) {
		between, compared := differs[proof.State.Head]
		if !compared {
			if len(differs) > maxProofHeads {
				continue
			}
			var compareErr error
			if between, compareErr = pathsBetweenCommits(root, proof.State.Head, commit); compareErr != nil {
				continue
			}
			differs[proof.State.Head] = between
		}
		stale := workstate.Changed(proof.State, workstate.Observation{
			Current: workstate.State{Head: commit}, DiffersFromHead: between,
			Untracked: func(string) bool { return false },
			Identity: func(path string) string {
				if _, uncommitted := worktree.state.Paths[path]; uncommitted || !checkedOut {
					return "unknown"
				}
				return contentIdentity(root, path, worktree.scanCache)
			},
			Trusted: trustedContentIdentity,
		})
		results = append(results, runtime.CommandResult{
			Command: proof.Command, Outcome: proof.Outcome, CompletedAt: proof.CompletedAt,
			Content: &runtime.ContentBinding{ChangedSince: stale, ChangedDuringRun: proof.ChangedDuringRun},
		})
	}
	sortByCompletion(results)
	return results, nil
}

// worktreeProofGeneration identifies the receipts an evaluation could read.
func worktreeProofGeneration(root string, origins []string) string {
	generation := receiptGeneration(commandproof.WorktreeProofDir(root), commandproof.MaxReceiptFiles)
	for _, origin := range origins {
		generation += "\n" + receiptGeneration(commandproof.WorktreeProofDir(origin), commandproof.MaxReceiptFiles)
	}
	return generation
}
