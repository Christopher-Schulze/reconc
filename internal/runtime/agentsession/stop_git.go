package agentsession

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/runtime"
)

const gitCommandTimeout = 30 * time.Second

// gitCommandOutput returns the output of one Git command. Status paths are
// relative to repoRoot.
func gitCommandOutput(repoRoot string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), boundedWait(gitCommandTimeout))
	defer cancel()
	output, err := gitOutput(ctx, repoRoot, args...)
	if err == nil && gitSubcommand(args) == "status" {
		return policyRootGitStatus(repoRoot, output)
	}
	return output, err
}

// gitSubcommand skips the settings in front of a Git command.
func gitSubcommand(args []string) string {
	for len(args) > 2 && args[0] == "-c" {
		args = args[2:]
	}
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

func gitOutput(ctx context.Context, repoRoot string, args ...string) (string, error) {
	stdout, err := boundedexec.NewBuffer(maxStopGitOutputBytes)
	if err != nil {
		return "", err
	}
	err = runGit(ctx, repoRoot, stdout, args...)
	if stdout.Truncated() {
		err = errors.Join(err, fmt.Errorf("%w: maximum %d bytes per stream", boundedexec.ErrOutputLimit, maxStopGitOutputBytes))
	}
	return stdout.String(), err
}

// runGit streams Git's stdout only. Porcelain parsers must never see
// diagnostics: a warning such as an unreadable directory would otherwise merge
// into the first record, hiding a real dirty path behind a phantom one. A
// successful command that still wrote diagnostics reports them as an error,
// so callers treat the observation as unverified instead of complete.
func runGit(ctx context.Context, repoRoot string, stdout io.Writer, args ...string) error {
	stderr, err := boundedexec.NewBuffer(maxStopGitOutputBytes)
	if err != nil {
		return err
	}
	cmd := gitexec.CommandContext(ctx, repoRoot, nil, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("git %s timed out", strings.Join(args, " "))
	}
	diagnostic := gitDiagnostic(stderr.String())
	switch {
	case err != nil && diagnostic != "":
		return fmt.Errorf("%w: %s", err, diagnostic)
	case err == nil && diagnostic != "":
		return fmt.Errorf("git %s reported diagnostics: %s", gitSubcommand(args), diagnostic)
	}
	return err
}

// gitDiagnostic returns what Git wrote on stderr without the lines that say
// nothing about its answer: advice, and settings of the user that Git calls
// deprecated.
func gitDiagnostic(stderr string) string {
	lines := slices.DeleteFunc(strings.Split(stderr, "\n"), func(line string) bool {
		return strings.TrimSpace(line) == "" || strings.HasPrefix(line, "hint: ") ||
			strings.HasPrefix(line, "warning: ") && strings.Contains(line, " is deprecated")
	})
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// gitHeadFingerprint reads Git's HEAD and referenced object directly. Stop
// already pays for one bounded status process; spawning a second Git process
// just to resolve HEAD added measurable hook latency. Worktree gitdirs and
// packed refs are supported, and any unreadable state is encoded fail-closed
// into the fingerprint instead of being ignored.
func gitHeadFingerprint(repoRoot string) string {
	gitDir, err := resolveGitDir(repoRoot)
	if err != nil {
		return "error:" + err.Error()
	}
	headBody, err := readBoundedFile(filepath.Join(gitDir, "HEAD"), maxGitControlFileBytes)
	if err != nil {
		return "error:" + err.Error()
	}
	head := strings.TrimSpace(string(headBody))
	if !strings.HasPrefix(head, "ref: ") {
		return "detached:" + head
	}
	ref := strings.TrimSpace(strings.TrimPrefix(head, "ref: "))
	cleanRef, err := cleanGitRefPath(ref)
	if err != nil {
		return "error:" + err.Error()
	}
	objectID, found, err := gitRefObjectID(gitDir, cleanRef, ref)
	if err != nil {
		return "error:" + err.Error()
	}
	if found {
		return ref + "\n" + objectID
	}
	// Alternate ref backends such as reftable do not expose loose or packed
	// refs. Pay for rev-parse only on that exceptional path.
	if head, commandErr := gitCommandOutput(repoRoot, "rev-parse", "HEAD"); commandErr == nil {
		return ref + "\n" + strings.TrimSpace(head)
	}
	return ref + "\nmissing"
}

func cleanGitRefPath(ref string) (string, error) {
	// Rooting and escape are decided before cleaning and without asking the
	// running platform: `filepath.IsAbs` calls a POSIX root relative on Windows,
	// which would resolve `/etc/passwd` against the git directory there and
	// refuse it everywhere else.
	if pathidentity.Rooted(ref) || pathidentity.EscapesLexically(ref) {
		return "", fmt.Errorf("unsafe HEAD ref")
	}
	cleanRef := filepath.Clean(filepath.FromSlash(ref))
	if cleanRef == "." || pathidentity.Rooted(cleanRef) || pathidentity.EscapesLexically(cleanRef) {
		return "", fmt.Errorf("unsafe HEAD ref")
	}
	return cleanRef, nil
}

func gitRefObjectID(gitDir, cleanRef, ref string) (string, bool, error) {
	commonDir, err := gitCommonDir(gitDir)
	if err != nil {
		return "", false, err
	}
	roots := sortedUnique([]string{gitDir, commonDir})
	if objectID, found, err := readLooseGitRef(roots, cleanRef); found || err != nil {
		return objectID, found, err
	}
	return readPackedGitRef(roots, ref)
}

func readLooseGitRef(roots []string, cleanRef string) (string, bool, error) {
	for _, root := range roots {
		body, err := readBoundedFile(filepath.Join(root, cleanRef), maxGitControlFileBytes)
		if err == nil {
			return strings.TrimSpace(string(body)), true, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", false, err
		}
	}
	return "", false, nil
}

func readPackedGitRef(roots []string, ref string) (string, bool, error) {
	refBytes := []byte(ref)
	for _, root := range roots {
		body, err := readBoundedFile(filepath.Join(root, "packed-refs"), maxPackedRefsBytes)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", false, err
		}
		for len(body) > 0 {
			line := body
			if newline := bytes.IndexByte(body, '\n'); newline >= 0 {
				line, body = body[:newline], body[newline+1:]
			} else {
				body = nil
			}
			objectID, candidate, ok := packedRefFields(line)
			if ok && bytes.Equal(candidate, refBytes) {
				return string(objectID), true, nil
			}
		}
	}
	return "", false, nil
}

func packedRefFields(line []byte) (objectID, ref []byte, ok bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] == '#' || line[0] == '^' {
		return nil, nil, false
	}
	separator := bytes.IndexAny(line, " \t")
	if separator <= 0 {
		return nil, nil, false
	}
	objectID = line[:separator]
	ref = bytes.TrimSpace(line[separator:])
	if len(ref) == 0 || bytes.ContainsAny(ref, " \t") {
		return nil, nil, false
	}
	return objectID, ref, true
}

