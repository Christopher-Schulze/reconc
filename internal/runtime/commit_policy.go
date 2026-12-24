package runtime

import (
	"context"
	"os"
	"path/filepath"

	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/ingest"
)

// PolicyInCommit reports whether the commit under preparation belongs to a
// repository with a Reconc policy: in the worktree, in the index, or in the
// commit before it. A commit that deletes the policy therefore is still judged.
// A failing Git command counts as a policy, so its cause is reported later.
func PolicyInCommit(repoRoot string) bool {
	if _, err := os.Lstat(filepath.Join(repoRoot, filepath.FromSlash(ingest.LockfilePath))); !os.IsNotExist(err) || hasPolicySource(repoRoot) {
		return true
	}
	paths := append([]string{ingest.LockfilePath, "policies"}, ingest.ConfigCandidates...)
	for _, arguments := range [][]string{{"ls-files", "--cached", "--"}, {"ls-tree", "--name-only", "HEAD", "--"}} {
		ctx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
		output, err := gitexec.CommandContext(ctx, repoRoot, nil, append(arguments, paths...)...).Output()
		cancel()
		if err != nil || len(output) > 0 {
			return true
		}
	}
	return false
}
