package agentsession

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"reconc.dev/reconc/internal/pathidentity"
	"reconc.dev/reconc/internal/shellcommand"
)

const maxCommandWriteTargetDepth = 16

// literalCommandWritePaths returns the repository files a shell command
// writes through literal targets, as absolute paths, so write policy judges
// them before the command runs. A relative target is resolved against the
// call's working directory and every literal `cd` in front of it, and dropped
// after a `cd` to an unknown directory; a pattern names the files it matches
// now; targets outside the
// repository and dynamic targets keep their after-execution enforcement. A
// copy-like write inside a destination counts unless that destination exists
// and is not a directory: a regular file destination is written itself, and no
// path below it can exist. Symlinks count as what they point to.
func literalCommandWritePaths(root string, payload *HookPayload) []string {
	if payload == nil || !payload.IsCommandTool() {
		return nil
	}
	base := commandWorkingDirectory(root, payload)
	targets := shellcommand.LiteralWriteTargets(payload.Command(), maxCommandWriteTargetDepth)
	absolute := func(target string) string {
		if rest, inHome := strings.CutPrefix(target, "~"); inHome && (rest == "" || rest[0] == '/') {
			if home, err := os.UserHomeDir(); err == nil {
				return filepath.Join(home, rest)
			}
		}
		if filepath.IsAbs(target) {
			return target
		}
		return filepath.Join(base, target)
	}
	candidates := make([]string, 0, len(targets.Paths)+len(targets.DirectoryEntries))
	for _, target := range targets.Paths {
		candidates = append(candidates, absolute(target))
	}
	for _, pattern := range targets.Patterns {
		// The shell passes a pattern without a match on as it is.
		if matches, err := filepath.Glob(absolute(pattern)); err == nil && len(matches) > 0 {
			candidates = append(candidates, matches...)
		}
	}
	for _, tree := range targets.Trees {
		roots := []string{absolute(tree)}
		if slices.Contains(targets.Patterns, tree) {
			roots, _ = filepath.Glob(absolute(tree))
		}
		for _, tree := range roots {
			candidates = append(candidates, filesBelow(tree)...)
		}
	}
	for _, entry := range targets.DirectoryEntries {
		if info, err := os.Stat(absolute(entry.Directory)); err == nil && !info.IsDir() {
			continue
		}
		candidates = append(candidates, absolute(entry.Path))
	}
	paths := make([]string, 0, len(candidates))
	for _, target := range candidates {
		target = canonicalWriteTarget(target)
		relative, err := filepath.Rel(root, target)
		if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		paths = append(paths, target)
	}
	sort.Strings(paths)
	return paths
}

// maxFilesBelow bounds the files that one removed directory adds. The ones near
// its top come first; the rest is judged after the command.
const maxFilesBelow = 1024

// filesBelow lists the files that disappear with a directory.
func filesBelow(directory string) []string {
	var files []string
	if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
		return nil
	}
	for pending, seen := []string{directory}, 0; len(pending) > 0 && seen < maxFilesBelow; pending = pending[1:] {
		for _, entry := range firstEntries(pending[0], maxFilesBelow-seen) {
			seen++
			path := filepath.Join(pending[0], entry.Name())
			if entry.IsDir() {
				pending = append(pending, path)
			} else {
				files = append(files, path)
			}
		}
	}
	return files
}

func firstEntries(directory string, limit int) []os.DirEntry {
	file, err := os.Open(directory)
	if err != nil {
		return nil
	}
	defer file.Close()
	entries, _ := file.ReadDir(limit)
	return entries
}

// commandWorkingDirectory is the absolute directory a command call names
// inside the repository, or the repository root.
func commandWorkingDirectory(root string, payload *HookPayload) string {
	candidates := []string{}
	base, _ := payload.Raw["cwd"].(string)
	if !filepath.IsAbs(base) {
		base = root
	}
	if payload.ToolInput != nil {
		for _, key := range []string{"workdir", "cwd"} {
			if value, _ := payload.ToolInput[key].(string); value != "" {
				if !filepath.IsAbs(value) {
					value = filepath.Join(base, value)
				}
				candidates = append(candidates, value)
			}
		}
	}
	if value, _ := payload.Raw["cwd"].(string); value != "" {
		candidates = append(candidates, value)
	}
	for _, candidate := range candidates {
		if !filepath.IsAbs(candidate) {
			continue
		}
		directory := canonicalWriteTarget(candidate)
		relative, err := filepath.Rel(root, directory)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return directory
		}
	}
	return root
}

// canonicalWriteTarget resolves symlinks in the existing part of path, so a
// target spelled through an alias of the repository root is still inside it.
func canonicalWriteTarget(path string) string {
	path = filepath.Clean(path)
	if resolved, err := pathidentity.ResolveExisting(path); err == nil {
		return resolved
	}
	if parent, err := pathidentity.ResolveExisting(filepath.Dir(path)); err == nil {
		return filepath.Join(parent, filepath.Base(path))
	}
	return path
}