func resolveGitDir(repoRoot string) (string, error) {
	checkout, _, err := enclosingCheckout(repoRoot)
	if err != nil || checkout == "" {
		return "", fmt.Errorf("locate Git checkout: %w", errors.Join(err, errors.New("no enclosing .git entry")))
	}
	dotGit := filepath.Join(checkout, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return "", fmt.Errorf("stat .git: %w", err)
	}
	if info.IsDir() {
		return dotGit, nil
	}
	body, err := readBoundedFile(dotGit, maxGitControlFileBytes)
	if err != nil {
		return "", fmt.Errorf("read .git: %w", err)
	}
	value := strings.TrimSpace(string(body))
	if !strings.HasPrefix(value, "gitdir:") {
		return "", fmt.Errorf("invalid .git file")
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(value, "gitdir:"))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(checkout, gitDir)
	}
	return filepath.Clean(gitDir), nil
}

func gitCommonDir(gitDir string) (string, error) {
	body, err := readBoundedFile(filepath.Join(gitDir, "commondir"), maxGitControlFileBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return gitDir, nil
		}
		return "", fmt.Errorf("read git commondir: %w", err)
	}
	commonDir := strings.TrimSpace(string(body))
	if commonDir == "" {
		return "", fmt.Errorf("git commondir is empty")
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(gitDir, commonDir)
	}
	return filepath.Clean(commonDir), nil
}

func gitDirtyFiles(repoRoot string, status string) []gitDirtyFile {
	return gitDirtyFilesWithScan(repoRoot, status, nil)
}

func gitDirtyFilesWithScan(repoRoot string, status string, scanCache *stopPolicyScanCache) []gitDirtyFile {
	paths := dirtyPathsFromStatus(status)
	indexEntries := gitIndexEntriesWithScan(repoRoot, indexedDirtyPaths(paths, status), scanCache)
	files := make([]gitDirtyFile, 0, len(paths))
	for _, path := range paths {
		indexEntry := indexEntries[path]
		files = append(files, gitDirtyFile{
			Path:         path,
			WorktreeHash: worktreePathHashWithScan(repoRoot, path, indexEntry, scanCache),
			IndexEntry:   indexEntry,
			Executable:   executableFile(filepath.Join(repoRoot, filepath.FromSlash(path))),
		})
	}
	return files
}

