package challengerun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/boundedexec"
	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/challenge"
	"reconc.dev/reconc/internal/gitexec"
	"reconc.dev/reconc/internal/lazyregexp"
)

// changeLines is the code change line by line.
type changeLines struct {
	// total counts every changed line, code those that can matter to a test.
	total, code int
	parts       []challenge.Part
}

// hunk is one run of changed lines. Starts count from one; a size of zero puts
// the start on the line before.
type hunk struct {
	oldStart, oldSize, newStart, newSize int
}

// dropped reports whether a removed file belonged to a dependency: it was
// vendored, or its own manifest went with it.
func (versions *versions) dropped(name string) bool {
	if strings.Contains("/"+name, "/vendor/") {
		return true
	}
	for directory := path.Dir(name); directory != "."; directory = path.Dir(directory) {
		if slices.Contains(versions.goneManifests, directory) {
			return true
		}
	}
	return false
}

// partRank puts changes of existing lines before additions to a file, and those
// before whole files: a silent change of old behavior matters most.
func partRank(part challenge.Part) int {
	switch {
	case part.Kind == challenge.PartFile:
		return 2
	case part.OldEnd < part.OldStart:
		return 1
	}
	return 0
}

var functionHeads = map[string]*lazyregexp.Pattern{
	".go":  lazyregexp.New(`^func (?:\([^)]*?\*?([\w]+)(?:\[[^\]]*\])?\) )?(\w+)`),
	".py":  lazyregexp.New(`^\s*(?:async )?def ()(\w+)`),
	".rs":  lazyregexp.New(`^\s*(?:pub(?:\([^)]*\))? )?(?:(?:const|async|unsafe) )*fn ()(\w+)`),
	".js":  lazyregexp.New(`^\s*(?:export )?(?:default )?(?:(?:async )?function\*? ?()(\w+)|(?:(?:public|private|protected|static|async|override|get|set) )*()(\w+)\([^;]*\{\s*$|(?:const|let|var) ()(\w+)\b.*=>)`),
	".rb":  lazyregexp.New(`^\s*def ()([\w.?!]+)`),
	".php": lazyregexp.New(`^\s*(?:(?:public|private|protected|static|final|abstract) )*function ()(\w+)`),
}

// enclosingFunction looks upwards for the head of a function that is indented
// less than the line, or is the line itself.
func enclosingFunction(name string, lines [][]byte, index int) string {
	extension := path.Ext(name)
	if language(name) == "script" {
		extension = ".js"
	}
	head := functionHeads[extension]
	if head == nil || index < 0 || index >= len(lines) {
		return ""
	}
	indent := func(line []byte) int { return len(line) - len(bytes.TrimLeft(line, " \t")) }
	limit := indent(lines[index]) + 1
	for ; index >= 0; index-- {
		line := bytes.TrimRight(lines[index], "\r\n")
		if len(bytes.TrimSpace(line)) == 0 || indent(line) >= limit {
			continue
		}
		limit = indent(line)
		match := head.FindSubmatch(line)
		if match == nil {
			if limit == 0 && len(line) > 0 && line[0] != '}' && line[0] != ')' {
				return ""
			}
			continue
		}
		var words []string
		for _, word := range match[1:] {
			if len(word) > 0 {
				words = append(words, string(word))
			}
		}
		if word := words[len(words)-1]; word != "if" && word != "for" && word != "while" && word != "switch" && word != "catch" {
			return strings.Join(words, ".")
		}
	}
	return ""
}

