package challengerun

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
	"reconc.dev/reconc/internal/testresult"
)

// movedLines follows the places in an earlier diagnostic to where they stand now. A line
// that the change left alone has exactly one place in the new file. It never erases a
// number: a place whose file is not certain, whose line the change edited, or that has an
// equal line beside the change keeps the one it has.
type movedLines struct {
	files map[string]*movedFile
	// known are all files of the checkout by their base name.
	known map[string][]string
	// start is the directory from which the runner names files, or "" if that is not
	// certain.
	start string
}

// movedFile holds the present line of each old one, or 0 where the change edited it or
// nobody can tell which of several equal lines it is.
type movedFile struct{ lines []int }

// place is a file with a line, as Go, Python and the JavaScript runners write it.
var place = lazyregexp.New(`((?:<checkout>/|<real checkout>/)?[^\s"'` + "`" + `(){}\[\]<>,;:=]*[^\s"'` + "`" + `(){}\[\]<>,;:=/]\.[A-Za-z]\w*)(:|", line )(\d+)`)

func newMovedLines(ctx context.Context, versions *versions, known []string, start string) (*movedLines, error) {
	hunks, err := versions.hunks(ctx)
	if err != nil {
		return nil, err
	}
	moved := &movedLines{files: map[string]*movedFile{}, known: map[string][]string{}, start: start}
	for name, found := range hunks {
		before, _, err := versions.read("old", name)
		if err != nil {
			return nil, err
		}
		now, _, err := versions.read("new", name)
		if err != nil {
			return nil, err
		}
		moved.files[name] = followLines(splitLines(before), splitLines(now), found)
	}
	for _, name := range append(slices.Clone(known), versions.paths...) {
		base := path.Base(name)
		if !slices.Contains(moved.known[base], name) {
			moved.known[base] = append(moved.known[base], name)
		}
	}
	return moved, nil
}

// findMovedLines reads the change and the names of all files once.
func (c *comparison) findMovedLines(ctx context.Context, versions *versions) (*movedLines, error) {
	listed, err := git(ctx, c.checkout, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	// pytest names files from the directory it starts in.
	start := ""
	if c.python() && !changesDirectory.MatchString(c.report.Command) {
		start = path.Join(".", c.below)
	}
	return newMovedLines(ctx, versions, strings.FieldsFunc(listed, func(char rune) bool { return char == 0 }), start)
}

var changesDirectory = lazyregexp.New(`(?:^|[\s;&|(])(?:cd|pushd)\s|--(?:prefix|directory|rootdir|project|cwd)\b|\s-C\s`)

// followLines finds the present place of every old line. Git matches equal text, and in a
// file with many equal lines it can take one for its twin. Lines that occur once in both
// versions are certain and divide the file. Between two of them the others are certain
// only if nothing changed there.
func followLines(before, now [][]byte, hunks []hunk) *movedFile {
	places := make([]int, len(before)+1)
	shift := 0
	next := 0
	for old := 1; old <= len(before); old++ {
		for next < len(hunks) && old > hunks[next].oldStart+max(hunks[next].oldSize, 1)-1 {
			shift += hunks[next].newSize - hunks[next].oldSize
			next++
		}
		if next < len(hunks) && hunks[next].oldSize > 0 && old >= hunks[next].oldStart {
			continue
		}
		places[old] = old + shift
	}
	count := func(lines [][]byte) map[string]int {
		counts := make(map[string]int, len(lines))
		for _, line := range lines {
			counts[string(line)]++
		}
		return counts
	}
	allBefore, allNow := count(before), count(now)
	last, lastNow := 0, 0
	for old := 1; old <= len(before)+1; old++ {
		here := len(now) + 1
		if old <= len(before) {
			text := before[old-1]
			if here = places[old]; here == 0 || allBefore[string(text)] != 1 || allNow[string(text)] != 1 {
				continue
			}
		}
		if old-last != here-lastNow || slices.Contains(places[last+1:old], 0) {
			clear(places[last+1 : old])
		}
		last, lastNow = old, here
	}
	return &movedFile{lines: places}
}

// line returns where an old line stands now, and false if that is not certain.
func (file *movedFile) line(old int) (int, bool) {
	if old < 1 || old >= len(file.lines) || file.lines[old] == 0 {
		return 0, false
	}
	return file.lines[old], true
}

// file returns the changed file that a runner means, or nil if it is not changed or not
// certain. id names the test.
func (moved *movedLines) file(name, id string) *movedFile {
	for _, root := range []string{"<checkout>/", "<real checkout>/"} {
		if inside, found := strings.CutPrefix(name, root); found {
			return moved.files[path.Clean(inside)]
		}
	}
	name = path.Clean(name)
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "..") {
		return nil
	}
	var candidates []string
	for _, known := range moved.known[path.Base(name)] {
		if known == name || strings.HasSuffix(known, "/"+name) {
			candidates = append(candidates, known)
		}
	}
	if strings.HasSuffix(name, "_test.go") && !strings.Contains(name, "/") {
		// Go prints the base name, and a test file belongs to the package of its test.
		pkg, _, _ := strings.Cut(id, "::")
		best := ""
		for _, candidate := range candidates {
			directory := path.Dir(candidate)
			if directory != "." && (pkg == directory || strings.HasSuffix(pkg, "/"+directory)) && len(candidate) > len(best) {
				best = candidate
			}
		}
		if best == "" && slices.Contains(candidates, name) {
			best = name
		}
		if best == "" {
			return nil
		}
		return moved.files[best]
	}
	if named := path.Join(moved.start, name); moved.start != "" && slices.Contains(candidates, named) {
		return moved.files[named]
	}
	if len(candidates) != 1 {
		return nil
	}
	return moved.files[candidates[0]]
}

// follow translates one text of an earlier run and counts the lines that moved. A line
// that the text names twice counts once.
func (moved *movedLines) follow(text, id string) (string, int) {
	if len(moved.files) == 0 || text == "" {
		return text, 0
	}
	type spot struct {
		file *movedFile
		line int
	}
	seen := map[spot]struct{}{}
	followed := place.ReplaceAllStringFunc(text, func(match string) string {
		parts := place.FindStringSubmatch(match)
		file := moved.file(parts[1], id)
		old, err := strconv.Atoi(parts[3])
		if file == nil || err != nil {
			return match
		}
		now, known := file.line(old)
		if !known {
			return match
		}
		if now != old {
			seen[spot{file, old}] = struct{}{}
		}
		return parts[1] + parts[2] + strconv.Itoa(now)
	})
	return followed, len(seen)
}

// followReport translates every text of an earlier run that is compared with a present one.
func (moved *movedLines) followReport(report *testresult.Report) {
	for id, item := range report.Cases {
		if text, count := moved.follow(item.Diagnostic, id); text != item.Diagnostic {
			item.Written, item.Diagnostic, item.Moved = item.Diagnostic, text, count
		}
		item.Log, _ = moved.follow(item.Log, id)
		item.Around, _ = moved.follow(item.Around, id)
		report.Cases[id] = item
	}
	for id, text := range report.Parents {
		report.Parents[id], _ = moved.follow(text, id)
	}
}