// unboundContent says which changed path has no exact identity and what to do
// about it, or "" when every one has.
func unboundContent(files []gitDirtyFile) string {
	for _, file := range files {
		if completionDirtyFilesTrusted([]gitDirtyFile{file}) {
			continue
		}
		cause := "its content cannot be read"
		if strings.Contains(file.WorktreeHash, "oversized:") {
			cause = fmt.Sprintf("it is larger than %d MB", stopPolicyContentHashBound>>20)
		}
		return fmt.Sprintf("%s is changed and cannot be bound to a result: %s. Add it to .gitignore, commit it, or move it out of the repository.", file.Path, cause)
	}
	return ""
}

func completionDirtyFilesTrusted(files []gitDirtyFile) bool {
	for _, file := range files {
		if strings.HasPrefix(file.IndexEntry, "error:") {
			return false
		}
		hash := file.WorktreeHash
		switch {
		case hash == "missing":
			continue
		case strings.HasPrefix(hash, "dir:"):
			hash = strings.TrimPrefix(hash, "dir:")
		case strings.HasPrefix(hash, "symlink:"):
			hash = strings.TrimPrefix(hash, "symlink:")
		case strings.HasPrefix(hash, "submodule:"):
			hash = strings.TrimPrefix(hash, "submodule:")
		}
		decoded, err := hex.DecodeString(hash)
		if err != nil || len(decoded) != sha256.Size {
			return false
		}
	}
	return true
}

