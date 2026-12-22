package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/pathidentity"
)

const maxEvidenceFileBytes int64 = 4 << 20

type evaluationPathState struct {
	repoRoot     string
	resolvedRoot string
	rootIdentity os.FileInfo
	prospective  *pathidentity.ProspectiveResolver
}

type prospectiveResolverKey struct{}

// WithProspectiveResolver returns a context whose evaluations resolve paths
// through resolver. One hook request shares one resolver between its read-path
// filter and its policy checks, so each recorded path is resolved once and
// later only revalidated.
func WithProspectiveResolver(ctx context.Context, resolver *pathidentity.ProspectiveResolver) context.Context {
	return context.WithValue(ctx, prospectiveResolverKey{}, resolver)
}

func prospectiveResolverFrom(ctx context.Context) *pathidentity.ProspectiveResolver {
	resolver, _ := ctx.Value(prospectiveResolverKey{}).(*pathidentity.ProspectiveResolver)
	return resolver
}

type foreignReadPathsDroppedKey struct{}

// WithForeignReadPathsDropped returns a context whose evaluations drop an
// absolute read path that cannot be resolved or resolves outside the
// repository instead of failing on it. Hook evidence records reads anywhere
// on disk, and only the repository's own reads can satisfy policy; relative
// read paths keep their boundary check.
func WithForeignReadPathsDropped(ctx context.Context) context.Context {
	return context.WithValue(ctx, foreignReadPathsDroppedKey{}, true)
}

func foreignReadPathsDropped(ctx context.Context) bool {
	dropped, _ := ctx.Value(foreignReadPathsDroppedKey{}).(bool)
	return dropped
}

type pendingWritePathsKey struct{}

// WithPendingWritePaths returns a context whose evaluations know which write
// paths the request decides about. Each of them is observed on every use; all
// other write paths are recorded evidence, whose directories are inspected
// once per evaluation like those of recorded reads.
func WithPendingWritePaths(ctx context.Context, pending []string) context.Context {
	paths := make(map[string]struct{}, len(pending))
	for _, path := range pending {
		paths[path] = struct{}{}
	}
	return context.WithValue(ctx, pendingWritePathsKey{}, paths)
}

// recordedWritePath returns the predicate for recorded write paths, or nil
// when the caller did not separate them from pending ones.
func recordedWritePath(ctx context.Context) func(string) bool {
	pending, ok := ctx.Value(pendingWritePathsKey{}).(map[string]struct{})
	if !ok {
		return nil
	}
	return func(path string) bool {
		_, isPending := pending[path]
		return !isPending
	}
}

func newEvaluationPathState(repoRoot string) (*evaluationPathState, error) {
	return newEvaluationPathStateWithRootResolver(repoRoot, pathidentity.ResolveExisting, nil)
}

func newEvaluationPathStateWithRootResolver(repoRoot string, resolveRoot func(string) (string, error), prospective *pathidentity.ProspectiveResolver) (*evaluationPathState, error) {
	resolvedRoot, err := resolveRoot(repoRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve repo filesystem identity: %w", err)
	}
	identity, err := os.Stat(resolvedRoot)
	if err != nil {
		return nil, fmt.Errorf("inspect resolved repo filesystem identity: %w", err)
	}
	// Go resolves Windows file IDs lazily inside os.SameFile. Compare two
	// known-current snapshots now so the stored identity is frozen before the
	// lexical root can be replaced during evaluation.
	confirmation, err := os.Stat(resolvedRoot)
	if err != nil {
		return nil, fmt.Errorf("confirm resolved repo filesystem identity: %w", err)
	}
	if !os.SameFile(identity, confirmation) {
		return nil, fmt.Errorf("resolved repository root changed during identity capture")
	}
	if prospective == nil {
		prospective = pathidentity.NewProspectiveResolver()
	}
	return &evaluationPathState{
		repoRoot: repoRoot, resolvedRoot: resolvedRoot, rootIdentity: identity,
		prospective: prospective,
	}, nil
}

func (s *evaluationPathState) revalidateRoot() error {
	if s == nil || s.resolvedRoot == "" || s.rootIdentity == nil {
		return fmt.Errorf("resolved repository root identity is unavailable")
	}
	current, err := os.Stat(s.resolvedRoot)
	if err != nil {
		return fmt.Errorf("revalidate repository root filesystem identity: %w", err)
	}
	if !os.SameFile(s.rootIdentity, current) {
		return fmt.Errorf("repository root filesystem identity changed during evaluation")
	}
	return nil
}

func (s *evaluationPathState) resolvePolicyFile(relative string) (string, error) {
	if err := s.revalidateRoot(); err != nil {
		return "", err
	}
	return resolvePolicyFileWithResolvedRoot(s.repoRoot, s.resolvedRoot, relative, s.prospective)
}

func resolvePolicyFile(repoRoot, relative string) (string, error) {
	state, err := newEvaluationPathState(repoRoot)
	if err != nil {
		return "", fmt.Errorf("resolve repository root for policy file %q: %w", relative, err)
	}
	return state.resolvePolicyFile(relative)
}

func resolvePolicyFileWithResolvedRoot(repoRoot, resolvedRoot, relative string, prospective *pathidentity.ProspectiveResolver) (string, error) {
	configured := filepath.FromSlash(relative)
	cleaned := filepath.Clean(configured)
	if configured == "" || pathidentity.Rooted(relative) || pathidentity.EscapesLexically(relative) ||
		cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", &rerrors.RepoBoundaryError{Path: relative, RepoRoot: repoRoot}
	}
	if prospective == nil {
		prospective = pathidentity.NewProspectiveResolver()
	}
	resolved, err := prospective.Resolve(filepath.Join(resolvedRoot, cleaned))
	if err != nil {
		return "", fmt.Errorf("resolve policy file %q: %w", relative, err)
	}
	rel, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil {
		return "", fmt.Errorf("validate policy file %q containment: %w", relative, err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", &rerrors.RepoBoundaryError{Path: relative, RepoRoot: resolvedRoot}
	}
	return resolved, nil
}