// split divides the change into whole files and hunks.
func (versions *versions) split(ctx context.Context) (changeLines, error) {
	var lines changeLines
	hunks, err := versions.hunks(ctx)
	if err != nil {
		return lines, err
	}
	for _, name := range versions.paths {
		oldBody, oldFound, err := versions.read("old", name)
		if err != nil {
			return lines, err
		}
		newBody, newFound, err := versions.read("new", name)
		if err != nil {
			return lines, err
		}
		found, modified := hunks[name]
		if !oldFound || !newFound || !modified {
			body := newBody
			if !newFound {
				body = oldBody
			}
			part := challenge.Part{Path: name, Kind: challenge.PartFile, Start: 1, State: challenge.NotTried, Dropped: !newFound && versions.dropped(name)}
			if !isText(oldBody) || !isText(newBody) {
				part.Lines = 1
			} else {
				part.Lines = countLines(body)
			}
			code := part.Lines - countNoise(name, body, 0, part.Lines)
			if newFound {
				part.End = countLines(newBody)
			}
			part.OldStart, part.OldEnd = 1, countLines(oldBody)
			lines.total += part.Lines
			if part.Lines = code; code > 0 {
				lines.code += code
				lines.parts = append(lines.parts, part)
			}
			continue
		}
		oldLines, newLines := splitLines(oldBody), splitLines(newBody)
		tests := rustTestModules(name, newLines)
		oldStrings, newStrings := linesInStrings(name, oldBody), linesInStrings(name, newBody)
		inString := func(lines []bool, start, size int) bool {
			from := lineIndex(start, size)
			return size > 0 && slices.Contains(lines[from:from+size], true)
		}
		for _, one := range separateAdditions(separateFunctions(name, found, oldLines, newLines), oldLines, newLines) {
			if slices.ContainsFunc(tests, func(module lineRange) bool { return one.newStart >= module.from && one.newStart <= module.to }) {
				continue
			}
			size := one.newSize
			if size == 0 {
				size = one.oldSize
			}
			lines.total += size
			removed := oldLines[lineIndex(one.oldStart, one.oldSize):][:one.oldSize]
			added := newLines[lineIndex(one.newStart, one.newSize):][:one.newSize]
			code := size
			switch {
			case inString(newStrings, one.newStart, one.newSize), inString(oldStrings, one.oldStart, one.oldSize):
				// White space and comment signs are content there.
			case sameLayoutFree(name, removed, added):
				code = 0
			case one.newSize > 0:
				code -= countNoise(name, newBody, lineIndex(one.newStart, one.newSize), one.newSize)
				if code == 0 && countNoise(name, oldBody, lineIndex(one.oldStart, one.oldSize), one.oldSize) < one.oldSize {
					code = size
				}
			default:
				code -= countNoise(name, oldBody, lineIndex(one.oldStart, one.oldSize), one.oldSize)
			}
			if code == 0 {
				continue
			}
			lines.code += code
			part := challenge.Part{Path: name, Kind: challenge.PartHunk, Lines: code, State: challenge.NotTried}
			part.Start = lineIndex(one.newStart, one.newSize) + 1
			part.End = part.Start + one.newSize - 1
			part.OldStart = lineIndex(one.oldStart, one.oldSize) + 1
			part.OldEnd = part.OldStart + one.oldSize - 1
			if part.End >= part.Start {
				part.Function = enclosingFunction(name, newLines, part.Start-1)
			} else {
				part.Function = enclosingFunction(name, oldLines, part.OldStart-1)
			}
			lines.parts = append(lines.parts, part)
		}
	}
	slices.SortStableFunc(lines.parts, func(a, b challenge.Part) int {
		if order := partRank(a) - partRank(b); order != 0 {
			return order
		}
		if a.Lines != b.Lines {
			return b.Lines - a.Lines
		}
		if order := strings.Compare(a.Path, b.Path); order != 0 {
			return order
		}
		return a.Start - b.Start
	})
	if len(lines.parts) > challenge.MaxParts {
		lines.parts = lines.parts[:challenge.MaxParts]
	}
	return lines, nil
}

// functionHead is a line that starts a function.
type functionHead struct {
	index, indent int
	name          string
}

func headsIn(name string, lines [][]byte, from, size int) []functionHead {
	var heads []functionHead
	for index := from; index < from+size; index++ {
		// Only the line itself: the search upwards ends at once.
		if found := enclosingFunction(name, lines[index:index+1], 0); found != "" {
			heads = append(heads, functionHead{index: index, indent: len(lines[index]) - len(bytes.TrimLeft(lines[index], " \t")), name: found})
		}
	}
	return heads
}