// dirtyPathsFromStatus parses `git status --porcelain=v1 -z` records.
// Each record is "XY <path>"; rename/copy records are followed by the
// origin path as a separate NUL field WITHOUT an XY prefix, and that
// origin is dirty too. Path bytes are verbatim (-z never quotes), so
// nothing is trimmed: leading/trailing spaces are part of the name.
func dirtyPathsFromStatus(status string) []string {
	records := strings.Split(status, "\x00")
	seen := map[string]struct{}{}
	paths := make([]string, 0, len(records))
	add := func(path string) {
		path = filepath.ToSlash(path)
		if path == "" || path == ".." || strings.HasPrefix(path, "../") || stopPolicyRuntimeStateRecord(path) {
			return
		}
		if _, ok := seen[path]; ok {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	for i := 0; i < len(records); i++ {
		record := records[i]
		if record == "" {
			continue
		}
		if len(record) >= 4 && record[2] == ' ' {
			add(record[3:])
			if isRenameOrCopyStatus(record[0], record[1]) && i+1 < len(records) {
				i++
				add(records[i])
			}
			continue
		}
		// Defensive fallback for a record that does not match the
		// XY-prefix shape; keep its bytes verbatim.
		add(record)
	}
	sort.Strings(paths)
	return paths
}

// StagedPaths splits the paths of a porcelain status into those whose index
// entry differs from HEAD and those with a change that is not staged.
func StagedPaths(status string) (staged, unstaged []string) {
	letters := "  "
	for origin, path := range statusRecords(status) {
		if !origin {
			if len(path) < 4 || path[2] != ' ' {
				continue
			}
			letters, path = path[:2], path[3:]
		}
		path = filepath.ToSlash(path)
		if path == ".." || strings.HasPrefix(path, "../") || stopPolicyRuntimeStateRecord(path) {
			continue
		}
		if letters[0] != ' ' && letters[0] != '?' {
			staged = append(staged, path)
		}
		if letters[1] != ' ' {
			unstaged = append(unstaged, path)
		}
	}
	slices.Sort(staged)
	slices.Sort(unstaged)
	return slices.Compact(staged), slices.Compact(unstaged)
}

// StagedOutsideCommit lists what is staged while a commit of named paths runs. Git gives
// that commit an index of its own, which holds none of it.
func StagedOutsideCommit(root string) ([]string, error) {
	index, found := gitexec.IndexFile(root)
	if !found || !strings.HasPrefix(filepath.Base(index), "next-index-") {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), boundedWait(gitCommandTimeout))
	defer cancel()
	command := gitexec.CommandContext(ctx, root, nil, "diff", "--cached", "--name-only", "--no-renames", "--relative", "-z")
	command.Env = append(command.Env, "GIT_INDEX_FILE="+filepath.Join(filepath.Dir(index), "index"))
	output, err := boundedexec.Output(command, maxStopGitOutputBytes)
	if err != nil {
		return nil, fmt.Errorf("list what is staged beside this commit: %w", err)
	}
	return strings.FieldsFunc(string(output), func(char rune) bool { return char == 0 }), nil
}

// NamedOnlyPaths lists the files that Git knows only by name, after `git add -N`.
func NamedOnlyPaths(status string) []string {
	var named []string
	for origin, record := range statusRecords(status) {
		if path, found := strings.CutPrefix(record, " A "); found && !origin {
			named = append(named, filepath.ToSlash(path))
		}
	}
	return named
}

// indexedDirtyPaths drops the paths status reports as untracked: Git's index
// has no entry for them, so listing them would only cost a Git process.
func indexedDirtyPaths(paths []string, status string) []string {
	untracked := untrackedStatusPaths(status)
	if len(untracked) == 0 {
		return paths
	}
	indexed := make([]string, 0, len(paths))
	for _, path := range paths {
		if _, ok := untracked[path]; !ok {
			indexed = append(indexed, path)
		}
	}
	return indexed
}

// indexedDirtyPaths lists the changed paths that Git's index can name.
func (snapshot stopPolicyGitSnapshot) indexedDirtyPaths() []string {
	if !snapshot.StatusOK {
		return nil
	}
	return indexedDirtyPaths(dirtyPathsFromStatus(snapshot.Status), snapshot.Status)
}

func untrackedStatusPaths(status string) map[string]struct{} {
	untracked := map[string]struct{}{}
	for origin, record := range statusRecords(status) {
		if path, found := strings.CutPrefix(record, "?? "); found && !origin && path != "" {
			untracked[filepath.ToSlash(path)] = struct{}{}
		}
	}
	return untracked
}

// statusRecords yields the fields of a porcelain -z status and whether a field
// is the origin of the rename or copy before it, which has no status letters.
func statusRecords(status string) iter.Seq2[bool, string] {
	return func(yield func(bool, string) bool) {
		origin := false
		for record := range strings.SplitSeq(status, "\x00") {
			if record == "" {
				continue
			}
			if !yield(origin, record) {
				return
			}
			origin = !origin && len(record) >= 4 && record[2] == ' ' && isRenameOrCopyStatus(record[0], record[1])
		}
	}
}

func nulRecords(output string) []string {
	return strings.FieldsFunc(output, func(letter rune) bool { return letter == 0 })
}

func isRenameOrCopyStatus(x, y byte) bool {
	return x == 'R' || x == 'C' || y == 'R' || y == 'C'
}

// listGitIndex reads the index once. It returns the identity of the complete
// listing and the entries of the given paths and of what lies below them.
func listGitIndex(repoRoot string, paths []string) (string, map[string]string, error) {
	entries, selection := selectIndexEntries(paths)
	identity := sha256.New()
	if err := streamGitIndex(repoRoot, io.MultiWriter(identity, selection)); err != nil {
		return "", nil, err
	}
	return hex.EncodeToString(identity.Sum(nil)), entries, nil
}

func streamGitIndex(repoRoot string, output io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), boundedWait(gitCommandTimeout))
	defer cancel()
	return runGit(ctx, repoRoot, output, "ls-files", "-s", "-z")
}

// selectIndexEntries returns a writer for an index listing and the map it
// fills with the entries of the given paths and of what lies below them.
func selectIndexEntries(paths []string) (map[string]string, io.Writer) {
	entries := make(map[string]string, len(paths))
	if len(paths) == 0 {
		return entries, io.Discard
	}
	wanted := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		wanted[strings.TrimSuffix(filepath.ToSlash(path), "/")] = struct{}{}
	}
	return entries, &recordWriter{each: func(record []byte) {
		tab := bytes.IndexByte(record, '\t')
		if tab < 0 || tab == len(record)-1 {
			return
		}
		for name := record[tab+1:]; ; {
			if _, found := wanted[string(name)]; found {
				entries[string(record[tab+1:])] = string(record[:tab])
				return
			}
			cut := bytes.LastIndexByte(name, '/')
			if cut < 0 {
				return
			}
			name = name[:cut]
		}
	}}
}

// maxGitIndexBytes bounds the index whose listing an attempt reuses.
const maxGitIndexBytes = 1 << 30

