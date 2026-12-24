// Package commandproof records successful commands against the exact staged
// Git state they verified. The receipts live in Reconc-owned state outside the
// repository, so policy gates do not depend on an editor-specific tool hook.
package commandproof

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/filelock"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/privatefs"
	"reconc.dev/reconc/internal/retention"
)

const (
	proofSchema       = commandreceipt.Schema
	proofScope        = commandreceipt.Scope
	maxProofSize      = commandreceipt.MaxSize
	maxProofFiles     = 4096
	maxGitOutputBytes = 16 << 20
	gitCommandTimeout = 30 * time.Second
	gitIndexLockWait  = 5 * time.Second
	gitRetryInitial   = 25 * time.Millisecond
	gitRetryMaximum   = 250 * time.Millisecond
)

// Snapshot identifies the exact commit candidate verified by a command.
type Snapshot struct {
	RepoRoot  string `json:"repo_root"`
	Head      string `json:"head"`
	IndexTree string `json:"index_tree"`
}

// CaptureCurrent captures a stable HEAD and index-tree identity without
// imposing working-tree cleanliness. It is used by read-only proof exporters
// that must bind loaded receipts to the exact candidate they publish.
func CaptureCurrent(repoRoot string) (Snapshot, error) {
	root, err := canonicalRepoRoot(repoRoot)
	if err != nil {
		return Snapshot{}, err
	}
	first, err := capture(root)
	if err != nil {
		return Snapshot{}, err
	}
	second, err := capture(root)
	if err != nil {
		return Snapshot{}, err
	}
	if first != second {
		return Snapshot{}, errors.New("git HEAD or staged index changed while capturing command proof candidate")
	}
	return first, nil
}

// CaptureStagedClean captures HEAD and the index tree only when the working
// tree contains no tracked or untracked changes outside the staged candidate.
// The single cleanliness scan runs between two identity captures, so equal
// captures prove the scan compared the working tree with that exact
// candidate and a concurrent mutation cannot silently race the snapshot.
func CaptureStagedClean(repoRoot string) (Snapshot, error) {
	root, err := canonicalRepoRoot(repoRoot)
	if err != nil {
		return Snapshot{}, err
	}
	return captureStagedClean(root)
}

func captureStagedClean(root string) (Snapshot, error) {
	first, err := capture(root)
	if err != nil {
		return Snapshot{}, err
	}
	if err := checkCleanAgainstIndex(root); err != nil {
		return Snapshot{}, err
	}
	second, err := capture(root)
	if err != nil {
		return Snapshot{}, err
	}
	if first != second {
		return Snapshot{}, errors.New("git HEAD or staged index changed while capturing command proof")
	}
	return first, nil
}

// VerifyStagedClean proves that the command left HEAD, the index, and the
// tracked/untracked working tree unchanged.
func VerifyStagedClean(before Snapshot) error {
	after, err := captureStagedClean(before.RepoRoot)
	if err != nil {
		return err
	}
	if before != after {
		return errors.New("git HEAD or staged index changed while the command ran")
	}
	return nil
}