// separateFunctions cuts one run of changed lines before every function in it.
// Functions of one line stand side by side, and the tested one would hide the
// change of its neighbor.
func separateFunctions(name string, found []hunk, before, lines [][]byte) []hunk {
	var result []hunk
	for _, one := range found {
		oldAt, newAt := lineIndex(one.oldStart, one.oldSize), lineIndex(one.newStart, one.newSize)
		oldEnd, newEnd := oldAt+one.oldSize, newAt+one.newSize
		oldHeads, newHeads := headsIn(name, before, oldAt, one.oldSize), headsIn(name, lines, newAt, one.newSize)
		if len(newHeads) == 0 || len(oldHeads) == 0 || len(oldHeads)+len(newHeads) < 3 {
			result = append(result, one)
			continue
		}
		// A function inside of another one stays with it.
		indent := min(oldHeads[0].indent, newHeads[0].indent)
		inner := func(head functionHead) bool { return head.indent > indent }
		oldHeads, newHeads = slices.DeleteFunc(oldHeads, inner), slices.DeleteFunc(newHeads, inner)
		cut := func(oldTo, newTo int) {
			if newTo == newAt {
				// Removed lines alone say nothing. They stay with what follows.
				return
			}
			part := hunk{oldStart: oldAt + 1, oldSize: oldTo - oldAt, newStart: newAt + 1, newSize: newTo - newAt}
			if part.oldSize == 0 {
				part.oldStart--
			}
			result = append(result, part)
			oldAt, newAt = oldTo, newTo
		}
		named := func(heads []functionHead, name string) int {
			return slices.IndexFunc(heads, func(head functionHead) bool { return head.name == name })
		}
		for index, head := range newHeads {
			known := named(oldHeads, head.name)
			if known < 0 && len(oldHeads) > 0 && named(newHeads[index:], oldHeads[0].name) < 0 {
				// The function has another name now.
				known = 0
			}
			switch {
			case known >= 0:
				cut(oldHeads[known].index, head.index)
				oldHeads = oldHeads[known+1:]
			case len(oldHeads) > 0:
				cut(oldHeads[0].index, head.index)
			default:
				cut(oldEnd, head.index)
			}
		}
		cut(oldEnd, newEnd)
	}
	return result
}

// likeness counts the bytes that two lines share at both ends.
func likeness(a, b []byte) int {
	short, count := min(len(a), len(b)), 0
	for count < short && a[count] == b[count] {
		count++
	}
	for tail := 1; tail <= short-count && a[len(a)-tail] == b[len(b)-tail]; tail++ {
		count++
	}
	return count
}

// separateAdditions splits a changed line from new code right beside it. Git
// joins them, and the noticed new code would then hide the silent change.
func separateAdditions(found []hunk, before, lines [][]byte) []hunk {
	blank := func(index int) bool { return len(bytes.TrimSpace(lines[index])) == 0 }
	var result []hunk
	for _, one := range found {
		first, last := one.newStart-1, one.newStart-1+one.newSize
		if one.oldSize == 0 || one.newSize <= one.oldSize {
			result = append(result, one)
			continue
		}
		cut := -1
		for index := first + one.oldSize; index < last; index++ {
			if blank(index) {
				cut = index
				break
			}
		}
		// The changed line looks like its old one, at the start or at the end.
		atStart := likeness(before[one.oldStart-1], lines[first]) >= likeness(before[one.oldStart+one.oldSize-2], lines[last-1])
		if cut >= 0 && atStart {
			changed := hunk{oldStart: one.oldStart, oldSize: one.oldSize, newStart: one.newStart, newSize: cut - first}
			// The old lines end where the new code was added.
			added := hunk{oldStart: one.oldStart + one.oldSize - 1, newStart: cut + 1, newSize: last - cut}
			result = append(result, changed, added)
			continue
		}
		if cut = last - one.oldSize - 1; cut >= first && blank(cut) {
			added := hunk{oldStart: one.oldStart - 1, newStart: one.newStart, newSize: cut + 1 - first}
			changed := hunk{oldStart: one.oldStart, oldSize: one.oldSize, newStart: cut + 2, newSize: one.oldSize}
			result = append(result, added, changed)
			continue
		}
		result = append(result, one)
	}
	return result
}

// lineIndex turns a start of a hunk header into the index of its first line.
func lineIndex(start, size int) int {
	if size == 0 {
		return start
	}
	return start - 1
}

func (versions *versions) read(version, name string) ([]byte, bool, error) {
	if versions.missing(version, name) {
		return nil, false, nil
	}
	source := versions.stored(version, name)
	info, err := os.Lstat(source)
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		link, err := os.Readlink(source)
		return []byte(link), true, err
	}
	body, err := boundedio.ReadRegularFile(source, maxGitOutput)
	return body, true, err
}