// maxEarlyIndexBytes bounds the index that is listed before the changed files
// are known, because its whole listing stays in memory.
const maxEarlyIndexBytes = 1 << 20

// stopIndexListing is one index listing of a Stop attempt together with the
// index snapshot Git listed. A listing depends only on that index, so the
// attempt reuses it while the index keeps the snapshot.
type stopIndexListing struct {
	index    gitIndexSnapshot
	paths    string
	entries  map[string]string
	identity string
	// all is the whole listing of a small index. It answers for any paths.
	all []byte
}

// entriesOf returns the entries of the paths, or false when the listing was
// made for others.
func (listing *stopIndexListing) entriesOf(paths []string) (map[string]string, bool) {
	key := strings.Join(paths, "\x00")
	if listing.entries != nil && listing.paths == key {
		return listing.entries, true
	}
	if listing.all == nil {
		return nil, false
	}
	entries, selection := selectIndexEntries(paths)
	_, _ = selection.Write(listing.all)
	listing.paths, listing.entries = key, entries
	return entries, true
}

// listIndexEarly lists a small index while Git still looks for changed files.
// The listing passes the same checks as a later one before it is used.
func (c *stopPolicyScanCache) listIndexEarly(repoRoot string) {
	if c == nil || c.indexListing != nil || c.earlyListing != nil {
		return
	}
	path, ok := gitexec.IndexFile(repoRoot)
	if !ok {
		return
	}
	if info, err := os.Lstat(path); err != nil || info.Size() > maxEarlyIndexBytes {
		return
	}
	early := make(chan *stopIndexListing, 1)
	c.earlyListing = early
	go func() {
		defer close(early)
		before, readable := snapshotGitIndex(repoRoot)
		var all bytes.Buffer
		if !readable || streamGitIndex(repoRoot, &all) != nil {
			return
		}
		if after, ok := snapshotGitIndex(repoRoot); ok && after == before {
			early <- &stopIndexListing{index: before, identity: hashBytes(all.Bytes()), all: all.Bytes()}
		}
	}()
}

// gitIndexSnapshot names the index bytes together with the file generation
// they were read under. Git replaces the index by rename, which gives it a new
// inode, and any in-place write changes its change time, so two equal
// snapshots prove the index stayed the same file between them.
type gitIndexSnapshot struct {
	generation string
	digest     [sha256.Size]byte
}

// listGitIndexWithScan lists the index once per attempt for the same index.
// The index is snapshotted before and after a listing, and only a listing both
// snapshots agree on is kept, so a kept listing is never bound to an index Git
// may not have read, even when another index was swapped in and the old bytes
// restored during the listing.
func listGitIndexWithScan(repoRoot string, paths []string, scanCache *stopPolicyScanCache) (string, map[string]string, error) {
	if scanCache == nil {
		return listGitIndex(repoRoot, paths)
	}
	if scanCache.earlyListing != nil {
		scanCache.indexListing, scanCache.earlyListing = <-scanCache.earlyListing, nil
	}
	before, readable := snapshotGitIndex(repoRoot)
	if listing := scanCache.indexListing; readable && listing != nil && listing.index == before {
		if entries, ok := listing.entriesOf(paths); ok {
			return listing.identity, entries, nil
		}
	}
	identity, entries, err := listGitIndex(repoRoot, paths)
	if err != nil || !readable {
		return identity, entries, err
	}
	if after, ok := snapshotGitIndex(repoRoot); ok && after == before {
		scanCache.indexListing = &stopIndexListing{index: before, paths: strings.Join(paths, "\x00"), entries: entries, identity: identity}
	}
	return identity, entries, nil
}

func gitIndexEntriesWithScan(repoRoot string, paths []string, scanCache *stopPolicyScanCache) map[string]string {
	if len(paths) == 0 {
		return map[string]string{}
	}
	_, entries, err := listGitIndexWithScan(repoRoot, paths, scanCache)
	if err != nil {
		entries = make(map[string]string, len(paths))
		for _, path := range paths {
			entries[path] = "error:" + err.Error()
		}
	}
	return entries
}

