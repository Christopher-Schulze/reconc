package challengerun

import (
	"bytes"
	"go/scanner"
	"go/token"
	"path"
	"slices"
	"strings"

	"reconc.dev/reconc/internal/lazyregexp"
)

// Comments that start a line, by file extension.
var (
	slashComments     = []string{".c", ".cc", ".cpp", ".cs", ".cts", ".cxx", ".dart", ".go", ".groovy", ".h", ".hpp", ".java", ".js", ".jsx", ".kt", ".kts", ".m", ".mjs", ".mts", ".php", ".rs", ".scala", ".swift", ".ts", ".tsx", ".cjs", ".zig"}
	hashComments      = []string{".bash", ".ex", ".exs", ".pl", ".pm", ".py", ".rb", ".sh", ".zsh"}
	dashComments      = []string{".elm", ".hs", ".lua", ".sql"}
	semicolonComments = []string{".asm", ".clj", ".el", ".lisp", ".scm"}
	// Indentation is syntax in these languages.
	indented = []string{".coffee", ".elm", ".fs", ".fsi", ".fsx", ".haml", ".hs", ".nim", ".pug", ".py", ".sass", ".slim", ".styl", ".yaml", ".yml"}
)

// White space between words has no meaning in these files and in those with
// comments. Elsewhere it can be data, such as the tab of a table.
var freeLayout = slices.Concat(slashComments, hashComments, dashComments, semicolonComments, indented,
	[]string{".css", ".json", ".less", ".scss"})

// A slash can start a regular expression in these languages.
var slashExpressions = append([]string{".pl", ".pm", ".rb"}, backtickStrings...)

// Comments that a compiler or a tool obeys.
var directives = []string{"//go:", "//export ", "// +build", "//line ", "/*line ", "#!", "#[", "# -*-", "# coding"}

// noise tells for every line of a file whether no test can notice it: blank lines,
// full-line comments, and what no running program reads.
type noise []bool

func noiseOf(name string, body []byte) noise {
	extension := path.Ext(name)
	noComments := extension == ".go" && bytes.Contains(body, []byte("import \"C\""))
	silent, inside := unreadLines(name, body), false
	for index, raw := range splitLines(body) {
		line := strings.TrimSpace(string(raw))
		silent[index] = silent[index] || line == ""
		if !noComments {
			comment := false
			comment, inside = commentLine(extension, line, inside)
			silent[index] = silent[index] || comment
		}
	}
	return silent
}

// count counts the silent lines in a range that starts at an index.
func (silent noise) count(from, size int) int {
	count := 0
	for index := from; index < min(from+size, len(silent)); index++ {
		if silent[index] {
			count++
		}
	}
	return count
}

// Languages in which a string between backticks spans lines. Go has a scanner
// of its own.
var backtickStrings = []string{".cjs", ".cts", ".js", ".jsx", ".mjs", ".mts", ".ts", ".tsx"}

var (
	quotedBacktick = lazyregexp.New("'`'|\"`\"|\\\\`")
	hereDocument   = lazyregexp.New(`(?:^|[^<])<<[-~]?\s*["']?([A-Za-z_]\w*)["']?`)
)

// linesInStrings tells for every line whether it starts inside of a string.
// White space and comment signs are content there.
func linesInStrings(name string, body []byte) []bool {
	lines := splitLines(body)
	inside := make([]bool, len(lines))
	mark := func(from, to int) {
		for index := from; index <= to && index < len(inside); index++ {
			inside[index] = true
		}
	}
	extension := path.Ext(name)
	switch {
	case extension == ".go":
		var scan scanner.Scanner
		set := token.NewFileSet()
		file := set.AddFile(name, -1, len(body))
		scan.Init(file, body, func(token.Position, string) {}, 0)
		for {
			at, kind, text := scan.Scan()
			if kind == token.EOF {
				return inside
			}
			if kind == token.STRING {
				if height := strings.Count(text, "\n"); height > 0 {
					first := file.Position(at).Line
					mark(first, first-1+height)
				}
			}
		}
	case slices.Contains(backtickStrings, extension):
		open := false
		for index, raw := range lines {
			inside[index] = open
			if bytes.Count(quotedBacktick.ReplaceAll(raw, nil), []byte("`"))%2 == 1 {
				open = !open
			}
		}
	case extension == ".py":
		pythonStrings(string(body), mark)
	default:
		end, quote := "", byte(0)
		documents := slices.Contains([]string{".sh", ".bash", ".zsh", ".rb", ".pl", ".php"}, extension)
		for index, raw := range lines {
			if end != "" {
				inside[index] = true
				if strings.TrimSpace(string(raw)) == end {
					end = ""
				}
				continue
			}
			inside[index] = quote != 0
			if match := hereDocument.FindSubmatch(raw); documents && quote == 0 && match != nil {
				end = string(match[1])
				continue
			}
			quote = quoteAfter(extension, raw, quote)
		}
	}
	return inside
}

