package ingest

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/policy"
)

// maxUnreadEntries bounds the walk below policies/.
const maxUnreadEntries = 2000

// nearlyInlineBlock is a line that a person takes for the start of a policy block.
var nearlyInlineBlock = lazyregexp.New("(?i)^\\s*(?:`{3,}|~{3,})\\s*(?:(?:yaml|yml)[ \\t,]+)?reconc(?:[ \\t,]+(?:yaml|yml))?\\s*$")

// UnreadPolicy names what looks like a part of the policy and is not read: files
// below policies/ and blocks in the documents. Without a word about them their
// author would take the repository for protected.
func (b *SourceBundle) UnreadPolicy() []string {
	if b == nil {
		return nil
	}
	return append(unreadBlocks(b.Sources), unreadFiles(b.RepoRoot, b.Sources)...)
}

func unreadBlocks(sources []policy.PolicySource) []string {
	read := map[string]bool{}
	for _, source := range sources {
		if source.Kind == policy.SourceInlineBlock {
			read[source.BlockID] = true
		}
	}
	var found []string
	for _, source := range sources {
		switch source.Kind {
		case policy.SourceClaudeMD, policy.SourceAgentsMD, policy.SourceStartMD:
		default:
			continue
		}
		number := 0
		for line := range strings.Lines(source.Content) {
			number++
			if !nearlyInlineBlock.MatchString(strings.TrimRight(line, "\r\n")) || read[fmt.Sprintf("%s:%d", source.Path, number)] {
				continue
			}
			if isInlineOpeningLine(strings.TrimRight(line, "\r\n")) {
				found = append(found, fmt.Sprintf("%s:%d starts a policy block that never ends, so it is not read; close it with a line of three backticks", source.Path, number))
				continue
			}
			found = append(found, fmt.Sprintf("%s:%d is not read as policy: a block starts with exactly ```reconc at the beginning of a line", source.Path, number))
		}
	}
	return found
}

func unreadFiles(root string, sources []policy.PolicySource) []string {
	read := map[string]bool{}
	for _, source := range sources {
		read[source.Path] = true
	}
	var found []string
	entries := 0
	directory := filepath.Join(root, "policies")
	if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
		return nil
	}
	// What cannot be read here is no part of the policy either way.
	_ = filepath.WalkDir(directory, func(name string, entry fs.DirEntry, err error) error {
		if entries++; err != nil || entries > maxUnreadEntries {
			return fs.SkipAll
		}
		extension := strings.ToLower(filepath.Ext(name))
		if entry.IsDir() || extension != ".yml" && extension != ".yaml" {
			return nil
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return nil
		}
		if relative = filepath.ToSlash(relative); read[relative] {
			return nil
		}
		advice := "rename it"
		if below := path.Dir(relative); below != "policies" {
			advice = fmt.Sprintf("move it there, or add %q to include in .reconc.yml", path.Join(below, "*"+path.Ext(relative)))
		}
		found = append(found, relative+" is not read: only files directly in policies/ that end in .yml or .yaml are; "+advice)
		return nil
	})
	return found
}