// snapshotGitIndex reads the index between two generation samples, so its
// bytes belong to the generation it reports.
func snapshotGitIndex(repoRoot string) (gitIndexSnapshot, bool) {
	path, ok := gitexec.IndexFile(repoRoot)
	if !ok {
		return gitIndexSnapshot{}, false
	}
	generation, ok := gitIndexGeneration(path)
	if !ok {
		return gitIndexSnapshot{}, false
	}
	hash := sha256.New()
	if err := boundedio.WithRegularFileSnapshot(path, maxGitIndexBytes, func(file *os.File, _ os.FileInfo) error {
		buffer := contentHashBuffers.Get().(*[]byte)
		defer contentHashBuffers.Put(buffer)
		_, err := io.CopyBuffer(hash, io.LimitReader(file, maxGitIndexBytes), *buffer)
		return err
	}); err != nil {
		return gitIndexSnapshot{}, false
	}
	if after, ok := gitIndexGeneration(path); !ok || after != generation {
		return gitIndexSnapshot{}, false
	}
	return gitIndexSnapshot{generation: generation, digest: [sha256.Size]byte(hash.Sum(nil))}, true
}

func gitIndexGeneration(path string) (string, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return platformFileGeneration(path, info)
}

func worktreePathHashWithScan(repoRoot string, path, indexEntry string, scanCache *stopPolicyScanCache) string {
	fullPath := filepath.Join(repoRoot, filepath.FromSlash(path))
	info, err := os.Lstat(fullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "missing"
		}
		return "error:" + err.Error()
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(fullPath)
		if err != nil {
			return "symlink-error:" + err.Error()
		}
		return "symlink:" + hashBytes([]byte(target))
	}
	if info.IsDir() {
		if strings.HasPrefix(indexEntry, "160000 ") {
			return submoduleWorktreeHash(fullPath)
		}
		var identity, generation string
		var reliable bool
		if hasStopDirtyIdentity(scanCache, repoRoot, path, indexEntry) {
			generation, reliable = stopDirectoryGeneration(fullPath)
			if reliable {
				if cached, ok := cachedStopDirtyIdentity(scanCache, repoRoot, path, indexEntry, generation); ok {
					return cached
				}
			}
			identity = stopDirectoryContentHashObserved(fullPath, scanCache.recordContentHash)
		} else {
			// Nothing to revalidate yet: one walk yields both the metadata
			// generation and the content identity.
			identity, generation, reliable = stopDirectoryIdentityAndGeneration(fullPath, scanCache.recordContentHash)
		}
		if reliable && trustedStopDirectoryIdentity(identity) {
			storeStopDirtyIdentity(scanCache, repoRoot, path, indexEntry, generation, identity)
		}
		return identity
	}
	if !info.Mode().IsRegular() {
		return "mode:" + info.Mode().String()
	}
	generation, reliable := stopPathMetadataGeneration(fullPath, info)
	if reliable {
		if identity, ok := cachedStopDirtyIdentity(scanCache, repoRoot, path, indexEntry, generation); ok {
			return identity
		}
	}
	hash, err := hashFileContentExpected(fullPath, info)
	if err != nil {
		return "error:" + err.Error()
	}
	if info.Size() <= stopPolicyContentHashBound {
		scanCache.recordContentHash(info.Size())
	}
	if reliable {
		storeStopDirtyIdentity(scanCache, repoRoot, path, indexEntry, generation, hash)
	}
	return hash
}

func cachedStopDirtyIdentity(
	cache *stopPolicyScanCache,
	repoRoot, path, indexEntry, generation string,
) (string, bool) {
	if cache == nil {
		return "", false
	}
	key := repoRoot + "\x00" + path + "\x00" + indexEntry
	entry, ok := cache.dirtyIdentities[key]
	return entry.identity, ok && entry.generation == generation
}

func hasStopDirtyIdentity(cache *stopPolicyScanCache, repoRoot, path, indexEntry string) bool {
	if cache == nil {
		return false
	}
	_, ok := cache.dirtyIdentities[repoRoot+"\x00"+path+"\x00"+indexEntry]
	return ok
}

func storeStopDirtyIdentity(
	cache *stopPolicyScanCache,
	repoRoot, path, indexEntry, generation, identity string,
) {
	if cache == nil {
		return
	}
	if cache.dirtyIdentities == nil {
		cache.dirtyIdentities = make(map[string]stopCachedDirtyIdentity)
	}
	key := repoRoot + "\x00" + path + "\x00" + indexEntry
	cache.dirtyIdentities[key] = stopCachedDirtyIdentity{generation: generation, identity: identity}
}

