package challengerun

import (
	"bytes"
	"path"
	"slices"
	"strings"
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

// Languages in which a string between backticks spans lines.
var backtickStrings = []string{".cjs", ".cts", ".go", ".js", ".jsx", ".mjs", ".mts", ".ts", ".tsx"}

// insideBackticks reports whether a line starts inside such a string.
func insideBackticks(name string, body []byte, line int) bool {
	if !slices.Contains(backtickStrings, path.Ext(name)) {
		return false
	}
	count := 0
	for index, raw := range splitLines(body) {
		if index == line {
			break
		}
		count += bytes.Count(raw, []byte("`"))
	}
	return count%2 == 1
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