// StoreSuccess atomically publishes one successful proof outside the repo.
// The caller has just verified snapshot with VerifyStagedClean, and a proof
// binds only that HEAD and index tree, so publication needs no fresh capture
// beforehand; one capture afterwards reports a candidate that moved on.
func StoreSuccess(snapshot Snapshot, command, executionMode string, startedAt, completedAt time.Time) (commandreceipt.Proof, error) {
	proof := commandreceipt.Proof{
		Schema:        proofSchema,
		Scope:         proofScope,
		RepoRoot:      snapshot.RepoRoot,
		Head:          snapshot.Head,
		IndexTree:     snapshot.IndexTree,
		Command:       strings.TrimSpace(command),
		ExecutionMode: executionMode,
		Outcome:       "success",
		ExitCode:      0,
		StartedAt:     startedAt.UTC(),
		CompletedAt:   completedAt.UTC(),
	}
	if err := proof.Validate(snapshot.RepoRoot, snapshot.Head, snapshot.IndexTree, completedAt.UTC(), 0); err != nil {
		return commandreceipt.Proof{}, err
	}
	digest, err := proof.ComputeDigest()
	if err != nil {
		return commandreceipt.Proof{}, err
	}
	proof.Digest = digest
	data, err := json.MarshalIndent(proof, "", "  ")
	if err != nil {
		return commandreceipt.Proof{}, fmt.Errorf("marshal command proof: %w", err)
	}
	data = append(data, '\n')
	if len(data) > maxProofSize {
		return commandreceipt.Proof{}, fmt.Errorf("command proof exceeds %d bytes", maxProofSize)
	}
	dir := proofDir(snapshot.RepoRoot)
	if err := privatefs.RepairDirectory(dir); err != nil {
		return commandreceipt.Proof{}, fmt.Errorf("secure command proof directory: %w", err)
	}
	path := filepath.Join(dir, proof.Identity()+".json")
	if _, err := privatefs.WritePrivateIfChanged(path, data, 0o600); err != nil {
		return commandreceipt.Proof{}, fmt.Errorf("write command proof: %w", err)
	}
	confirmed, err := capture(snapshot.RepoRoot)
	if err != nil {
		return commandreceipt.Proof{}, fmt.Errorf("confirm command proof candidate after publication: %w", err)
	}
	if confirmed != snapshot {
		return commandreceipt.Proof{}, errors.New("git HEAD or staged index changed after command proof publication")
	}
	retention.RunIfDue(retention.Options{
		RepoRoot: snapshot.RepoRoot, StateRoot: retention.ResolveStateRoot(), VerifiedCommandProof: &proof,
	})
	return proof, nil
}