// submoduleContentHash names what the files of a submodule hold. Unlike
// submoduleWorktreeHash it stays equal when the same content is only staged.
func submoduleContentHash(root string) string {
	head, err := gitCommandOutput(root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "submodule-error:" + err.Error()
	}
	status, err := gitCommandOutput(root, "status", "--porcelain=v1", "-z", "--no-renames", "--ignore-submodules=none", "--untracked-files=all")
	if err != nil {
		return "submodule-error:" + err.Error()
	}
	files := gitDirtyFiles(root, filterStopPolicyGitStatus(status))
	if !completionDirtyFilesTrusted(files) {
		return "submodule-error:dirty content could not be bound safely"
	}
	content := []string{strings.TrimSpace(head)}
	for _, file := range files {
		content = append(content, fmt.Sprintf("%q %t %s", file.Path, file.Executable, file.WorktreeHash))
	}
	slices.Sort(content[1:])
	return "submodule:" + hashBytes([]byte(strings.Join(slices.Compact(content), "\n")))
}

func submoduleWorktreeHash(root string) string {
	head, err := gitCommandOutput(root, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "submodule-error:" + err.Error()
	}
	indexHash, err := gitIndexFingerprint(root)
	if err != nil {
		return "submodule-error:" + err.Error()
	}
	rawStatus, err := gitCommandOutput(root, "status", "--porcelain=v1", "-z", "--ignore-submodules=none", "--untracked-files=all")
	if err != nil {
		return "submodule-error:" + err.Error()
	}
	status := filterStopPolicyGitStatus(rawStatus)
	dirtyFiles := gitDirtyFiles(root, status)
	if !completionDirtyFilesTrusted(dirtyFiles) {
		return "submodule-error:dirty content could not be bound safely"
	}
	body, err := json.Marshal(struct {
		Head       string         `json:"head"`
		IndexHash  string         `json:"index_hash"`
		Status     string         `json:"status"`
		DirtyFiles []gitDirtyFile `json:"dirty_files"`
	}{
		Head: strings.TrimSpace(head), IndexHash: indexHash, Status: status,
		DirtyFiles: dirtyFiles,
	})
	if err != nil {
		return "submodule-error:" + err.Error()
	}
	return "submodule:" + hashBytes(body)
}

func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	return boundedio.ReadFile(path, maxBytes)
}

// stopPolicyContentHashBound caps the bytes a single file contributes to the
// stop-policy fingerprint. Hashing multi-gigabyte dirty files fully would
// stall the stop hook until the platform timeout, degrading toward fail-open
// wherever failure-allow applies. Files above the bound are bound by size
// and modification time instead. That metadata identifies the input for
// diagnostics, but any oversized dirty file makes the stop-policy report
// cache ineligible and the completion candidate untrusted. This preserves
// bounded hook latency without ever reusing a report for content that was not
// hashed exactly. The policy lockfile stays far below the bound, so its hash
// is always content-exact.
const stopPolicyContentHashBound = 64 * 1024 * 1024

// stopPolicyLockfileScanBound matches the runtime's own lockfile read bound so
// a policy the evaluator would still load can never be silently treated as
// unreadable by the cache-eligibility scan.
const stopPolicyLockfileScanBound int64 = 16 << 20

func hashFileContent(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	return hashFileContentExpected(path, info)
}

// contentHashBuffers recycles the copy buffer of Stop content hashing, which
// would otherwise allocate 32 KiB for every dirty or untracked file.
var contentHashBuffers = sync.Pool{New: func() any {
	buffer := make([]byte, 32<<10)
	return &buffer
}}

