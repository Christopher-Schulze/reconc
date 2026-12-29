package challengerun

import (
	"bytes"
	"path"
	"slices"
	"strings"
	"unicode"

	"reconc.dev/reconc/internal/lazyregexp"
)

// The rules read lines and not a syntax tree: they serve every language, and
// code that no parser accepts. Indentation shows what lies inside of what.
var (
	typeHead = lazyregexp.New(`^\s*(?:(?:export|default|declare|abstract|final|readonly|public|private|protected|static|unsafe|const|pub(?:\([^)]*\))?) )*(?:(?:class|module|interface|trait|enum|struct|union|mod|namespace|type)\s+|impl\b(?:<[^>]*>)?\s*)([\w$]+(?:::\w+)*(?:.* for \w+(?:::\w+)*)?)`)
	// declarationHeads start a value at the outermost level.
	declarationHeads = map[string]*lazyregexp.Pattern{
		".go":  lazyregexp.New(`^(?:const|var|type) (\w+|\()`),
		".py":  lazyregexp.New(`^(\w+(?:, *\w+)*)\s*(?::[^=]*)?=(?:[^=]|$)`),
		".rs":  lazyregexp.New(`^(?:pub(?:\([^)]*\))? )?(?:const|static(?: mut)?) (\w+)`),
		".js":  lazyregexp.New(`^(?:(?:export )?(?:declare )?(?:const|let|var)\s+([\w$]+|[{\[][^=]*)|(?:module\.)?exports\.([\w$]+)\s*=(?:[^=]|$))`),
		".rb":  lazyregexp.New(`^([A-Z]\w*)\s*=(?:[^=~]|$)`),
		".php": lazyregexp.New(`^const (\w+)`),
	}
	goGroup  = lazyregexp.New(`^(?:const|var|type) \($`)
	goMember = lazyregexp.New(`^\s*(\w+(?:, \w+)*)`)
	// closers end something that is open or continue it.
	closers      = lazyregexp.New(`^\s*(?:[)}\]]|end(?:$|[.;)]| if\b)|(?:else|elif|elsif|except|finally|rescue|ensure|when|catch)\b)`)
	continuing   = lazyregexp.New(`[,(\[\\=+]$`)
	trailingNote = lazyregexp.New(`\s(?://|#).*$`)
)

// outline knows the lines of one version that are no code.
type outline struct {
	name  string
	lines [][]byte
	// text lines start inside of a string, comment lines hold nothing else, and
	// block lines continue a comment from the line above.
	text, comment, block []bool
	// before is the last line of code above each line, around the last one of
	// those that is indented less. Both are -1 without such a line.
	before, around []int
}

func newOutline(name string, lines [][]byte) outline {
	o := outline{name: name, lines: lines, text: linesInStrings(name, bytes.Join(lines, nil)), comment: make([]bool, len(lines)), block: make([]bool, len(lines)), before: make([]int, len(lines)+1), around: make([]int, len(lines))}
	inside, last := false, -1
	for index, raw := range lines {
		o.before[index], o.around[index] = last, -1
		if o.text[index] {
			continue
		}
		o.block[index] = inside
		o.comment[index], inside = commentLine(path.Ext(name), strings.TrimSpace(string(raw)), inside)
		if !o.silent(index) {
			o.around[index] = o.above(index, indentation(raw))
			last = index
		}
	}
	o.before[len(lines)] = last
	return o
}

// silent lines are blank or comments.
func (o outline) silent(index int) bool {
	return !o.text[index] && (o.comment[index] || len(bytes.TrimSpace(o.lines[index])) == 0)
}

// code is a line without its end and without a comment behind it.
func (o outline) code(index int) string {
	return strings.TrimRight(trailingNote.ReplaceAllString(strings.TrimRight(string(o.lines[index]), "\r\n"), ""), " \t")
}

// above is the last line of code before index that is indented less, or -1.
func (o outline) above(index, indent int) int {
	for index = o.before[index]; index >= 0 && indentation(o.lines[index]) >= indent; index = o.around[index] {
	}
	return index
}

// container is the line that opens what a line with this indentation lies in.
func (o outline) container(index, indent int) string {
	if index = o.above(index, indent); index >= 0 {
		return strings.TrimSpace(o.code(index))
	}
	return ""
}