// LoadCurrentSuccesses returns only unexpired, untampered successes for the
// current HEAD and staged index. Invalid receipts never become policy evidence.
func LoadCurrentSuccesses(repoRoot string, now time.Time) ([]commandreceipt.Proof, error) {
	root, err := canonicalRepoRoot(repoRoot)
	if err != nil {
		return nil, err
	}
	// List receipts first: without one there is nothing to bind, and the
	// capture's write-tree would take index.lock for nothing.
	entries, err := boundedio.ReadDirNoSymlink(proofDir(root), maxProofFiles)
	if errors.Is(err, os.ErrNotExist) {
		return []commandreceipt.Proof{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read command proofs: %w", err)
	}
	if !slices.ContainsFunc(entries, proofReceiptEntry) {
		return []commandreceipt.Proof{}, nil
	}
	current, err := capture(root)
	if err != nil {
		return nil, err
	}
	maxAge := retention.DefaultPolicy().CommandProofs.MaxAge
	proofs := make([]commandreceipt.Proof, 0, len(entries))
	for _, entry := range entries {
		if !proofReceiptEntry(entry) {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || !info.Mode().IsRegular() || info.Size() > maxProofSize {
			continue
		}
		data, readErr := boundedio.ReadRegularFile(filepath.Join(proofDir(root), entry.Name()), maxProofSize)
		if readErr != nil {
			continue
		}
		proof, decodeErr := commandreceipt.Decode(data, entry.Name(), now.UTC(), maxAge)
		if decodeErr != nil || proof.Validate(current.RepoRoot, current.Head, current.IndexTree, now.UTC(), maxAge) != nil {
			continue
		}
		proofs = append(proofs, proof)
	}
	confirmed, err := capture(root)
	if err != nil {
		return nil, err
	}
	if confirmed != current {
		return nil, errors.New("git HEAD or staged index changed while loading command proofs")
	}
	return proofs, nil
}

func proofReceiptEntry(entry os.DirEntry) bool {
	return !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 && filepath.Ext(entry.Name()) == ".json"
}

func proofDir(repoRoot string) string {
	return filepath.Join(retention.ProjectDir(retention.ResolveStateRoot(), repoRoot), "command-proofs")
}

func capture(repoRoot string) (Snapshot, error) {
	unlock, err := lockProofs(retention.ProjectDir(retention.ResolveStateRoot(), repoRoot), "command-proof.snapshot.lock")
	if err != nil {
		return Snapshot{}, fmt.Errorf("lock command proof snapshot: %w", err)
	}
	snapshot, captureErr := captureLocked(repoRoot)
	if err := errors.Join(captureErr, unlock()); err != nil {
		return Snapshot{}, fmt.Errorf("capture command proof snapshot: %w", err)
	}
	return snapshot, nil
}

// lockProofs takes one lock of the project. OpenLock repairs the project
// directory before it opens the lock.
func lockProofs(project, name string) (func() error, error) {
	lock, err := privatefs.OpenLock(filepath.Join(project, name))
	if err != nil {
		return nil, err
	}
	unlock, err := filelock.LockContext(context.Background(), lock, filelock.DefaultTimeout)
	if err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return func() error { return errors.Join(unlock(), lock.Close()) }, nil
}

func captureLocked(repoRoot string) (Snapshot, error) {
	head, err := gitHead(repoRoot)
	if err != nil {
		return Snapshot{}, err
	}
	indexTree, err := gitWriteTree(repoRoot)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{RepoRoot: repoRoot, Head: head, IndexTree: indexTree}, nil
}

func gitWriteTree(repoRoot string) (string, error) {
	return gitWriteTreeWithTimeout(repoRoot, gitIndexLockWait)
}

func gitWriteTreeWithTimeout(repoRoot string, timeout time.Duration) (string, error) {
	return gitWriteTreeWithRunner(repoRoot, timeout, gitOutputContext)
}

type gitOutputRunner func(context.Context, string, ...string) (string, error)

func gitWriteTreeWithRunner(repoRoot string, timeout time.Duration, output gitOutputRunner) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	lockPath, err := gitIndexLockPath(ctx, repoRoot, output)
	if err != nil {
		return "", err
	}
	var lastContention error
	for backoff := gitRetryInitial; ; backoff = min(backoff*2, gitRetryMaximum) {
		lockObserved := gitIndexLockPresent(lockPath)
		indexTree, err := output(ctx, repoRoot, "write-tree")
		if err == nil {
			return indexTree, nil
		}
		if !gitIndexLockContention(err, lockPath, lockObserved) {
			if ctx.Err() != nil && lastContention != nil && gitIndexLockPresent(lockPath) {
				return "", fmt.Errorf("git index remained locked for command proof snapshot after %s: %w", timeout, lastContention)
			}
			return "", err
		}
		lastContention = err
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", fmt.Errorf("git index remained locked for command proof snapshot after %s: %w", timeout, lastContention)
		case <-timer.C:
		}
	}
}

func gitIndexLockPath(ctx context.Context, repoRoot string, output gitOutputRunner) (string, error) {
	path, err := output(ctx, repoRoot, "rev-parse", "--git-path", "index.lock")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(repoRoot, path)
	}
	return filepath.Clean(path), nil
}

func gitIndexLockContention(err error, lockPath string, lockObserved bool) bool {
	var commandErr *gitCommandError
	if !errors.As(err, &commandErr) {
		return false
	}
	return lockObserved || gitIndexLockPresent(lockPath)
}

func gitIndexLockPresent(lockPath string) bool {
	info, statErr := os.Lstat(lockPath)
	return statErr == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0
}

func gitHead(repoRoot string) (string, error) {
	head, err := gitOutput(repoRoot, "rev-parse", "--verify", "HEAD")
	if err == nil {
		return head, nil
	}
	// Only a symbolic HEAD whose target ref does not exist is unborn; a
	// timeout, broken ref or unreadable repository stays an error.
	ref, symbolicErr := gitOutput(repoRoot, "symbolic-ref", "--quiet", "HEAD")
	if symbolicErr != nil || ref == "" {
		return "", err
	}
	_, verifyErr := gitOutput(repoRoot, "show-ref", "--verify", "--quiet", ref)
	var exitErr *exec.ExitError
	if errors.As(verifyErr, &exitErr) && exitErr.ExitCode() == 1 {
		return "UNBORN", nil
	}
	return "", err
}

