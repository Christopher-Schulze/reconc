package agentsession

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/gitexec"
)

// largeIndexBytes is where looking for untracked files takes Git noticeably
// long: the index of about 20,000 files.
const largeIndexBytes = 2 << 20

// repositoryStatus returns what `git status --porcelain=v1 -z` prints with the
// given handling of untracked files.
func repositoryStatus(root, untracked string) (string, error) {
	if untracked != "no" && largeCheckout(root) {
		return statusFromDirectoryRecord(root, untracked)
	}
	return gitCommandOutput(root, statusArguments(untracked)...)
}

// statusFromDirectoryRecord gives the same answer sooner where opening every
// directory takes most of the time. A repository can keep a record of its
// directories in the index (core.untrackedCache). Git then opens only those
// whose change time, identity or ignore file is another one, so its answer
// stays exact. The record serves only the listing that names untracked
// directories as a whole.
func statusFromDirectoryRecord(root, untracked string) (string, error) {
	status, err := gitCommandOutput(root, append([]string{"-c", "core.untrackedCache=keep"}, statusArguments("normal")...)...)
	if err != nil || untracked == "normal" {
		return status, err
	}
	if complete, ok := listUntrackedFiles(root, status); ok {
		return complete, nil
	}
	return gitCommandOutput(root, statusArguments(untracked)...)
}

func statusArguments(untracked string) []string {
	return []string{"status", "--porcelain=v1", "-z", "--ignore-submodules=none", "--untracked-files=" + untracked}
}

// largeCheckout reports whether root is the top of a checkout with a large
// index. A policy below the top sees the names of its parents' directories,
// which the short listing cannot resolve.
func largeCheckout(root string) bool {
	index, ok := gitexec.IndexFile(root)
	if !ok {
		return false
	}
	info, err := os.Lstat(index)
	if err != nil || info.Size() < largeIndexBytes {
		return false
	}
	checkout, _, err := enclosingCheckout(root)
	return err == nil && checkout == root
}

// LacksDirectoryRecord reports whether Git has to open every directory of a
// large checkout each time Reconc observes it.
func LacksDirectoryRecord(root string) bool {
	if !largeCheckout(root) {
		return false
	}
	path, ok := gitexec.IndexFile(root)
	if !ok {
		return false
	}
	index, err := boundedio.ReadRegularFile(path, maxGitIndexBytes)
	// The extension of the index that holds the record starts with its name.
	return err == nil && !bytes.Contains(index, []byte("UNTR"))
}

// listUntrackedFiles turns a status that names untracked directories as a whole
// into the one that lists every untracked file. It searches only those
// directories, and those that replaced a tracked file, whose files the short
// listing leaves out. It reports false when Git cannot answer or the names do
// not fit on a command line.
func listUntrackedFiles(root, status string) (string, bool) {
	search, size := []string{"ls-files", "--others", "--exclude-standard", "-z", "--"}, 0
	searchIn := func(path string) {
		search = append(search, ":(literal)"+path)
		size += len(":(literal)") + len(path) + 3
	}
	var complete strings.Builder
	untracked := []string{}
	for origin, record := range statusRecords(status) {
		path, found := strings.CutPrefix(record, "?? ")
		switch {
		case origin || !found:
			complete.WriteString(record + "\x00")
			if !origin && replacedByDirectory(root, record) {
				searchIn(record[3:])
			}
		case strings.HasSuffix(path, "/") && !strings.HasPrefix(path, "../"):
			searchIn(path)
		default:
			untracked = append(untracked, path)
		}
	}
	if size > maxComparedPathBytes {
		return "", false
	}
	if size > 0 {
		files, err := gitCommandOutput(root, search...)
		if err != nil {
			return "", false
		}
		untracked = append(untracked, nulRecords(files)...)
	}
	slices.Sort(untracked)
	for _, path := range untracked {
		complete.WriteString("?? " + path + "\x00")
	}
	return complete.String(), true
}

// replacedByDirectory reports whether a directory took the place of the tracked
// file of a status record.
func replacedByDirectory(root, record string) bool {
	if len(record) < 4 || record[1] != 'D' {
		return false
	}
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(record[3:])))
	return err == nil && info.IsDir()
}

// recordWriter splits a stream into its NUL-terminated records without
// keeping it. A record is only valid during the call.
type recordWriter struct {
	each    func(record []byte)
	partial []byte
}

func (writer *recordWriter) Write(chunk []byte) (int, error) {
	size := len(chunk)
	for {
		end := bytes.IndexByte(chunk, 0)
		if end < 0 {
			writer.partial = append(writer.partial, chunk...)
			return size, nil
		}
		record := chunk[:end]
		if len(writer.partial) > 0 {
			writer.partial = append(writer.partial, record...)
			record = writer.partial
		}
		if len(record) > 0 {
			writer.each(record)
		}
		writer.partial = writer.partial[:0]
		chunk = chunk[end+1:]
	}
}