// unit is a function, a type or an outermost value. It starts at index with
// the comments and decorators above its head.
type unit struct {
	index, head, indent int
	// name includes the type around it, plain does not.
	name, plain string
}

// unitAt names what starts at a line. The name is empty if nothing does.
func (o outline) unitAt(index int) string {
	if o.silent(index) || o.text[index] {
		return ""
	}
	line, indent := o.code(index), indentation(o.lines[index])
	if closers.MatchString(line) {
		return ""
	}
	if indent == 0 {
		if before := o.before[index]; before >= 0 && continuing.MatchString(o.code(before)) {
			// Arguments and members can stand at the outermost level as well.
			return ""
		}
	}
	if found := functionName(o.name, o.lines, index); found != "" {
		return found
	}
	extension := path.Ext(o.name)
	if language(o.name) == "script" {
		extension = ".js"
	}
	head := declarationHeads[extension]
	if head == nil {
		return ""
	}
	if match := typeHead.FindStringSubmatch(line); match != nil {
		return match[1]
	}
	if indent > 0 {
		if extension != ".go" || !goGroup.MatchString(o.container(index, indent)) {
			return ""
		}
		head = goMember
	}
	if match := head.FindStringSubmatch(line); match != nil {
		return strings.TrimSpace(strings.Join(match[1:], ""))
	}
	return ""
}

// withAttached moves a start up to the comments, decorators and attributes
// that belong to the head.
func (o outline) withAttached(index, from int) int {
	indent, kind := indentation(o.lines[index]), language(o.name)
	marked := func(index int) bool {
		line := bytes.TrimSpace(o.lines[index])
		return (kind == "python" || kind == "script") && bytes.HasPrefix(line, []byte("@")) || bytes.HasPrefix(line, []byte("#[")) || bytes.HasPrefix(line, []byte("//"))
	}
	for index > from {
		start := index - 1
		switch {
		case o.text[start]:
			return index
		case o.comment[start]:
			for start > from && o.block[start] {
				start--
			}
		case !marked(start) && closers.MatchString(o.code(start)):
			// The end of a decorator with more than one line.
			for start--; start > from && (o.silent(start) || indentation(o.lines[start]) > indent); start-- {
			}
			if start < from || !marked(start) {
				return index
			}
		case !marked(start):
			return index
		}
		if indentation(o.lines[start]) != indent {
			return index
		}
		index = start
	}
	return index
}

// units finds what starts in a range of lines. What lies inside of a function
// of the range stays with it.
func (o outline) units(from, size int) []unit {
	var found []unit
	for index := from; index < from+size; index++ {
		plain := o.unitAt(index)
		if plain == "" {
			continue
		}
		indent := indentation(o.lines[index])
		if around, _ := functionAbove(o.name, o.lines, index-1, indent); around >= from {
			continue
		}
		one := unit{index: o.withAttached(index, from), head: index, indent: indent, name: plain, plain: plain}
		if match := typeHead.FindStringSubmatch(o.container(index, indent)); match != nil {
			one.name = match[1] + "." + plain
		}
		found = append(found, one)
	}
	return found
}

// startsWith names the function at the start of some lines.
func (o outline) startsWith(from, end int) string {
	if end <= from {
		return ""
	}
	for from < end && len(bytes.TrimSpace(o.lines[from])) == 0 {
		from++
	}
	if units := o.units(from, end-from); len(units) > 0 && units[0].index == from {
		return functionName(o.name, o.lines, units[0].head)
	}
	return ""
}

// besideStatement reports whether a unit follows a plain statement of the
// function around both. The statements of one function stay together.
func (o outline) besideStatement(one unit) bool {
	if around, _ := functionAbove(o.name, o.lines, one.head-1, one.indent); around < 0 {
		return false
	}
	before := o.before[one.index]
	limit := indentation(o.lines[before]) + 1
	if closers.MatchString(o.code(before)) {
		before--
	}
	sibling, _ := functionAbove(o.name, o.lines, before, limit)
	return sibling < 0 || indentation(o.lines[sibling]) != one.indent
}