func canonicalRepoRoot(repoRoot string) (string, error) {
	resolved, err := pathidentity.ResolveExisting(repoRoot)
	if err != nil {
		return "", fmt.Errorf("resolve repo root filesystem identity: %w", err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat repo root: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("repo root is not a directory: %s", resolved)
	}
	inside, err := gitOutput(resolved, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		return "", err
	}
	if inside != "true" {
		return "", fmt.Errorf("path is not inside a Git working tree: %s", resolved)
	}
	return resolved, nil
}

// checkCleanAgainstIndex is the working-tree cleanliness seam.
var checkCleanAgainstIndex = requireCleanAgainstIndex

func requireCleanAgainstIndex(repoRoot string) error {
	ctx, cancel := context.WithTimeout(context.Background(), gitCommandTimeout)
	defer cancel()
	cmd := gitexec.CommandContext(ctx, repoRoot, nil, "diff", "--quiet", "--ignore-submodules=none", "--")
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("inspect tracked unstaged changes: git diff timed out after %s", gitCommandTimeout)
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			return errors.New("tracked unstaged changes exist; stage or revert them before reconc exec --staged")
		}
		return fmt.Errorf("inspect tracked unstaged changes: %w", err)
	}
	// `:/` lists untracked paths from the top level even when the policy root
	// is a subdirectory; a cwd-relative listing would miss them.
	untracked, err := gitOutputBytes(repoRoot, "ls-files", "--others", "--exclude-standard", "-z", "--full-name", "--", ":/")
	if err != nil {
		return err
	}
	if len(untracked) != 0 {
		first := string(bytes.SplitN(untracked, []byte{0}, 2)[0])
		return fmt.Errorf("untracked path %q exists; stage or remove it before reconc exec --staged", first)
	}
	return nil
}

func gitOutput(repoRoot string, args ...string) (string, error) {
	out, err := gitOutputBytes(repoRoot, args...)
	return strings.TrimSpace(string(out)), err
}

func gitOutputBytes(repoRoot string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitCommandTimeout)
	defer cancel()
	out, err := gitOutputBytesContext(ctx, repoRoot, args...)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("git %s timed out after %s", strings.Join(args, " "), gitCommandTimeout)
	}
	return out, err
}

func gitOutputContext(ctx context.Context, repoRoot string, args ...string) (string, error) {
	out, err := gitOutputBytesContext(ctx, repoRoot, args...)
	return strings.TrimSpace(string(out)), err
}

func gitOutputBytesContext(ctx context.Context, repoRoot string, args ...string) ([]byte, error) {
	cmd := gitexec.CommandContext(ctx, repoRoot, nil, args...)
	stdout, err := boundedexec.NewBuffer(maxGitOutputBytes)
	if err != nil {
		return nil, fmt.Errorf("initialize git stdout capture: %w", err)
	}
	stderr, err := boundedexec.NewBuffer(maxGitOutputBytes)
	if err != nil {
		return nil, fmt.Errorf("initialize git stderr capture: %w", err)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), ctx.Err())
	}
	if stdout.Truncated() || stderr.Truncated() {
		return nil, fmt.Errorf("git %s output exceeds %d bytes", strings.Join(args, " "), maxGitOutputBytes)
	}
	if err != nil {
		return nil, &gitCommandError{args: append([]string(nil), args...), cause: err, stderr: strings.TrimSpace(stderr.String())}
	}
	return stdout.Bytes(), nil
}

type gitCommandError struct {
	args   []string
	cause  error
	stderr string
}

func (e *gitCommandError) Error() string {
	return fmt.Sprintf("git %s: %v: %s", strings.Join(e.args, " "), e.cause, e.stderr)
}

func (e *gitCommandError) Unwrap() error { return e.cause }
