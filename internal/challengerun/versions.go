package challengerun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/workstate"
)

// unreadable is no valid content in any language a test command loads. PHP
// prints everything outside its tags, so the text opens one.
const unreadable = ")<?php )\nreconc: this file was made unreadable on purpose\n"

// version is what one file of the change holds in the copy.
type version uint8

const (
	newVersion version = iota
	oldVersion
	unreadableVersion
	// partialVersion is the new content without one part.
	partialVersion
	// behaviorVersion is the new content with the old behavior.
	behaviorVersion
	absentVersion
)

// content is a version, for partialVersion with the part to take back.
type content struct {
	version version
	part    challenge.Part
	// round tells one attempt at the old behavior from the next.
	round int
}

func (versions *versions) contentOf(side challenge.Side, path string) content {
	switch side {
	case challenge.Old:
		return content{version: oldVersion}
	case challenge.Absent:
		return content{version: absentVersion}
	case challenge.Behavior:
		if versions.behavior[path] != nil {
			return content{version: behaviorVersion, round: versions.round}
		}
	}
	return content{}
}

// reshape sets the texts of the files that have the old behavior.
func (versions *versions) reshape(files map[string][]byte) {
	versions.behavior = files
	versions.round++
}

// versions holds the old and the new content of one half of the change and puts
// it into the copy.
type versions struct {
	// root is the policy root inside the copy.
	root string
	// moved leads the target of a symbolic link into the copy.
	moved func(target string) string
	// store holds the directories "new" and "old" of one half of the change.
	store string
	paths []string
	// goneManifests are the directories whose manifest the change removed.
	goneManifests []string
	// present is what each file holds now.
	present map[string]content
	// behavior holds the texts of the last attempt at the old behavior, round
	// counts the attempts.
	behavior map[string][]byte
	round    int
	// lastStamp keeps modification times rising by whole seconds, starting after
	// the newest file of the change. Python takes compiled code for current if
	// second and size are equal.
	lastStamp time.Time
}

// prepareVersions takes the new content from the copy and the old content from
// the base.
func prepareVersions(ctx context.Context, root, store, base string, files []changedFile, moved func(string) string) (*versions, error) {
	prepared := &versions{root: root, store: store, moved: moved, paths: pathsOf(files), present: map[string]content{}}
	for _, path := range prepared.paths {
		// Git would replace a link that is not part of this half, and the new
		// state could not come back.
		if link := linkAbove(root, path); link != "" && !slices.Contains(prepared.paths, link) {
			return nil, fmt.Errorf("%w: %s is below the symbolic link %s", errCopyUnavailable, path, link)
		}
	}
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
		if _, err := runGit(ctx, root, strings.Join(inBase, "\x00"), "--literal-pathspecs", "restore", "--source="+base, "--worktree", "--no-recurse-submodules",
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
		if err := prepared.write(file.path, content{}); err != nil {
			return nil, err
		}
	}
	return prepared, nil
}

// copy is a second one for a clone of the same directory.
func (versions *versions) copy() *versions {
	second := *versions
	second.present = maps.Clone(versions.present)
	return &second
}

func (versions *versions) stored(version, path string) string {
	return filepath.Join(versions.store, version, filepath.FromSlash(path))
}

func (versions *versions) inCopy(path string) string {
	return filepath.Join(versions.root, filepath.FromSlash(path))
}

// linkAbove returns the first directory of a path below root that is a symbolic
// link. Such a link can lead out of the copy, so nothing below it is read or
// written.
func linkAbove(root, path string) string {
	for index, letter := range path {
		if letter != '/' {
			continue
		}
		if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(path[:index]))); err != nil {
			return ""
		} else if info.Mode()&fs.ModeSymlink != 0 {
			return path[:index]
		}
	}
	return ""
}

// absent reports whether the copy holds no file at the path itself.
func (versions *versions) absent(path string) bool {
	return linkAbove(versions.root, path) != "" || noFile(versions.inCopy(path))
}

// missing reports whether a stored version has no such file.
func (versions *versions) missing(version, path string) bool {
	return linkAbove(filepath.Join(versions.store, version), path) != "" || noFile(versions.stored(version, path))
}

