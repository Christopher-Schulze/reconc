package challengerun

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/filelock"
	"reconc.dev/reconc/internal/privatefs"
	"reconc.dev/reconc/internal/retention"
)

const (
	// maxPlainCopy bounds what is copied where the file system shares nothing.
	maxPlainCopy = 500 << 20
	// keepFree is the disk space a plain copy leaves untouched.
	keepFree = 2 << 30
	lockWait = 10 * time.Minute
)

// errCopyUnavailable marks every reason for which no private copy exists.
var errCopyUnavailable = errors.New("no private copy")

// privateCopy is one checkout copied to a stable path below the state root.
type privateCopy struct {
	// home holds everything the challenge creates.
	home string
	// checkout is the copied Git checkout.
	checkout string
	release  func() error
}

// openCopy waits for the lock of the repository's copy and clears leftovers.
func openCopy(ctx context.Context, repoRoot string) (*privateCopy, error) {
	home, lockPath := retention.ChallengeCopy(retention.ResolveStateRoot(), repoRoot)
	if err := privatefs.RepairDirectory(filepath.Dir(home)); err != nil {
		return nil, fmt.Errorf("%w: %w", errCopyUnavailable, err)
	}
	lock, err := privatefs.OpenLock(lockPath)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errCopyUnavailable, err)
	}
	unlock, err := filelock.LockContext(ctx, lock, lockWait)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("%w: another challenge of this repository is running: %w", errCopyUnavailable, err), lock.Close())
	}
	private := &privateCopy{home: home, checkout: filepath.Join(home, "tree"), release: func() error { return errors.Join(unlock(), lock.Close()) }}
	if err := retention.RemoveTree(home); err != nil {
		return nil, errors.Join(fmt.Errorf("%w: remove leftovers: %w", errCopyUnavailable, err), private.release())
	}
	if err := privatefs.EnsureDirectory(home); err != nil {
		return nil, errors.Join(fmt.Errorf("%w: %w", errCopyUnavailable, err), private.release())
	}
	return private, nil
}

func (private *privateCopy) close() error {
	return errors.Join(retention.RemoveTree(private.home), private.release())
}

// fill copies the checkout and gives the copy a Git directory of its own.
func (private *privateCopy) fill(ctx context.Context, checkout string) error {
	if inside(checkout, private.home) {
		return fmt.Errorf("%w: the Reconc state directory is inside the repository", errCopyUnavailable)
	}
	if err := retention.RemoveTree(private.checkout); err != nil {
		return fmt.Errorf("%w: %w", errCopyUnavailable, err)
	}
	if err := cloneDirectory(checkout, private.checkout); err != nil {
		if removeErr := retention.RemoveTree(private.checkout); removeErr != nil {
			return fmt.Errorf("%w: %w", errCopyUnavailable, removeErr)
		}
		copier := treeCopier{ctx: ctx, target: private.checkout}
		if err := copier.copyTree(checkout); err != nil {
			return fmt.Errorf("%w: %w", errCopyUnavailable, err)
		}
	}
	if err := separateGit(ctx, checkout, private.checkout); err != nil {
		return fmt.Errorf("%w: %w", errCopyUnavailable, err)
	}
	return nil
}

// moveLinks points links with an absolute target inside the checkout into the
// copy. Tests would read the original through them.
func (private *privateCopy) moveLinks(ctx context.Context, checkout string, changed []string) error {
	output, err := git(ctx, private.checkout, "ls-files", "-s", "-z")
	if err != nil {
		return err
	}
	links := changed
	for _, entry := range strings.Split(output, "\x00") {
		if mode, path, found := strings.Cut(entry, "\t"); found && strings.HasPrefix(mode, "120000 ") {
			links = append(links, path)
		}
	}
	root, err := os.OpenRoot(private.checkout)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, path := range links {
		target, err := root.Readlink(filepath.FromSlash(path))
		if err != nil {
			// The index names a link that is gone or something else by now.
			continue
		}
		if moved := movedPath(checkout, private.checkout, target); moved != target {
			if err := errors.Join(root.Remove(filepath.FromSlash(path)), root.Symlink(moved, filepath.FromSlash(path))); err != nil {
				return err
			}
		}
	}
	return nil
}

