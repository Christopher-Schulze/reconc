package challengerun

import (
	"go/ast"
	"go/token"
	"path"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
)

// unreadLines finds the lines that no running program reads, so no test can notice
// them: declarations without a name in Go, docstrings and imports for a type checker
// in Python, types in TypeScript.
func unreadLines(name string, body []byte) noise {
	unread := make(noise, countLines(body))
	mark := func(from, to int) {
		for index := from; index <= min(to, len(unread)-1); index++ {
			unread[index] = true
		}
	}
	switch extension := path.Ext(name); {
	case extension == ".go":
		if file, err := parseGo(name, body); err == nil {
			for _, one := range file.nameless() {
				mark(one.from-1, one.to-1)
			}
		}
	case extension == ".pyi" || slices.ContainsFunc([]string{".d.ts", ".d.mts", ".d.cts"}, func(end string) bool { return strings.HasSuffix(name, end) }):
		mark(0, len(unread)-1)
	case extension == ".py":
		pythonTexts(string(body), mark)
		pythonTypeImports(name, body, mark)
	case slices.Contains([]string{".ts", ".tsx", ".mts", ".cts"}, extension):
		scriptTypes(name, body, mark)
	}
	return unread
}

// nameless finds the declarations with the name _. Nothing can use them, so only
// the compiler reads them, for example to check that a type has the methods of an
// interface. A value that calls something has an effect and is left out.
func (file *goFile) nameless() []lineRange {
	kinds := map[string]bool{"new": true}
	for _, declaration := range file.tree.Decls {
		if general, ok := declaration.(*ast.GenDecl); ok && general.Tok == token.TYPE {
			for _, name := range declaredNames(general) {
				kinds[name] = true
			}
		}
	}
	silent := func(kind token.Token, spec ast.Spec) bool {
		switch spec := spec.(type) {
		case *ast.TypeSpec:
			return spec.Name.Name == "_"
		case *ast.ValueSpec:
			return !slices.ContainsFunc(spec.Names, func(name *ast.Ident) bool { return name.Name != "_" }) &&
				(kind == token.CONST || !slices.ContainsFunc(spec.Values, func(value ast.Expr) bool { return hasEffect(value, kinds) }))
		}
		return false
	}
	var found []lineRange
	for _, declaration := range file.tree.Decls {
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			if declaration.Name.Name == "_" {
				found = append(found, file.lines(declaration.Pos(), declaration.End()))
			}
		case *ast.GenDecl:
			if len(declaration.Specs) > 0 && !slices.ContainsFunc(declaration.Specs, func(spec ast.Spec) bool { return !silent(declaration.Tok, spec) }) {
				found = append(found, file.lines(declaration.Pos(), declaration.End()))
				continue
			}
			if declaration.Tok == token.CONST {
				// There it counts for iota.
				continue
			}
			for _, spec := range declaration.Specs {
				if silent(declaration.Tok, spec) {
					found = append(found, file.lines(spec.Pos(), spec.End()))
				}
			}
		}
	}
	return found
}

// hasEffect reports whether a value does something: it receives, or it calls what
// is not surely a type. kinds are the types that the file declares.
func hasEffect(value ast.Expr, kinds map[string]bool) bool {
	found := false
	ast.Inspect(value, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.UnaryExpr:
			found = found || node.Op == token.ARROW
		case *ast.CallExpr:
			called := ast.Unparen(node.Fun)
			_, pointer := called.(*ast.StarExpr)
			name, plain := called.(*ast.Ident)
			found = found || !pointer && !(plain && kinds[name.Name])
		}
		return !found
	})
	return found
}

func isWord(letter byte) bool {
	return letter == '_' || letter == '$' || letter >= '0' && letter <= '9' || letter >= 'A' && letter <= 'Z' || letter >= 'a' && letter <= 'z' || letter >= 0x80
}

// pythonTexts finds the statements that are nothing but a string: docstrings, and
// strings that serve as comments.
func pythonTexts(text string, mark func(from, to int)) {
	line, depth, fresh := 0, 0, true
	for at := 0; at < len(text); {
		switch letter := text[at]; {
		case letter == '\n':
			line, at, fresh = line+1, at+1, depth == 0
		case letter == '\\' && at+1 < len(text) && text[at+1] == '\n':
			line, at = line+1, at+2
		case letter == ' ' || letter == '\t' || letter == '\r' || letter == '\f':
			at++
		case letter == '#':
			for at < len(text) && text[at] != '\n' {
				at++
			}
		case letter == '"' || letter == '\'' || isWord(letter):
			start := at
			for at < len(text) && isWord(text[at]) {
				at++
			}
			prefix := strings.ToLower(text[start:at])
			if at == len(text) || text[at] != '"' && text[at] != '\'' || len(prefix) > 2 {
				fresh = false
				continue
			}
			quote, first := text[at:at+1], line
			if triple := strings.Repeat(quote, 3); strings.HasPrefix(text[at:], triple) {
				quote = triple
			}
			for at += len(quote); at < len(text) && !strings.HasPrefix(text[at:], quote) && (len(quote) == 3 || text[at] != '\n'); at++ {
				if text[at] == '\\' {
					at++
				}
				if at < len(text) && text[at] == '\n' {
					line++
				}
			}
			if at >= len(text) {
				return
			}
			at = min(at+len(quote), len(text))
			rest, _, _ := strings.Cut(text[at:], "\n")
			rest = strings.TrimSpace(rest)
			if fresh && slices.Contains([]string{"", "r", "u"}, prefix) && (rest == "" || rest[0] == '#') {
				mark(first, line)
			}
			fresh = false
		default:
			if strings.IndexByte("([{", letter) >= 0 {
				depth++
			} else if strings.IndexByte(")]}", letter) >= 0 {
				depth = max(0, depth-1)
			}
			at, fresh = at+1, false
		}
	}
}

