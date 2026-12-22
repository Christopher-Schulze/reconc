package challengerun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/workstate"
)

const (
	gitTimeout      = time.Minute
	maxGitOutput    = 64 << 20
	regularGitlink  = "160000"
	missingFileMode = "000000"
)

// git returns the output of one read-only Git process.
func git(ctx context.Context, directory string, args ...string) (string, error) {
	return runGit(ctx, directory, "", args...)
}

func runGit(ctx context.Context, directory, input string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	command := gitexec.CommandContext(ctx, directory, nil, args...)
	if input != "" {
		command.Stdin = strings.NewReader(input)
	}
	output, err := boundedexec.Output(command, maxGitOutput)
	if err != nil {
		detail := ""
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			detail = ": " + strings.TrimSpace(string(exit.Stderr))
		}
		return "", fmt.Errorf("git %s: %w%s", args[0], err, detail)
	}
	return string(output), nil
}

// resolveCommit returns the object ID of a commit, or "" if there is none.
func resolveCommit(ctx context.Context, directory, revision string) string {
	output, err := git(ctx, directory, "rev-parse", "--verify", "--quiet", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(output)
}

// Base is the version a change is compared with.
type Base struct {
	// Commit is an object ID or workstate.Unborn.
	Commit string
	// Source says why it was chosen.
	Source string
}

// baseQuestion holds what the choice of a base depends on.
type baseQuestion struct {
	root      string
	explicit  string
	startHead string
	head      string
	// changedSinceHead reports whether the rule covers uncommitted changes.
	changedSinceHead func() (bool, error)
}

func chooseBase(ctx context.Context, question baseQuestion) (Base, error) {
	if question.explicit != "" {
		commit := resolveCommit(ctx, question.root, question.explicit)
		if commit == "" {
			return Base{}, fmt.Errorf("--base %s is not a commit of this repository", question.explicit)
		}
		return Base{Commit: commit, Source: question.explicit}, nil
	}
	if question.head == workstate.Unborn {
		return Base{Commit: workstate.Unborn, Source: challenge.EmptyRepository}, nil
	}
	if start := question.startHead; start == workstate.Unborn {
		return Base{Commit: start, Source: challenge.SessionStart}, nil
	} else if start != "" {
		if _, err := git(ctx, question.root, "merge-base", "--is-ancestor", start, question.head); err == nil {
			return Base{Commit: start, Source: challenge.SessionStart}, nil
		}
	}
	changed, err := question.changedSinceHead()
	if err != nil {
		return Base{}, err
	}
	if changed {
		return Base{Commit: question.head, Source: challenge.LastCommit}, nil
	}
	if upstream := resolveCommit(ctx, question.root, "@{upstream}"); upstream != "" {
		output, err := git(ctx, question.root, "merge-base", upstream, question.head)
		if common := strings.TrimSpace(output); err == nil && common != "" && common != question.head {
			return Base{Commit: common, Source: challenge.UpstreamBranch}, nil
		}
	}
	if parent := resolveCommit(ctx, question.root, question.head+"^1"); parent != "" {
		return Base{Commit: parent, Source: challenge.ParentCommit}, nil
	}
	if shallow, err := git(ctx, question.root, "rev-parse", "--is-shallow-repository"); err == nil && strings.TrimSpace(shallow) == "true" {
		return Base{}, errors.New("this shallow clone does not contain the parent commit; fetch it or name one with --base")
	}
	return Base{Commit: workstate.Unborn, Source: challenge.EmptyRepository}, nil
}

// changedFile is one path that differs between the base and the worktree.
type changedFile struct {
	path string
	// inBase is true when the base holds the path.
	inBase bool
	// submodule is true when either version is a submodule.
	submodule bool
}

// treeish returns what Git compares with: the commit or the empty tree.
func treeish(ctx context.Context, root, commit string) (string, error) {
	if commit != workstate.Unborn {
		return commit, nil
	}
	empty, err := git(ctx, root, "hash-object", "-t", "tree", os.DevNull)
	return strings.TrimSpace(empty), err
}

// changedFiles lists every path below root that differs from the base,
// untracked files included.
func changedFiles(ctx context.Context, root, base string) ([]changedFile, error) {
	tree, err := treeish(ctx, root, base)
	if err != nil {
		return nil, err
	}
	output, err := git(ctx, root, "diff", "--raw", "-z", "--relative", "--no-renames", "--no-abbrev",
		"--no-ext-diff", "--no-textconv", "--ignore-submodules=none", tree, "--")
	if err != nil {
		return nil, err
	}
	files := map[string]changedFile{}
	fields := strings.Split(output, "\x00")
	for index := 0; index+1 < len(fields); index += 2 {
		modes := strings.Fields(strings.TrimPrefix(fields[index], ":"))
		if len(modes) < 5 {
			return nil, errors.New("git diff gave an unreadable record")
		}
		file := files[fields[index+1]]
		file.path = fields[index+1]
		file.inBase = file.inBase || modes[0] != missingFileMode
		file.submodule = file.submodule || modes[0] == regularGitlink || modes[1] == regularGitlink
		files[file.path] = file
	}
	untracked, err := git(ctx, root, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	for _, path := range strings.Split(untracked, "\x00") {
		if _, known := files[path]; path != "" && !known {
			files[path] = changedFile{path: path, submodule: strings.HasSuffix(path, "/")}
		}
	}
	changed := make([]changedFile, 0, len(files))
	for _, file := range files {
		changed = append(changed, file)
	}
	slices.SortFunc(changed, func(a, b changedFile) int { return strings.Compare(a.path, b.path) })
	return changed, nil
}

func pathsOf(files []changedFile) []string {
	paths := make([]string, len(files))
	for index, file := range files {
		paths[index] = file.path
	}
	return paths
}