// movedPath leads an absolute path inside the original into the copy, also when
// the path names the original through a link or in another letter case.
func movedPath(original, target, written string) string {
	if !filepath.IsAbs(written) {
		return written
	}
	path := filepath.Clean(written)
	if relative, err := filepath.Rel(original, path); err == nil && inside(original, path) {
		return filepath.Join(target, relative)
	}
	root, err := os.Stat(original)
	if err != nil {
		return written
	}
	ancestors := []string{path}
	for parent := filepath.Dir(path); parent != ancestors[len(ancestors)-1]; parent = filepath.Dir(parent) {
		ancestors = append(ancestors, parent)
	}
	// The highest directory that leads into the original decides, so links
	// inside of the original stay links of the copy.
	for index := len(ancestors) - 1; index >= 0; index-- {
		ancestor := ancestors[index]
		info, err := os.Stat(ancestor)
		if err != nil {
			return written
		}
		below := strings.TrimPrefix(path, ancestor)
		if os.SameFile(root, info) {
			return filepath.Join(target, below)
		}
		if real, err := filepath.EvalSymlinks(ancestor); err == nil && inside(original, real) {
			if relative, err := filepath.Rel(original, real); err == nil {
				return filepath.Join(target, relative, below)
			}
		}
	}
	return written
}

// movedText does the same for every path in a command. A longer name that only
// starts like the original is another path.
func movedText(original, target, text string) string {
	name := func(letter byte) bool {
		return letter == '_' || letter == '-' || letter == '.' || letter >= '0' && letter <= '9' ||
			letter >= 'a' && letter <= 'z' || letter >= 'A' && letter <= 'Z' || letter >= 0x80
	}
	var moved strings.Builder
	for index := 0; index < len(text); {
		starts := index == 0 || !name(text[index-1])
		if rest, found := strings.CutPrefix(text[index:], original); starts && found && (rest == "" || !name(rest[0])) {
			moved.WriteString(target)
			index += len(original)
			continue
		}
		end := index + 1
		if starts && text[index] == '/' && !strings.HasPrefix(text[index:], "//") {
			for end < len(text) && (name(text[end]) || text[end] == '/') {
				end++
			}
			if spelled := text[index:end]; movedPath(original, target, spelled) != spelled {
				moved.WriteString(movedPath(original, target, spelled))
				index = end
				continue
			}
		}
		moved.WriteString(text[index:end])
		index = end
	}
	return moved.String()
}

// sameFile compares two files without any filter Git would apply.
func sameFile(first, second string) bool {
	before, beforeErr := os.Lstat(first)
	after, afterErr := os.Lstat(second)
	if beforeErr != nil || afterErr != nil {
		return errors.Is(beforeErr, fs.ErrNotExist) && errors.Is(afterErr, fs.ErrNotExist)
	}
	if before.IsDir() && after.IsDir() {
		// The files below it are listed by their own paths.
		return true
	}
	if before.Mode() != after.Mode() || !before.Mode().IsRegular() || before.Size() != after.Size() {
		return false
	}
	digest := func(path string) ([]byte, error) {
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		hash := sha256.New()
		_, err = io.Copy(hash, file)
		return hash.Sum(nil), errors.Join(err, file.Close())
	}
	one, oneErr := digest(first)
	other, otherErr := digest(second)
	return oneErr == nil && otherErr == nil && bytes.Equal(one, other)
}

func inside(directory, path string) bool {
	relative, err := filepath.Rel(directory, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// treeCopier copies file by file and shares the blocks where it can.
type treeCopier struct {
	ctx    context.Context
	target string
	plain  int64
	times  []directoryTime
}

type directoryTime struct {
	path string
	info fs.FileInfo
}

func (copier *treeCopier) copyTree(source string) error {
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := copier.ctx.Err(); err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		return copier.copyEntry(path, filepath.Join(copier.target, relative), entry)
	})
	if err != nil {
		return err
	}
	// Children come after their parents, so the times are set from the end.
	for index := len(copier.times) - 1; index >= 0; index-- {
		directory := copier.times[index]
		if err := errors.Join(os.Chmod(directory.path, directory.info.Mode().Perm()), os.Chtimes(directory.path, time.Time{}, directory.info.ModTime())); err != nil {
			return err
		}
	}
	return nil
}