// keep stores the content the copy holds now.
func (versions *versions) keep(version, path string) error {
	if versions.absent(path) {
		return nil
	}
	source, target := versions.inCopy(path), versions.stored(version, path)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	if link, err := os.Readlink(source); err == nil {
		return os.Symlink(versions.moved(link), target)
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
	if versions.absent(path) {
		return nil
	}
	full := versions.inCopy(path)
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

// put gives every file the content that wanted names. A file that a test run
// changed is written again.
func (versions *versions) put(wanted func(path string) content) error {
	var changed []string
	for _, path := range versions.paths {
		if versions.present[path] != wanted(path) || !versions.intact(path) {
			changed = append(changed, path)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	// A file can take the place of a directory, so all paths go first.
	for _, path := range changed {
		if err := versions.clear(path); err != nil {
			return err
		}
	}
	stamp := time.Now().Truncate(time.Second)
	if !stamp.After(versions.lastStamp) {
		stamp = versions.lastStamp.Add(time.Second)
	}
	versions.lastStamp = stamp
	for _, path := range changed {
		if err := versions.write(path, wanted(path)); err != nil {
			return err
		}
		versions.present[path] = wanted(path)
		if info, err := os.Lstat(versions.inCopy(path)); err == nil && info.Mode().IsRegular() {
			if err := os.Chtimes(versions.inCopy(path), time.Time{}, stamp); err != nil {
				return err
			}
		}
	}
	return nil
}

// name is the stored version behind a content.
func (wanted content) name() string {
	if wanted.version == oldVersion {
		return "old"
	}
	return "new"
}

// blocked reports whether a removed file cannot come back alone, because a new
// file stands where its directory was, or a new directory where it was.
func (versions *versions) blocked(part challenge.Part) bool {
	if part.Kind != challenge.PartFile || versions.missing("old", part.Path) {
		return false
	}
	return slices.ContainsFunc(versions.paths, func(path string) bool {
		return (strings.HasPrefix(path, part.Path+"/") || strings.HasPrefix(part.Path, path+"/")) && !versions.missing("new", path)
	})
}

// intact reports whether the copy still holds what was put there. Only whole
// versions are compared; the others live for a few runs.
func (versions *versions) intact(path string) bool {
	present := versions.present[path]
	if present.version != newVersion && present.version != oldVersion {
		return true
	}
	source, target := versions.stored(present.name(), path), versions.inCopy(path)
	if missing, absent := versions.missing(present.name(), path), versions.absent(path); missing || absent {
		return missing == absent
	}
	before, beforeErr := os.Lstat(source)
	after, afterErr := os.Lstat(target)
	if beforeErr != nil || afterErr != nil || before.Mode() != after.Mode() || before.Size() != after.Size() {
		return false
	}
	if !before.Mode().IsRegular() {
		first, firstErr := os.Readlink(source)
		second, secondErr := os.Readlink(target)
		return firstErr == nil && secondErr == nil && first == second
	}
	first, firstErr := boundedio.ReadRegularFile(source, maxGitOutput)
	second, secondErr := boundedio.ReadRegularFile(target, maxGitOutput)
	return firstErr == nil && secondErr == nil && bytes.Equal(first, second)
}

func (versions *versions) write(path string, wanted content) error {
	if wanted.version == partialVersion && wanted.part.Kind == challenge.PartFile {
		wanted = content{version: oldVersion}
	}
	if wanted.version == absentVersion {
		return nil
	}
	mode := wanted.name()
	if wanted.version == behaviorVersion && versions.missing(mode, path) {
		// The old behavior brings declarations of a removed file back.
		mode = "old"
	}
	if versions.missing(mode, path) {
		return nil
	}
	source := versions.stored(mode, path)
	if link := linkAbove(versions.root, path); link != "" {
		return fmt.Errorf("%w: a test replaced %s by a symbolic link", errCopyUnavailable, link)
	}
	target := versions.inCopy(path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := copyOne(source, target); err != nil || wanted.version == newVersion || wanted.version == oldVersion {
		return err
	}
	body := []byte(unreadable)
	info, err := os.Lstat(target)
	if err != nil {
		return err
	}
	if wanted.version == behaviorVersion {
		body = versions.behavior[path]
	} else if wanted.version == partialVersion {
		if body, err = versions.without(wanted.part); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.Join(os.Remove(target), os.Symlink(string(body), target))
		}
	} else if !info.Mode().IsRegular() {
		if err := os.Remove(target); err != nil {
			return err
		}
	}
	if err := os.Chmod(target, info.Mode().Perm()|0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(target, body, 0o600); err != nil {
		return err
	}
	return os.Chmod(target, info.Mode().Perm()|0o600)
}