func hashFileContentExpected(path string, expected os.FileInfo) (string, error) {
	if !expected.Mode().IsRegular() {
		return "", fmt.Errorf("hash content: %s is not a regular file", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	info, statErr := file.Stat()
	if statErr != nil {
		closeErr := file.Close()
		return "", errors.Join(statErr, closeErr)
	}
	if !info.Mode().IsRegular() || !os.SameFile(expected, info) {
		return "", errors.Join(fmt.Errorf("hash content: %s changed before open", path), file.Close())
	}
	if info.Size() > stopPolicyContentHashBound {
		closeErr := file.Close()
		if closeErr != nil {
			return "", closeErr
		}
		return oversizedFileFingerprint(info), nil
	}
	hash := sha256.New()
	buffer := contentHashBuffers.Get().(*[]byte)
	_, readErr := io.CopyBuffer(hash, io.LimitReader(file, stopPolicyContentHashBound), *buffer)
	contentHashBuffers.Put(buffer)
	after, statErr := file.Stat()
	closeErr := file.Close()
	if err := errors.Join(readErr, statErr, closeErr); err != nil {
		return "", err
	}
	if !os.SameFile(info, after) || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return "", fmt.Errorf("hash content: %s changed while reading", path)
	}
	if info.Mode() != after.Mode() || !platformGenerationUnchanged(path, info, after) {
		return "", fmt.Errorf("hash content: %s changed while reading", path)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func oversizedFileFingerprint(info os.FileInfo) string {
	return fmt.Sprintf("oversized:%d:%s", info.Size(), info.ModTime().UTC().Format(time.RFC3339Nano))
}

func filterStopPolicyGitStatus(raw string) string {
	parts := strings.Split(raw, "\x00")
	out := make([]string, 0, len(parts))
	for i := 0; i < len(parts); i++ {
		part := parts[i]
		if part == "" {
			continue
		}
		if len(part) >= 4 && part[2] == ' ' && isRenameOrCopyStatus(part[0], part[1]) && i+1 < len(parts) {
			origin := parts[i+1]
			if stopPolicyRuntimeStateRecord(statusRecordPath(part)) && stopPolicyRuntimeStateRecord(origin) {
				i++
				continue
			}
			out = append(out, part, origin)
			i++
			continue
		}
		if stopPolicyRuntimeStateRecord(statusRecordPath(part)) {
			continue
		}
		out = append(out, part)
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "\x00") + "\x00"
}

// statusRecordPath strips the two-character "XY " status prefix from a
// porcelain -z record so the path can be matched by prefix. Records without
// the prefix (rename origins) are returned verbatim.
func statusRecordPath(record string) string {
	if len(record) >= 3 && record[2] == ' ' {
		return record[3:]
	}
	return record
}

// stopPolicyRuntimeStateRecord reports whether a repo-relative path is an
// exact Reconc-owned runtime artifact. Policy, receipt, runtime-manifest, and
// script paths under .reconc remain visible to Stop and completion checks.
func stopPolicyRuntimeStateRecord(path string) bool {
	path = filepath.ToSlash(path)
	switch path {
	case ".reconc/.compile.lock",
		".reconc/audit.jsonl",
		".reconc/audit.head.json",
		".reconc/hook-verify-events.jsonl",
		".reconc/repository-sync-transaction.json",
		".reconc/task-transaction.json":
		return true
	}
	for _, prefix := range []string{
		".reconc/cache/",
		".reconc/locks/",
		".reconc/reports/",
		".reconc/run/",
		".reconc/sessions/",
		".reconc/.reconc-jsonl-orphan-",
	} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return stopPolicyAuditSidecar(path) || stopPolicyBootstrapStateRecord(path)
}

func stopPolicyAuditSidecar(path string) bool {
	const prefix = ".reconc/audit.jsonl."
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	suffix := strings.TrimPrefix(path, prefix)
	switch suffix {
	case "lock", "append-transaction.json":
		return true
	}
	suffix = strings.TrimPrefix(suffix, "append-backup.")
	return decimalPathSuffix(suffix)
}

func stopPolicyBootstrapStateRecord(path string) bool {
	const root = ".reconc/"
	if !strings.HasPrefix(path, root) {
		return false
	}
	name := strings.TrimPrefix(path, root)
	if strings.Contains(name, "/") || !strings.HasSuffix(name, ".json") {
		return false
	}
	return strings.HasPrefix(name, "bootstrap-plan-") || strings.HasPrefix(name, "bootstrap-install-")
}

func decimalPathSuffix(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

type stopBlockRecord struct {
	repeated    bool
	feedbackID  string
	err         error
	encodingErr bool
}

func recordStopBlockAndRepeated(repoRoot, sessionID string, violations []runtime.Violation) stopBlockRecord {
	violationHash, err := hashBlockingViolations(violations)
	if err != nil {
		return stopBlockRecord{err: fmt.Errorf("hash repeated-stop violations: %w", err), encodingErr: true}
	}
	if violationHash == "" {
		return stopBlockRecord{}
	}
	repeated := false
	_, err = mutateSessionStateResolved(repoRoot, sessionID, func(state SessionState) SessionState {
		repeated = state.LastStopBlockViolationHash == violationHash
		state.LastStopBlockViolationHash = violationHash
		return state
	})
	if err != nil {
		return stopBlockRecord{err: fmt.Errorf("persist repeated-stop state: %w", err)}
	}
	return stopBlockRecord{repeated: repeated, feedbackID: "RB-" + violationHash[:12]}
}

func reportPathForStop(repoRoot, sessionID string) string {
	path := sessionReportPath(repoRoot, sessionID)
	if strings.TrimSpace(path) == "" {
		return ""
	}
	return path
}
