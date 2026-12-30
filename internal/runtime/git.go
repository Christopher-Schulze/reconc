package runtime

import (
	"context"
	"fmt"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	rerrors "reconc.dev/reconc/internal/errors"
	"reconc.dev/reconc/internal/gitexec"
)

const (
	gitDiffTimeout        = 15 * time.Second
	maxGitDiffOutputBytes = 4 << 20
)

// GitMode names which kind of diff was requested.
type GitMode string

const (
	GitModeStaged GitMode = "staged"
	GitModeRange  GitMode = "range"
)

// GitDiffMetadata describes which git command produced the write paths.
// Surfaced in the CheckReport so users can audit "this is what we
// looked at".
type GitDiffMetadata struct {
	Mode           GitMode `json:"mode"`
	Base           string  `json:"base,omitempty"`
	Head           string  `json:"head,omitempty"`
	GitCommand     string  `json:"git_command"`
	WritePathCount int     `json:"write_path_count"`
}

// CollectGitWritePaths shells out to git to produce a list of changed
// files relative to the repo root. POSIX-style paths returned (matches
// what the evaluator expects).
//
// Modes:
//   - staged=true:                 git diff --cached --no-renames --name-only
//   - staged=false, base+head set: git diff <base>...<head> --no-renames --name-only
//   - both staged and base/head -> error (caller must pick one)
//
// head defaults to "HEAD" when base is set but head is empty.
//
// On any git failure (binary missing, repo not a git repo, ref not
// found), returns *GitError with the underlying stderr.
func CollectGitWritePaths(repoRoot string, staged bool, base, head string) ([]string, GitDiffMetadata, error) {
	if staged && (base != "" || head != "") {
		return nil, GitDiffMetadata{}, &rerrors.GitError{
			Message: "specify either --staged OR --base/--head, not both",
		}
	}
	if !staged && base == "" {
		return nil, GitDiffMetadata{}, &rerrors.GitError{
			Message: "git diff requires either --staged or --base <ref> [--head <ref>]",
		}
	}

	// -z emits verbatim NUL-terminated path bytes. Without it git
	// quotes and octal-escapes non-ASCII or special filenames (per
	// core.quotepath), and those escaped strings silently match no
	// policy glob.
	var args []string
	var commandStr string
	mode := GitModeStaged
	resolvedHead := head
	if staged {
		// Repository config (diff.ignoreSubmodules, submodule.<name>.ignore)
		// survives the hermetic environment and would hide a committed
		// submodule bump from every path rule.
		args = []string{"diff", "--cached", "--relative", "--no-renames", "--ignore-submodules=none", "--name-only", "-z"}
		commandStr = "git diff --cached --relative --no-renames --ignore-submodules=none --name-only -z"
	} else {
		if resolvedHead == "" {
			resolvedHead = "HEAD"
		}
		mode = GitModeRange
		spec := fmt.Sprintf("%s...%s", base, resolvedHead)
		args = []string{"diff", spec, "--relative", "--no-renames", "--ignore-submodules=none", "--name-only", "-z"}
		commandStr = "git diff " + spec + " --relative --no-renames --ignore-submodules=none --name-only -z"
	}

	ctx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
	defer cancel()
	cmd := gitexec.CommandContext(ctx, repoRoot, nil, args...)
	stdout, err := boundedexec.NewBuffer(maxGitDiffOutputBytes)
	if err != nil {
		return nil, GitDiffMetadata{}, &rerrors.GitError{Message: "initialize bounded git stdout: " + err.Error(), Cause: err}
	}
	stderr, err := boundedexec.NewBuffer(maxGitDiffOutputBytes)
	if err != nil {
		return nil, GitDiffMetadata{}, &rerrors.GitError{Message: "initialize bounded git stderr: " + err.Error(), Cause: err}
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err = cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, GitDiffMetadata{}, &rerrors.GitError{Message: commandStr + " timed out", Cause: ctx.Err()}
	}
	if stdout.Truncated() || stderr.Truncated() {
		return nil, GitDiffMetadata{}, &rerrors.GitError{Message: fmt.Sprintf("%s output exceeds %d bytes", commandStr, maxGitDiffOutputBytes)}
	}
	if err != nil {
		if mode == GitModeRange {
			if problem := rangeProblem(ctx, repoRoot, base, resolvedHead); problem != "" {
				return nil, GitDiffMetadata{}, &rerrors.GitError{Message: problem, Cause: err}
			}
		}
		stderrText := strings.TrimSpace(stderr.String())
		msg := commandStr + " failed"
		if stderrText != "" {
			msg += ": " + stderrText
		}
		return nil, GitDiffMetadata{}, &rerrors.GitError{Message: msg, Cause: err}
	}

	// Parse output: NUL-terminated records, possibly one empty
	// trailing record. Path bytes are verbatim (git already returns
	// POSIX-style paths) and must not be trimmed.
	records := strings.Split(stdout.String(), "\x00")
	paths := make([]string, 0, len(records))
	for _, record := range records {
		if record == "" {
			continue
		}
		paths = append(paths, record)
	}

	metadata := GitDiffMetadata{
		Mode:           mode,
		Base:           base,
		Head:           resolvedHead,
		GitCommand:     commandStr,
		WritePathCount: len(paths),
	}
	if staged {
		metadata.Base = ""
		metadata.Head = ""
	}
	return paths, metadata, nil
}

