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

// controlWords look like the name of a function before their brackets.
var controlWords = []string{"if", "for", "while", "switch", "catch"}

// functionName returns the name of the function that starts at the line.
func functionName(name string, lines [][]byte, index int) string {
	extension := path.Ext(name)
	script := language(name) == "script"
	if script {
		extension = ".js"
	}
	head := functionHeads[extension]
	if head == nil {
		return ""
	}
	line := bytes.TrimRight(lines[index], " \t\r\n")
	if script && bytes.HasSuffix(line, []byte("(")) {
		// Only the end of the brackets tells a method from a call.
		for end := index + 1; end < min(len(lines), index+50); end++ {
			if rest := bytes.TrimSpace(lines[end]); len(rest) > 0 && indentation(lines[end]) <= indentation(line) {
				if rest[0] == ')' {
					line = slices.Concat(line, rest)
				}
				break
			}
		}
	}
	match := head.FindSubmatch(line)
	if match == nil {
		return ""
	}
	var words []string
	for _, word := range match[1:] {
		if len(word) > 0 {
			words = append(words, string(word))
		}
	}
	if len(words) == 0 || slices.Contains(controlWords, words[len(words)-1]) {
		return ""
	}
	return strings.Join(words, ".")
}

func indentation(line []byte) int { return len(line) - len(bytes.TrimLeft(line, " \t")) }

// signatureEnd is a line that ends the head of a function and stands right
// below its start.
var signatureEnd = lazyregexp.New(`^\s*(?:[){]|where\b)`)

// functionAbove looks upwards for the head of a function that is indented less
// than limit. Without one the index is negative.
func functionAbove(name string, lines [][]byte, index, limit int) (int, string) {
	for ; index >= 0 && limit > 0; index-- {
		line := bytes.TrimRight(lines[index], "\r\n")
		if len(bytes.TrimSpace(line)) == 0 || indentation(line) >= limit {
			continue
		}
		if found := functionName(name, lines, index); found != "" {
			return index, found
		}
		limit = indentation(line)
		if signatureEnd.MatchString(string(line)) {
			limit++
		} else if limit == 0 && line[0] != '}' {
			break
		}
	}
	return -1, ""
}