// hunks asks Git for the changed lines of every file that exists in both
// versions as text. A file that became a link, or the reverse, has none: Git
// lists it once but prints two patches for it.
func (versions *versions) hunks(ctx context.Context) (map[string][]hunk, error) {
	for _, version := range []string{"old", "new"} {
		if err := os.MkdirAll(filepath.Join(versions.store, version), 0o700); err != nil {
			return nil, err
		}
	}
	compare := func(arguments ...string) ([]byte, error) {
		arguments = append([]string{"diff", "--no-index", "--no-renames", "--no-color", "--no-ext-diff", "--no-textconv", "--diff-filter=M"}, arguments...)
		output, err := boundedexec.Output(gitexec.CommandContext(ctx, versions.store, nil, append(arguments, "old", "new")...), maxGitOutput)
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
			return nil, fmt.Errorf("compare the versions: %w", err)
		}
		return output, nil
	}
	listed, err := compare("--name-only", "-z")
	if err != nil {
		return nil, err
	}
	patch, err := compare("-U0")
	if err != nil {
		return nil, err
	}
	// The patch quotes unusual names, the list does not. Both have one entry
	// per file in the same order.
	names := strings.Split(strings.TrimSuffix(string(listed), "\x00"), "\x00")
	hunks := map[string][]hunk{}
	file := -1
	for line := range bytes.Lines(patch) {
		if bytes.HasPrefix(line, []byte("diff --git ")) {
			file++
			continue
		}
		header, found := strings.CutPrefix(string(line), "@@ -")
		if !found {
			continue
		}
		if file < 0 || file >= len(names) {
			return nil, errors.New("git diff listed other files than it compared")
		}
		before, after, _ := strings.Cut(header, " +")
		after, _, _ = strings.Cut(after, " @@")
		var one hunk
		if one.oldStart, one.oldSize, err = hunkRange(before); err != nil {
			return nil, err
		}
		if one.newStart, one.newSize, err = hunkRange(after); err != nil {
			return nil, err
		}
		if name, inNew := strings.CutPrefix(names[file], "new/"); inNew {
			hunks[name] = append(hunks[name], one)
		}
	}
	return hunks, nil
}

func hunkRange(text string) (start, size int, err error) {
	first, second, given := strings.Cut(strings.TrimSpace(text), ",")
	if start, err = strconv.Atoi(first); err != nil {
		return 0, 0, fmt.Errorf("git diff gave an unreadable hunk: %w", err)
	}
	if !given {
		return start, 1, nil
	}
	if size, err = strconv.Atoi(second); err != nil {
		return 0, 0, fmt.Errorf("git diff gave an unreadable hunk: %w", err)
	}
	return start, size, nil
}

// without returns the new content of a file with one hunk taken back.
func (versions *versions) without(part challenge.Part) ([]byte, error) {
	oldBody, _, err := versions.read("old", part.Path)
	if err != nil {
		return nil, err
	}
	newBody, _, err := versions.read("new", part.Path)
	if err != nil {
		return nil, err
	}
	oldLines, newLines := splitLines(oldBody), splitLines(newBody)
	if part.OldEnd > len(oldLines) || part.End > len(newLines) || part.Start < 1 || part.OldStart < 1 {
		return nil, errors.New("a changed file has other lines than its comparison")
	}
	return bytes.Join(slices.Concat(newLines[:part.Start-1], oldLines[part.OldStart-1:part.OldEnd], newLines[part.End:]), nil), nil
}

// splitLines keeps the line ends, so joining gives the same bytes.
func splitLines(body []byte) [][]byte {
	return slices.Collect(bytes.Lines(body))
}

func countLines(body []byte) int { return len(splitLines(body)) }

func isText(body []byte) bool { return bytes.IndexByte(body[:min(len(body), 8000)], 0) < 0 }

// lineRange is a range of lines that count from one.
type lineRange struct{ from, to int }

// rustTestModules finds the test modules inside a Rust file. The marker also
// stands before single functions and imports, and code follows those.
func rustTestModules(name string, lines [][]byte) []lineRange {
	if path.Ext(name) != ".rs" {
		return nil
	}
	var modules []lineRange
	for index := 0; index < len(lines); index++ {
		before, after, found := strings.Cut(string(lines[index]), challenge.RustTestMarker)
		if !found || strings.TrimSpace(before) != "" {
			continue
		}
		head := index
		item := strings.TrimSpace(after)
		for (item == "" || strings.HasPrefix(item, "#[") || strings.HasPrefix(item, "//")) && head+1 < len(lines) {
			head++
			item = strings.TrimSpace(string(lines[head]))
		}
		words := strings.Fields(item)
		if len(words) > 0 && strings.HasPrefix(words[0], "pub") {
			words = words[1:]
		}
		if len(words) < 2 || words[0] != "mod" || strings.HasSuffix(words[1], ";") {
			continue
		}
		end := head
		if !strings.HasSuffix(item, "}") {
			for end++; end < len(lines) && !strings.HasPrefix(string(lines[end]), before+"}"); end++ {
			}
		}
		modules = append(modules, lineRange{from: index + 1, to: end + 1})
		index = end
	}
	return modules
}