func (copier *treeCopier) copyEntry(source, target string, entry fs.DirEntry) error {
	info, err := entry.Info()
	if err != nil {
		return err
	}
	switch {
	case info.IsDir():
		copier.times = append(copier.times, directoryTime{path: target, info: info})
		return os.Mkdir(target, 0o700)
	case info.Mode()&fs.ModeSymlink != 0:
		link, err := os.Readlink(source)
		if err != nil {
			return err
		}
		return os.Symlink(link, target)
	case !info.Mode().IsRegular():
		// Sockets and pipes belong to running processes, not to the content.
		return nil
	}
	return copier.copyFile(source, target, info)
}

func (copier *treeCopier) copyFile(source, target string, info fs.FileInfo) error {
	if err := cloneFile(source, target); err != nil {
		copier.plain += info.Size()
		if copier.plain > maxPlainCopy {
			return fmt.Errorf("the repository is larger than %d MB and this file system cannot share blocks", maxPlainCopy>>20)
		}
		free, err := freeSpace(filepath.Dir(target))
		if err != nil {
			return err
		}
		if free < keepFree+uint64(info.Size()) {
			return errors.New("less than 2 GB of disk space would stay free")
		}
		if err := copyContent(source, target); err != nil {
			return err
		}
	}
	return errors.Join(os.Chmod(target, info.Mode().Perm()), os.Chtimes(target, time.Time{}, info.ModTime()))
}

func copyContent(source, target string) (resultErr error) {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, input.Close()) }()
	output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(output, input)
	return errors.Join(err, output.Close())
}

// gitSettings are the settings of the original that change how content is read.
// core.worktree is never one of them: it would lead back to the original.
var gitSettings = []string{
	"core.autocrlf", "core.eol", "core.filemode", "core.symlinks", "core.ignorecase", "core.precomposeunicode", "core.safecrlf", "extensions.objectformat",
}

// separateGit makes sure no Git command in the copy can reach the index, refs
// or settings of the original.
func separateGit(ctx context.Context, original, target string) error {
	dotGit := filepath.Join(target, ".git")
	info, err := os.Lstat(dotGit)
	if err != nil {
		return err
	}
	if info.IsDir() {
		if err := detachGitDirectory(ctx, filepath.Join(original, ".git"), dotGit); err != nil {
			return err
		}
	} else if err := ownGitDirectory(ctx, original, target); err != nil {
		return err
	}
	return separateSubmodules(ctx, original, target)
}

// detachGitDirectory corrects the two settings of a copied Git directory that
// can point outside of it.
func detachGitDirectory(ctx context.Context, original, copied string) error {
	if _, err := os.Lstat(filepath.Join(copied, "commondir")); err == nil {
		return errors.New("the Git directory belongs to another one")
	}
	config := filepath.Join(copied, "config")
	body, err := boundedio.ReadRegularFile(config, maxSourceFile)
	if err == nil && !bytes.Contains(bytes.ToLower(body), []byte("worktree")) {
		// Nearly always. That saves a start of Git for every copy.
		return absoluteAlternates(filepath.Join(original, "objects"), filepath.Join(copied, "objects", "info", "alternates"))
	}
	if _, err := git(ctx, copied, "config", "--file", config, "--get", "core.worktree"); err == nil {
		if _, err := git(ctx, copied, "config", "--file", config, "--unset-all", "core.worktree"); err != nil {
			return err
		}
	}
	return absoluteAlternates(filepath.Join(original, "objects"), filepath.Join(copied, "objects", "info", "alternates"))
}