var typeChecking = lazyregexp.New(`^\s*if (?:\w+\.)?TYPE_CHECKING\s*:\s*(?:#.*)?$`)

// pythonTypeImports finds the blocks that only a type checker runs.
func pythonTypeImports(name string, body []byte, mark func(from, to int)) {
	lines, inString := splitLines(body), linesInStrings(name, body)
	for index := 0; index < len(lines); index++ {
		if inString[index] || !typeChecking.MatchString(strings.TrimRight(string(lines[index]), "\r\n")) {
			continue
		}
		last := index
		for next := index + 1; next < len(lines); next++ {
			if strings.TrimSpace(string(lines[next])) == "" {
				continue
			}
			if indentation(lines[next]) <= indentation(lines[index]) {
				break
			}
			last = next
		}
		mark(index, last)
		index = last
	}
}

var (
	scriptType      = lazyregexp.New(`^(?:export\s+)?(?:default\s+)?(?:declare\s+(?:global|module|namespace|const|let|var|function|class|abstract|enum|type|interface)\b|type\s+[\w$]+\s*[<=]|interface\s+[\w$]+)|^(?:import|export)\s+type\b\s*(?:[{*]|[\w$]+\s+from\b)`)
	scriptInterface = lazyregexp.New(`^(?:export\s+)?(?:default\s+)?(?:declare\s+)?interface\s`)
	// Between these a type goes on in the next line.
	typeGoesOn   = lazyregexp.New(`(?:[=|&,?:<(\[{.]|=>|\b(?:extends|keyof|typeof|infer|readonly|is|in|from|type|asserts|declare))$`)
	typeContinue = lazyregexp.New(`^(?:[=|&,?:.)\]}>]|(?:extends|from|is)\b)`)
)

// scriptTypes finds the outermost declarations of TypeScript that leave nothing in
// the program.
func scriptTypes(name string, body []byte, mark func(from, to int)) {
	lines := splitLines(body)
	o := newOutline(name, lines)
	for index := 0; index < len(lines); index++ {
		if o.text[index] || o.silent(index) || !scriptType.MatchString(string(lines[index])) {
			continue
		}
		if before := o.before[index]; before >= 0 && continuing.MatchString(o.code(before)) {
			continue
		}
		if last := typeEnd(lines, index, scriptInterface.MatchString(string(lines[index]))); last >= 0 {
			mark(index, last)
			index = last
		}
	}
}

// typeEnd returns the last line of the type that starts at a line, or -1 if it has
// no clear end. braced is true if it ends with its closing bracket.
func typeEnd(lines [][]byte, first int, braced bool) int {
	depth := 0
	code := make([]string, len(lines)-first)
	comment, quote := false, byte(0)
	for index := first; index < len(lines); index++ {
		line, kept := strings.TrimRight(string(lines[index]), "\r\n"), strings.Builder{}
		for at := 0; at < len(line); at++ {
			rest := line[at:]
			switch letter := line[at]; {
			case comment:
				if strings.HasPrefix(rest, "*/") {
					comment = false
					at++
				}
			case quote != 0:
				if letter == '\\' {
					at++
				} else if letter == quote {
					quote = 0
				}
			case strings.HasPrefix(rest, "//"):
				at = len(line)
			case strings.HasPrefix(rest, "/*"):
				comment = true
				at++
			case letter == '"' || letter == '\'' || letter == '`':
				quote = letter
				kept.WriteString("''")
			case strings.HasPrefix(rest, "=>"):
				kept.WriteString("=>")
				at++
			default:
				kept.WriteByte(letter)
				switch letter {
				case '(', '[', '{', '<':
					depth++
				case ')', ']', '}', '>':
					depth--
				}
				if depth < 0 {
					return -1
				}
				if depth == 0 && (letter == ';' || braced && letter == '}') {
					if tail := strings.TrimSpace(strings.TrimLeft(line[at+1:], "; \t")); tail != "" && !strings.HasPrefix(tail, "//") {
						return -1
					}
					return index
				}
			}
		}
		if quote != '`' {
			quote = 0
		}
		code[index-first] = strings.TrimSpace(kept.String())
		if comment || quote != 0 || depth > 0 || braced || code[index-first] == "" || typeGoesOn.MatchString(code[index-first]) {
			continue
		}
		next := index + 1
		for next < len(lines) && (strings.TrimSpace(string(lines[next])) == "" || strings.HasPrefix(strings.TrimSpace(string(lines[next])), "//")) {
			next++
		}
		if next == len(lines) || !typeContinue.MatchString(strings.TrimSpace(string(lines[next]))) {
			return index
		}
	}
	return -1
}