// fits reports whether the old lines from oldAt on can follow what stands
// before the new unit, and the other way round. A cut that mixes levels breaks
// the syntax, and a program that does not start looks like a noticed change.
func fits(before, now outline, oldAt int, one unit) bool {
	next := oldAt
	for next < len(before.lines) && before.silent(next) {
		next++
	}
	if next == len(before.lines) {
		if last := len(before.lines) - 1; oldAt > last && last >= 0 && !bytes.HasSuffix(before.lines[last], []byte("\n")) {
			return false
		}
	} else if indent := indentation(before.lines[next]); before.text[next] || indent > one.indent || indent == one.indent && closers.MatchString(before.code(next)) {
		return false
	}
	if one.indent == 0 {
		return true
	}
	oldAround, newAround := before.container(oldAt, one.indent), now.container(one.index, one.indent)
	if oldAround != newAround {
		if !typeHead.MatchString(oldAround) || !typeHead.MatchString(newAround) {
			return false
		}
		// A type on one line has no room for a member.
		for _, end := range []string{":", "{", "end"} {
			if strings.HasSuffix(oldAround, end) != strings.HasSuffix(newAround, end) {
				return false
			}
		}
	}
	// Members of a literal need a comma between them.
	oldLast, newLast := before.before[oldAt], now.before[one.index]
	if oldLast < 0 || newLast < 0 || indentation(before.lines[oldLast]) < one.indent || indentation(now.lines[newLast]) < one.indent {
		return true
	}
	return strings.HasSuffix(before.code(oldLast), ",") == strings.HasSuffix(now.code(newLast), ",")
}

// separateFunctions cuts one run of changed lines before every function, type
// and outermost value in it. Short ones stand side by side, and the tested one
// would hide the change of its neighbor.
func separateFunctions(name string, found []hunk, before, lines [][]byte) []hunk {
	if declarationHeads[path.Ext(name)] == nil && language(name) != "script" {
		return found
	}
	old, now := newOutline(name, before), newOutline(name, lines)
	var result []hunk
	for _, one := range found {
		// Added Go functions are switched off one by one.
		if one.newSize == 0 || one.oldSize == 0 && path.Ext(name) == ".go" || one.oldSize > 0 && one.oldSize+one.newSize < 3 {
			result = append(result, one)
			continue
		}
		result = append(result, joinRenamed(old, now, separateUnits(old, now, one))...)
	}
	return result
}

func separateUnits(old, now outline, one hunk) []hunk {
	var result []hunk
	oldAt, newAt := lineIndex(one.oldStart, one.oldSize), one.newStart-1
	oldEnd, newEnd := oldAt+one.oldSize, newAt+one.newSize
	oldUnits, newUnits := old.units(oldAt, one.oldSize), now.units(newAt, one.newSize)
	cut := func(oldTo, newTo int) {
		part := hunk{oldStart: oldAt + 1, oldSize: oldTo - oldAt, newStart: newAt + 1, newSize: newTo - newAt}
		if part.oldSize == 0 {
			part.oldStart--
		}
		result = append(result, part)
		oldAt, newAt = oldTo, newTo
	}
	named := func(units []unit, name string) int {
		return slices.IndexFunc(units, func(one unit) bool { return one.name == name })
	}
	// added is the indentation of a new type. What it holds stays with it: a type
	// without its members can be no valid code.
	added := -1
	for index, next := range newUnits {
		if added >= 0 && next.indent > added {
			continue
		}
		added = -1
		known, oldTo, level := named(oldUnits, next.name), oldEnd, true
		if known < 0 && len(oldUnits) > 0 && named(newUnits[index:], oldUnits[0].name) < 0 {
			// It has another name now.
			known = 0
		}
		if known >= 0 {
			oldTo, level = oldUnits[known].index, oldUnits[known].indent == next.indent
			oldUnits = oldUnits[known+1:]
		} else {
			added = next.indent
			if last := now.before[next.index]; last >= 0 && indentation(now.lines[last]) < next.indent {
				// The first member stays with its type, which can have no other.
				continue
			}
			if len(oldUnits) > 0 {
				oldTo = oldUnits[0].index
			}
		}
		// Removed lines alone say nothing. They stay with what follows.
		says := false
		for line := newAt; line < next.index; line++ {
			says = says || !now.silent(line)
		}
		if says && level && !now.besideStatement(next) && fits(old, now, oldTo, next) {
			cut(oldTo, next.index)
		}
	}
	cut(oldEnd, newEnd)
	return result
}

