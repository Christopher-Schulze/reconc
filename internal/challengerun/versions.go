package challengerun

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/workstate"
)

// unreadable is no valid content in any language a test command loads. PHP
// prints everything outside its tags, so the text opens one.
const unreadable = ")<?php )\nreconc: this file was made unreadable on purpose\n"

// content selects what a file of the change holds in the copy.
type content uint8

const (
	newContent content = iota
	oldContent
	noContent
)

func contentOf(side challenge.Side) content {
	if side == challenge.Old {
		return oldContent
	}
	return newContent
}

// versions holds the old and the new content of one half of the change and puts
// it into the copy.
type versions struct {
	// root is the policy root inside the copy.
	root string
	// store holds the directories "new" and "old" of one half of the change.
	store string
	paths []string
	// present is what the files hold now.
	present content
	// lastStamp keeps modification times rising by whole seconds, starting after
	// the newest file of the change. Python takes compiled code for current if
	// second and size are equal.
	lastStamp time.Time
}

// prepareVersions takes the new content from the copy and the old content from
// the base.
func prepareVersions(ctx context.Context, root, store, base string, files []changedFile) (*versions, error) {
	prepared := &versions{root: root, store: store, paths: pathsOf(files)}
	var inBase []string
	for _, file := range files {
		if info, err := os.Lstat(prepared.inCopy(file.path)); err == nil && info.ModTime().After(prepared.lastStamp) {
			prepared.lastStamp = info.ModTime().Truncate(time.Second)
		}
		if err := prepared.keep("new", file.path); err != nil {
			return nil, err
		}
		if err := prepared.clear(file.path); err != nil {
			return nil, err
		}
		if file.inBase {
			inBase = append(inBase, file.path)
		}
	}
	if len(inBase) > 0 && base != workstate.Unborn {
		if _, err := runGit(ctx, root, strings.Join(inBase, "\x00"), "--literal-pathspecs", "restore", "--source="+base, "--worktree",
			"--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return nil, err
		}
	}
	for _, file := range files {
		if file.inBase {
			if err := prepared.keep("old", file.path); err != nil {
				return nil, err
			}
			if err := prepared.clear(file.path); err != nil {
				return nil, err
			}
		}
	}
	for _, file := range files {
		if err := prepared.write(file.path, newContent); err != nil {
			return nil, err
		}
	}
	return prepared, nil
}

func (versions *versions) stored(version, path string) string {
	return filepath.Join(versions.store, version, filepath.FromSlash(path))
}

func (versions *versions) inCopy(path string) string {
	return filepath.Join(versions.root, filepath.FromSlash(path))
}

// keep stores the content the copy holds now.
func (versions *versions) keep(version, path string) error {
	source := versions.inCopy(path)
	if noFile(source) {
		return nil
	}
	target := versions.stored(version, path)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	return copyOne(source, target)
}

// noFile reports whether a version lacks the path. A directory in its place is
// listed by its own files.
func noFile(path string) bool {
	info, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || err == nil && info.IsDir()
}

func copyOne(source, target string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		link, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(link, target)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", source)
	}
	if err := copyContent(source, target); err != nil {
		return err
	}
	return errors.Join(os.Chmod(target, info.Mode().Perm()), os.Chtimes(target, time.Time{}, info.ModTime()))
}

// clear removes a file and the directories that only it kept alive.
func (versions *versions) clear(path string) error {
	full := versions.inCopy(path)
	if noFile(full) {
		return nil
	}
	if err := os.Remove(full); err != nil {
		return err
	}
	for directory := filepath.Dir(full); directory != versions.root && inside(versions.root, directory); directory = filepath.Dir(directory) {
		if os.Remove(directory) != nil {
			return nil
		}
	}
	return nil
}

// put gives every file the wanted content.
func (versions *versions) put(wanted content) error {
	if versions.present == wanted || len(versions.paths) == 0 {
		return nil
	}
	// A file can take the place of a directory, so all paths go first.
	for _, path := range versions.paths {
		if err := versions.clear(path); err != nil {
			return err
		}
	}
	stamp := time.Now().Truncate(time.Second)
	if !stamp.After(versions.lastStamp) {
		stamp = versions.lastStamp.Add(time.Second)
	}
	versions.lastStamp = stamp
	for _, path := range versions.paths {
		if err := versions.write(path, wanted); err != nil {
			return err
		}
		if info, err := os.Lstat(versions.inCopy(path)); err == nil && info.Mode().IsRegular() {
			if err := os.Chtimes(versions.inCopy(path), time.Time{}, stamp); err != nil {
				return err
			}
		}
	}
	versions.present = wanted
	return nil
}

func (versions *versions) write(path string, wanted content) error {
	version := map[content]string{newContent: "new", oldContent: "old", noContent: "new"}[wanted]
	source := versions.stored(version, path)
	if noFile(source) {
		return nil
	}
	target := versions.inCopy(path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := copyOne(source, target); err != nil || wanted != noContent {
		return err
	}
	info, err := os.Lstat(target)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		if err := os.Remove(target); err != nil {
			return err
		}
	}
	if err := os.WriteFile(target, []byte(unreadable), 0o600); err != nil {
		return err
	}
	return os.Chmod(target, info.Mode().Perm()|0o600)
}

// changedLines counts the lines of the new content, and those of the old
// content where nothing took their place.
func (versions *versions) changedLines(ctx context.Context) (int, error) {
	for _, version := range []string{"old", "new"} {
		if err := os.MkdirAll(filepath.Join(versions.store, version), 0o700); err != nil {
			return 0, err
		}
	}
	command := gitexec.CommandContext(ctx, versions.store, nil, "diff", "--no-index", "-U0", "--no-color", "--no-renames",
		"--no-ext-diff", "--no-textconv", "old", "new")
	output, err := boundedexec.Output(command, maxGitOutput)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return 0, fmt.Errorf("compare the versions: %w", err)
	}
	total := 0
	for line := range strings.Lines(string(output)) {
		header, found := strings.CutPrefix(line, "@@ -")
		if !found {
			continue
		}
		before, after, _ := strings.Cut(header, " +")
		after, _, _ = strings.Cut(after, " @@")
		if added := hunkSize(after); added > 0 {
			total += added
		} else {
			total += hunkSize(before)
		}
	}
	return total, nil
}

func hunkSize(text string) int {
	_, size, given := strings.Cut(text, ",")
	if !given {
		return 1
	}
	lines, err := strconv.Atoi(size)
	if err != nil {
		return 0
	}
	return lines
}