// Languages in which a single quote starts a string of any length.
var singleQuotes = []string{".bash", ".ex", ".exs", ".lua", ".php", ".pl", ".pm", ".rb", ".sh", ".sql", ".zsh"}

// quoteAfter returns the quote that is still open at the end of a line, or zero.
func quoteAfter(extension string, line []byte, quote byte) byte {
	for at := 0; at < len(line); at++ {
		rest := string(line[at:min(at+4, len(line))])
		switch letter := line[at]; {
		case letter == '\\':
			at++
		case quote != 0:
			if letter == quote {
				quote = 0
			}
		case letter == '"', letter == '\'' && slices.Contains(singleQuotes, extension):
			quote = letter
		case strings.HasPrefix(rest, "'\"'"):
			at += 2
		case slices.Contains(slashComments, extension) && strings.HasPrefix(rest, "//"),
			slices.Contains(dashComments, extension) && strings.HasPrefix(rest, "--"),
			slices.Contains(semicolonComments, extension) && letter == ';',
			slices.Contains(hashComments, extension) && letter == '#' && (at == 0 || line[at-1] == ' ' || line[at-1] == '\t'):
			return 0
		}
	}
	return quote
}

// pythonStrings finds the triple-quoted strings.
func pythonStrings(text string, mark func(from, to int)) {
	line := 0
	for at := 0; at < len(text); at++ {
		switch text[at] {
		case '\n':
			line++
		case '#':
			for at+1 < len(text) && text[at+1] != '\n' {
				at++
			}
		case '"', '\'':
			quote := text[at : at+1]
			if triple := strings.Repeat(quote, 3); strings.HasPrefix(text[at:], triple) {
				quote = triple
			}
			first := line
			for at += len(quote); at < len(text) && !strings.HasPrefix(text[at:], quote); at++ {
				if text[at] == '\\' {
					at++
				}
				if at < len(text) && text[at] == '\n' {
					line++
					if len(quote) == 1 {
						break
					}
				}
			}
			if len(quote) == 3 {
				mark(first+1, line)
				at += 2
			}
		}
	}
}

// commentLine reports whether a line is nothing but a comment, and whether a
// block comment continues after it.
func commentLine(extension, line string, inside bool) (comment, continues bool) {
	slashes := slices.Contains(slashComments, extension)
	if !inside {
		if slices.ContainsFunc(directives, func(directive string) bool { return strings.HasPrefix(line, directive) }) {
			return false, false
		}
		switch {
		case slashes && strings.HasPrefix(line, "//"),
			slices.Contains(hashComments, extension) && strings.HasPrefix(line, "#"),
			slices.Contains(dashComments, extension) && strings.HasPrefix(line, "--"),
			slices.Contains(semicolonComments, extension) && strings.HasPrefix(line, ";"):
			return true, false
		case !slashes || !strings.HasPrefix(line, "/*"):
			return false, false
		}
		line = line[2:]
	}
	_, rest, closed := strings.Cut(line, "*/")
	if !closed {
		return true, true
	}
	return strings.TrimSpace(rest) == "", false
}

// sameLayoutFree reports whether two groups of lines differ only in white
// space that has no meaning. Lines with quotes keep their inner white space.
func sameLayoutFree(name string, removed, added [][]byte) bool {
	if !slices.Contains(freeLayout, path.Ext(name)) {
		return false
	}
	kept := "\"'`"
	if slices.Contains(slashExpressions, path.Ext(name)) {
		kept += "/"
	}
	keepIndentation := slices.Contains(indented, path.Ext(name))
	plain := func(lines [][]byte) []string {
		var result []string
		for _, raw := range lines {
			line := strings.TrimRight(string(raw), " \t\r\n")
			if line == "" {
				continue
			}
			text := strings.TrimLeft(line, " \t")
			before := ""
			if keepIndentation {
				before = line[:len(line)-len(text)]
			}
			if !strings.ContainsAny(text, kept) {
				text = strings.Join(strings.Fields(text), " ")
			}
			result = append(result, before+text)
		}
		return result
	}
	return len(removed) > 0 && len(added) > 0 && slices.Equal(plain(removed), plain(added))
}
