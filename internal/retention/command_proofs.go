package retention

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/commandreceipt"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/pathidentity"
)

var (
	errProtectedStateArtifact = errors.New("state artifact is current")
	errExpiredStateArtifact   = errors.New("state artifact has expired")
)

// Inspect the same receipt contract used by the evidence loader. Comparing the
// index to its tree is read-only and also works inside a real Git commit hook,
// where Git may hold index.lock or supply a temporary commit index.
func inspectCommandProof(ctx context.Context, options Options) stateArtifactInspector {
	return func(path, name string, info os.FileInfo) error {
		if info.Size() > commandreceipt.MaxSize {
			return nil
		}
		body, identity, err := boundedio.ReadRegularFileSnapshot(path, commandreceipt.MaxSize)
		if err != nil {
			return err
		}
		if !sameArtifactSnapshot(info, identity) {
			return errors.New("command proof changed during inspection")
		}
		proof, err := commandreceipt.Decode(body, name, options.Now, 0)
		if err != nil {
			return nil // Invalid bytes cannot become evidence and remain reclaimable.
		}
		if options.Policy.CommandProofs.MaxAge > 0 && options.Now.Sub(proof.CompletedAt) > options.Policy.CommandProofs.MaxAge {
			return errExpiredStateArtifact
		}
		root, err := pathidentity.ResolveExisting(options.RepoRoot)
		if err != nil {
			return err
		}
		if proof.RepoRoot != root {
			return nil
		}
		known := options.VerifiedCommandProof
		if known != nil && known.RepoRoot == proof.RepoRoot && known.Head == proof.Head && known.IndexTree == proof.IndexTree {
			return errProtectedStateArtifact
		}
		return inspectCommandProofCandidate(ctx, root, proof)
	}
}

func inspectCommandProofCandidate(ctx context.Context, root string, proof commandreceipt.Proof) error {
	// Receipts are untrusted input. Never let a tree string become a Git
	// option, pathspec or revision expression during cleanup.
	object, decodeErr := hex.DecodeString(proof.IndexTree)
	if decodeErr != nil || len(object) != 20 && len(object) != 32 {
		return nil
	}
	head, err := commandProofHead(ctx, root)
	if err != nil {
		return err
	}
	if proof.Head != head {
		return nil
	}
	_, err = commandProofGit(ctx, root, "diff", "--cached", "--quiet", "--no-ext-diff", "--no-textconv", "--ignore-submodules=none", proof.IndexTree, "--")
	if err == nil {
		return errProtectedStateArtifact
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	return err
}

func commandProofHead(ctx context.Context, repo string) (string, error) {
	head, err := commandProofGit(ctx, repo, "rev-parse", "--verify", "HEAD")
	if err == nil {
		return head, nil
	}
	ref, symbolicErr := commandProofGit(ctx, repo, "symbolic-ref", "--quiet", "HEAD")
	if symbolicErr != nil || ref == "" {
		return "", err
	}
	_, verifyErr := commandProofGit(ctx, repo, "show-ref", "--verify", "--quiet", ref)
	var exit *exec.ExitError
	if errors.As(verifyErr, &exit) && exit.ExitCode() == 1 {
		return "UNBORN", nil
	}
	return "", err
}

func commandProofGit(ctx context.Context, repo string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	output, err := boundedexec.NewBuffer(16 << 10)
	if err != nil {
		return "", err
	}
	command := gitexec.CommandContext(ctx, repo, nil, args...)
	command.Env = append(command.Env, "GIT_NO_REPLACE_OBJECTS=1")
	command.Stdout, command.Stderr = output, output
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("inspect command proof candidate: %w: %s", err, strings.TrimSpace(output.String()))
	}
	if output.Truncated() {
		return "", errors.New("command proof candidate output exceeds limit")
	}
	return strings.TrimSpace(output.String()), nil
}
