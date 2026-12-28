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

// Comments that a compiler or a tool obeys.
var directives = []string{"//go:", "//export ", "// +build", "//line ", "/*line ", "#!", "#[", "# -*-", "# coding"}

// countNoise counts blank lines and full-line comments in a range of a file.
func countNoise(name string, body []byte, from, size int) int {
	if size <= 0 {
		return 0
	}
	extension := path.Ext(name)
	noComments := extension == ".go" && bytes.Contains(body, []byte("import \"C\""))
	noise, inside := 0, false
	for index, raw := range splitLines(body) {
		if index >= from+size {
			break
		}
		line := strings.TrimSpace(string(raw))
		silent := line == ""
		if !noComments {
			comment := false
			comment, inside = commentLine(extension, line, inside)
			silent = silent || comment
		}
		if silent && index >= from {
			noise++
		}
	}
	return noise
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
	case slices.Contains([]string{".sh", ".bash", ".zsh", ".rb", ".pl", ".php"}, extension):
		end := ""
		for index, raw := range lines {
			if end != "" {
				inside[index] = true
				if strings.TrimSpace(string(raw)) == end {
					end = ""
				}
				continue
			}
			if match := hereDocument.FindSubmatch(raw); match != nil {
				end = string(match[1])
			}
		}
	}
	return inside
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
			if !strings.ContainsAny(text, "\"'`") {
				text = strings.Join(strings.Fields(text), " ")
			}
			result = append(result, before+text)
		}
		return result
	}
	return len(removed) > 0 && len(added) > 0 && slices.Equal(plain(removed), plain(added))
}