// joinRenamed joins neighbors that only work together.
func joinRenamed(old, now outline, parts []hunk) []hunk {
	groups := renamedGroups(old, now, parts)
	var result []hunk
	for index, part := range parts {
		if index == 0 || groups[index] != groups[index-1] {
			result = append(result, part)
			continue
		}
		last := &result[len(result)-1]
		if last.oldSize == 0 && part.oldSize > 0 {
			last.oldStart++
		}
		last.oldSize, last.newSize = last.oldSize+part.oldSize, last.newSize+part.newSize
	}
	return result
}

// groupRenamed gives one group to neighbors that only work together, although
// other changes stand between them.
func groupRenamed(name string, before, lines [][]byte, parts []hunk) [][]hunk {
	var result [][]hunk
	old, now := newOutline(name, before), newOutline(name, lines)
	for from := 0; from < len(parts); {
		to := from + 1
		for to < len(parts) && lineIndex(parts[to-1].newStart, parts[to-1].newSize)+parts[to-1].newSize == lineIndex(parts[to].newStart, parts[to].newSize) &&
			lineIndex(parts[to-1].oldStart, parts[to-1].oldSize)+parts[to-1].oldSize == lineIndex(parts[to].oldStart, parts[to].oldSize) {
			to++
		}
		first := map[int]int{}
		for index, group := range renamedGroups(old, now, parts[from:to]) {
			if at, known := first[group]; known {
				result[at] = append(result[at], parts[from+index])
				continue
			}
			first[group] = len(result)
			result = append(result, []hunk{parts[from+index]})
		}
		from = to
	}
	return result
}

// renamedGroups numbers the parts. A unit that has another name now and the
// parts that use it have the same number: neither works without the other, so
// apart they give no answer or a wrong one.
func renamedGroups(old, now outline, parts []hunk) []int {
	groups := make([]int, len(parts))
	for index := range groups {
		groups[index] = index
	}
	if len(parts) < 2 {
		return groups
	}
	names := func(o outline) map[string]bool {
		all := map[string]bool{}
		for _, one := range o.units(0, len(o.lines)) {
			all[one.plain] = true
		}
		return all
	}
	oldNames, newNames := names(old), names(now)
	// only lists the names that one version lacks.
	only := func(o outline, start, size int, other map[string]bool) []string {
		var found []string
		for _, one := range o.units(lineIndex(start, size), size) {
			if !other[one.plain] {
				found = append(found, one.plain)
			}
		}
		return found
	}
	uses := func(o outline, start, size int) map[string]bool {
		words := map[string]bool{}
		for index := lineIndex(start, size); index < lineIndex(start, size)+size; index++ {
			if !o.silent(index) {
				for word := range strings.FieldsFuncSeq(string(o.lines[index]), func(letter rune) bool {
					return letter != '_' && !unicode.IsLetter(letter) && !unicode.IsDigit(letter)
				}) {
					words[word] = true
				}
			}
		}
		return words
	}
	var oldWords, newWords []map[string]bool
	for _, part := range parts {
		oldWords, newWords = append(oldWords, uses(old, part.oldStart, part.oldSize)), append(newWords, uses(now, part.newStart, part.newSize))
	}
	for index, part := range parts {
		gone := only(old, part.oldStart, part.oldSize, newNames)
		fresh := only(now, part.newStart, part.newSize, oldNames)
		for other := range parts {
			used := func(words map[string]bool) func(string) bool { return func(name string) bool { return words[name] } }
			if other != index && slices.ContainsFunc(gone, used(oldWords[other])) && slices.ContainsFunc(fresh, used(newWords[other])) {
				kept, gone := min(groups[index], groups[other]), max(groups[index], groups[other])
				for one := range groups {
					if groups[one] == gone {
						groups[one] = kept
					}
				}
			}
		}
	}
	return groups
}