// rangeProblem says what is missing to compare two revisions, or "". A fresh clone
// of a CI system usually holds only the newest commit.
func rangeProblem(ctx context.Context, repoRoot, base, head string) string {
	answer := func(args ...string) (string, bool) {
		output, err := boundedexec.Output(gitexec.CommandContext(ctx, repoRoot, nil, args...), maxGitDiffOutputBytes)
		return strings.TrimSpace(string(output)), err == nil
	}
	known := func(revision string) bool {
		_, found := answer("rev-parse", "--verify", "--quiet", revision+"^{commit}")
		return found
	}
	const deepen = "this clone is shallow and does not hold %s; fetch the whole history first, in GitHub Actions with `fetch-depth: 0` for actions/checkout, elsewhere with `git fetch --unshallow`"
	shallow, _ := answer("rev-parse", "--is-shallow-repository")
	for _, revision := range []string{base, head} {
		switch {
		case known(revision):
		case shallow == "true":
			return fmt.Sprintf(deepen, revision)
		case known("origin/" + revision):
			return fmt.Sprintf("there is no revision %s here, but origin/%s; name that one", revision, revision)
		default:
			return fmt.Sprintf("there is no revision %s here; fetch it or name another one", revision)
		}
	}
	if _, found := answer("merge-base", base, head); !found {
		if shallow == "true" {
			return fmt.Sprintf(deepen, "the common ancestor of "+base+" and "+head)
		}
		return fmt.Sprintf("%s and %s have no common ancestor, so there is no change to look at", base, head)
	}
	return ""
}

// SameCommit reports whether two revisions name one commit.
func SameCommit(repoRoot, one, other string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
	defer cancel()
	output, err := boundedexec.Output(gitexec.CommandContext(ctx, repoRoot, nil, "rev-parse", "--verify", "--quiet", one+"^{commit}"), maxGitDiffOutputBytes)
	if err != nil {
		return false
	}
	second, err := boundedexec.Output(gitexec.CommandContext(ctx, repoRoot, nil, "rev-parse", "--verify", "--quiet", other+"^{commit}"), maxGitDiffOutputBytes)
	return err == nil && string(output) == string(second)
}

// GitPrefix leads from the root of the Git repository to a directory in it. It is
// empty at the root and where Git cannot tell.
func GitPrefix(directory string) string {
	ctx, cancel := context.WithTimeout(context.Background(), gitDiffTimeout)
	defer cancel()
	output, err := boundedexec.Output(gitexec.CommandContext(ctx, directory, nil, "rev-parse", "--show-prefix"), maxGitDiffOutputBytes)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(string(output), "\n")
}