// enclosingFunction names the function around a line, or the one that starts
// there.
func enclosingFunction(name string, lines [][]byte, index int) string {
	if index < 0 || index >= len(lines) {
		return ""
	}
	_, found := functionAbove(name, lines, index, indentation(lines[index])+1)
	return found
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
		if pieces := newFunctions(name, newBody); !oldFound && newFound && len(pieces) > 1 {
			// A tested function must not hide an untested one of the same new file.
			oldFound, modified, found = true, true, pieces
		}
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
			code := part.Lines - noiseOf(name, body).count(0, part.Lines)
			if newFound {
				part.End = countLines(newBody)
			}
			part.OldStart, part.OldEnd = 1, countLines(oldBody)
			part.Several = !oldFound && severalFunctions(name, newBody, 1, part.End)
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
		oldNoise, newNoise := noiseOf(name, oldBody), noiseOf(name, newBody)
		oldUnread, newUnread := unreadLines(name, oldBody), unreadLines(name, newBody)
		inString := func(lines []bool, start, size int) bool {
			from := lineIndex(start, size)
			return size > 0 && slices.Contains(lines[from:from+size], true)
		}
		inTests := func(one hunk) bool {
			return slices.ContainsFunc(tests, func(module lineRange) bool { return one.newStart >= module.from && one.newStart <= module.to })
		}
		codeLines := func(one hunk) int {
			size := one.newSize
			if size == 0 {
				size = one.oldSize
			}
			lines.total += size
			removed := oldLines[lineIndex(one.oldStart, one.oldSize):][:one.oldSize]
			added := newLines[lineIndex(one.newStart, one.newSize):][:one.newSize]
			without := func(before, after noise) int {
				gone := one.oldSize - before.count(lineIndex(one.oldStart, one.oldSize), one.oldSize)
				if one.newSize == 0 {
					return gone
				}
				if code := size - after.count(lineIndex(one.newStart, one.newSize), one.newSize); code > 0 || gone == 0 {
					return code
				}
				return size
			}
			switch {
			case inString(newStrings, one.newStart, one.newSize), inString(oldStrings, one.oldStart, one.oldSize):
				// White space and comment signs are content there.
				return without(oldUnread, newUnread)
			case sameLayoutFree(name, removed, added), sameLayoutFree(name, withoutListTypes(name, removed), withoutListTypes(name, added)):
				return 0
			}
			return without(oldNoise, newNoise)
		}
		separated := separateAdditions(outsideOf(tests, separateFunctions(name, found, oldLines, newLines)), oldLines, newLines, newStrings)
		for _, group := range groupRenamed(name, oldLines, newLines, slices.DeleteFunc(separated, inTests)) {
			code := 0
			var ranges []challenge.Lines
			for _, one := range group {
				code += codeLines(one)
				start, oldStart := lineIndex(one.newStart, one.newSize)+1, lineIndex(one.oldStart, one.oldSize)+1
				ranges = append(ranges, challenge.Lines{Start: start, End: start + one.newSize - 1, OldStart: oldStart, OldEnd: oldStart + one.oldSize - 1})
			}
			if code == 0 {
				continue
			}
			lines.code += code
			part := challenge.Part{Path: name, Kind: challenge.PartHunk, Lines: code, State: challenge.NotTried,
				Start: ranges[0].Start, End: ranges[0].End, OldStart: ranges[0].OldStart, OldEnd: ranges[0].OldEnd}
			if more := ranges[1:]; len(more) > 0 {
				part.With = &more
			}
			if part.End >= part.Start {
				part.Function = enclosingFunction(name, newLines, part.Start-1)
			} else {
				part.Function = enclosingFunction(name, oldLines, part.OldStart-1)
			}
			if first := newOutline(name, newLines).startsWith(part.Start-1, part.End); first != "" {
				part.Function = first
			}
			part.Several = part.OldEnd < part.OldStart && severalFunctions(name, newBody, part.Start, part.End)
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

// severalFunctions reports whether more than one Go function starts in the lines.
func severalFunctions(name string, body []byte, from, to int) bool {
	if path.Ext(name) != ".go" || !isText(body) {
		return false
	}
	lines, count := splitLines(body), 0
	for index := from - 1; index < min(to, len(lines)); index++ {
		if functionName(name, lines, index) != "" {
			count++
		}
	}
	return count > 1
}

// newFunctions cuts a new file into its functions and types where they can be
// taken back alone. Go has switches for that, and in other compiled languages the
// rest rarely builds without a part.
func newFunctions(name string, body []byte) []hunk {
	if kind := language(name); kind != "python" && kind != "script" || !isText(body) {
		return nil
	}
	lines := splitLines(body)
	if len(lines) == 0 {
		return nil
	}
	return separateFunctions(name, []hunk{{newStart: 1, newSize: len(lines)}}, nil, lines)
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
func separateAdditions(found []hunk, before, lines [][]byte, inString []bool) []hunk {
	blank := func(index int) bool {
		return len(bytes.TrimSpace(lines[index])) == 0 && (index >= len(inString) || !inString[index])
	}
	var result []hunk
	for position, one := range found {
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
			// Two functions can end alike, and then Git takes the end of the new one
			// for that of the old one. The unchanged lines move to where they were.
			unchanged := len(lines)
			if position+1 < len(found) {
				unchanged = lineIndex(found[position+1].newStart, found[position+1].newSize)
			}
			shift := min(cut-first-1, unchanged-last)
			for shift > 0 && !slices.EqualFunc(lines[cut-shift:cut], lines[last:last+shift], bytes.Equal) {
				shift--
			}
			changed := hunk{oldStart: one.oldStart, oldSize: one.oldSize, newStart: one.newStart, newSize: cut - first - shift}
			// The old lines end where the new code was added.
			added := hunk{oldStart: one.oldStart + one.oldSize - 1 + shift, newStart: cut + 1, newSize: last - cut + shift}
			if standsAlone(lines[cut:last+shift], lines[first]) &&
				openBrackets(before[one.oldStart-1:one.oldStart-1+one.oldSize]) == openBrackets(lines[first:cut-shift]) {
				result = append(result, changed, added)
				continue
			}
			result = append(result, one)
			continue
		}
		if cut = last - one.oldSize - 1; cut >= first && blank(cut) {
			added := hunk{oldStart: one.oldStart - 1, newStart: one.newStart, newSize: cut + 1 - first}
			changed := hunk{oldStart: one.oldStart, oldSize: one.oldSize, newStart: cut + 2, newSize: one.oldSize}
			if standsAlone(lines[first:cut+1], lines[cut+1]) &&
				openBrackets(before[one.oldStart-1:one.oldStart-1+one.oldSize]) == openBrackets(lines[cut+1:last]) {
				result = append(result, added, changed)
				continue
			}
		}
		result = append(result, one)
	}
	return result
}

// openBrackets counts the brackets that lines open and do not close.
func openBrackets(lines [][]byte) int {
	open := 0
	for _, letter := range bytes.Join(lines, nil) {
		switch letter {
		case '(', '[', '{':
			open++
		case ')', ']', '}':
			open--
		}
	}
	return open
}

// outsideOf cuts every run of changed lines at the borders of the test modules.
// The old lines stay with the first piece.
func outsideOf(tests []lineRange, found []hunk) []hunk {
	var result []hunk
	for _, one := range found {
		for _, module := range tests {
			for _, border := range []int{module.from, module.to + 1} {
				if one.newSize == 0 || border <= one.newStart || border >= one.newStart+one.newSize {
					continue
				}
				first, old := one, one.oldStart
				if one.oldSize > 0 {
					old += one.oldSize - 1
				}
				first.newSize = border - one.newStart
				result = append(result, first)
				one = hunk{oldStart: old, newStart: border, newSize: one.newSize - first.newSize}
			}
		}
		result = append(result, one)
	}
	return result
}

// standsAlone reports whether added lines can go without breaking what stays:
// they are no deeper than the changed line beside them, and they close every
// bracket they open.
func standsAlone(added [][]byte, beside []byte) bool {
	started, open := false, 0
	for _, line := range added {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if !started && indentation(line) > indentation(beside) {
			return false
		}
		started = true
		for _, letter := range line {
			switch letter {
			case '(', '[', '{':
				open++
			case ')', ']', '}':
				open--
			}
			if open < 0 {
				return false
			}
		}
	}
	return open == 0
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

// without returns the new content of a file with one hunk taken back, or with one
// Go function that does nothing.
func (versions *versions) without(part challenge.Part) ([]byte, error) {
	oldBody, _, err := versions.read("old", part.Path)
	if err != nil {
		return nil, err
	}
	newBody, _, err := versions.read("new", part.Path)
	if err != nil {
		return nil, err
	}
	if part.Kind == challenge.PartFunction {
		file, err := parseGo(part.Path, newBody)
		if err != nil {
			return nil, err
		}
		edits := goEdits{file: file}
		for _, one := range file.functions {
			if file.lines(one.node.Pos(), one.node.End()).from == part.Start && one.node.Body != nil {
				edits.empty(one)
			}
		}
		return []byte(edits.apply()), nil
	}
	oldLines, newLines := splitLines(oldBody), splitLines(newBody)
	var text [][]byte
	end := 0
	for _, one := range part.Ranges() {
		if one.OldEnd > len(oldLines) || one.End > len(newLines) || one.Start <= end || one.OldStart < 1 {
			return nil, errors.New("a changed file has other lines than its comparison")
		}
		text = append(append(text, newLines[end:one.Start-1]...), oldLines[one.OldStart-1:one.OldEnd]...)
		end = one.End
	}
	return bytes.Join(append(text, newLines[end:]...), nil), nil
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
