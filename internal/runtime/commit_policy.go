package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/ingest"
	"reconc.dev/reconc/internal/policy"
)

const (
	maxPolicyListingBytes = 1 << 20
	inlinePolicyFence     = "```reconc"
)

var entryDocuments = []string{"AGENTS.md", "CLAUDE.md", "start.md"}

// PolicyInCommit reports whether the commit under preparation belongs to a
// repository with a Reconc policy: in the worktree, in the index, or in the
// commit before it. A commit that deletes the policy therefore is still judged.
// A failing Git command counts as a policy, so its cause is reported later.
func PolicyInCommit(repoRoot string) bool {
	if _, err := os.Lstat(filepath.Join(repoRoot, filepath.FromSlash(ingest.LockfilePath))); !os.IsNotExist(err) || hasPolicySource(repoRoot) {
		return true
	}
	files := append([]string{"--", ingest.LockfilePath, "policies"}, ingest.ConfigCandidates...)
	return gitNamesAFile(repoRoot, append([]string{"ls-files", "--cached"}, files...)...) ||
		gitNamesAFile(repoRoot, append([]string{"ls-tree", "--name-only", "HEAD"}, files...)...) ||
		inlinePolicyInGit(repoRoot, "--cached", entryDocuments...) || inlinePolicyInGit(repoRoot, "HEAD", entryDocuments...)
}

// UnstagedPolicyChange returns the first of the changed paths that is part of the
// policy. Such a change decides about a commit that does not contain it.
func UnstagedPolicyChange(repoRoot string, paths []string) string {
	sources := map[string]bool{}
	if bundle, err := ingest.LoadPolicySources(repoRoot); err == nil {
		for _, source := range bundle.Sources {
			switch source.Kind {
			case policy.SourceClaudeMD, policy.SourceAgentsMD, policy.SourceStartMD:
				// Prose. An inline block has a record of its own.
			default:
				sources[source.Path] = true
			}
		}
	}
	for _, path := range paths {
		isConfig := path == ingest.LockfilePath || strings.HasPrefix(path, "policies/") || slices.Contains(ingest.ConfigCandidates, path)
		isEntry := slices.ContainsFunc(entryDocuments, func(name string) bool { return strings.EqualFold(name, path) })
		if isConfig || sources[path] || isEntry && inlinePolicyInGit(repoRoot, "--cached", path) {
			return path
		}
	}
	return ""
}

// inlinePolicyInGit reports a policy block in the entry documents of the index
// or of a commit.
func inlinePolicyInGit(repoRoot, source string, documents ...string) bool {
	arguments := []string{"grep", "-l", "-F", "-e", inlinePolicyFence, source, "--"}
	for _, document := range documents {
		arguments = append(arguments, ":(icase)"+document)
	}
	return gitNamesAFile(repoRoot, arguments...)
}

func gitNamesAFile(repoRoot string, arguments ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
	defer cancel()
	output, err := boundedexec.Output(gitexec.CommandContext(ctx, repoRoot, nil, arguments...), maxPolicyListingBytes)
	var exit *exec.ExitError
	if arguments[0] == "grep" && errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false
	}
	return err != nil || len(output) > 0
}