func absoluteAlternates(objects, alternates string) error {
	body, err := boundedio.ReadRegularFile(alternates, 1<<20)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	for index, line := range lines {
		if line != "" && !filepath.IsAbs(line) {
			lines[index] = filepath.Join(objects, line)
		}
	}
	return os.WriteFile(alternates, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

// ownGitDirectory replaces the pointer of a linked worktree or submodule by a
// Git directory that only reads the objects of the original.
func ownGitDirectory(ctx context.Context, original, target string) error {
	output, err := git(ctx, original, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--git-path", "objects")
	if err != nil {
		return err
	}
	paths := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	if len(paths) != 3 {
		return errors.New("the Git directory of the worktree is unreadable")
	}
	private, common, objects := paths[0], paths[1], paths[2]
	dotGit := filepath.Join(target, ".git")
	if err := os.Remove(dotGit); err != nil {
		return err
	}
	for _, directory := range []string{"objects/info", "refs/heads", "info"} {
		if err := os.MkdirAll(filepath.Join(dotGit, filepath.FromSlash(directory)), 0o700); err != nil {
			return err
		}
	}
	head := resolveCommit(ctx, original, "HEAD")
	if head == "" {
		head = "ref: refs/heads/challenge"
	}
	if err := errors.Join(
		os.WriteFile(filepath.Join(dotGit, "HEAD"), []byte(head+"\n"), 0o600),
		os.WriteFile(filepath.Join(dotGit, "objects", "info", "alternates"), []byte(objects+"\n"), 0o600),
		os.WriteFile(filepath.Join(dotGit, "config"), []byte("[core]\n\trepositoryformatversion = 1\n\tbare = false\n"), 0o600),
	); err != nil {
		return err
	}
	for _, file := range [][2]string{{private, "index"}, {common, "info/exclude"}, {common, "shallow"}} {
		source := filepath.Join(file[0], filepath.FromSlash(file[1]))
		if _, err := os.Lstat(source); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := copyContent(source, filepath.Join(dotGit, filepath.FromSlash(file[1]))); err != nil {
			return err
		}
	}
	shared, err := filepath.Glob(filepath.Join(private, "sharedindex.*"))
	if err != nil {
		return err
	}
	for _, source := range shared {
		if err := copyContent(source, filepath.Join(dotGit, filepath.Base(source))); err != nil {
			return err
		}
	}
	for _, name := range gitSettings {
		value, err := git(ctx, original, "config", "--get", name)
		if err != nil {
			continue
		}
		if _, err := git(ctx, target, "config", "--file", filepath.Join(dotGit, "config"), name, strings.TrimSpace(value)); err != nil {
			return err
		}
	}
	return nil
}

// separateSubmodules moves absolute Git pointers of submodules into the copy.
func separateSubmodules(ctx context.Context, original, target string) error {
	modules := filepath.Join(target, ".gitmodules")
	if _, err := os.Lstat(modules); err != nil {
		return nil
	}
	output, err := git(ctx, target, "config", "--file", modules, "-z", "--get-regexp", `^submodule\..*\.path$`)
	if err != nil {
		return nil
	}
	for _, record := range strings.Split(output, "\x00") {
		_, path, found := strings.Cut(record, "\n")
		if !found || !filepath.IsLocal(filepath.FromSlash(path)) {
			continue
		}
		directory := filepath.Join(target, filepath.FromSlash(path))
		pointer := filepath.Join(directory, ".git")
		info, err := os.Lstat(pointer)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		body, err := boundedio.ReadRegularFile(pointer, 4096)
		if err != nil {
			return err
		}
		gitDir := strings.TrimSpace(strings.TrimPrefix(string(body), "gitdir:"))
		if filepath.IsAbs(gitDir) && inside(original, gitDir) {
			relative, err := filepath.Rel(original, gitDir)
			if err != nil {
				return err
			}
			gitDir = filepath.Join(target, relative)
			if err := os.WriteFile(pointer, []byte("gitdir: "+gitDir+"\n"), 0o600); err != nil {
				return err
			}
		} else if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(directory, gitDir)
		}
		if !inside(target, gitDir) {
			return fmt.Errorf("submodule %s keeps its Git directory elsewhere", path)
		}
	}
	return nil
}
