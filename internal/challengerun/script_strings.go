package challengerun

import (
	"slices"
	"strings"
)

// Words after which a slash starts a regular expression.
var beforeExpression = []string{"await", "case", "delete", "do", "else", "in", "instanceof", "new", "of", "return", "throw", "typeof", "void", "yield"}

// scriptStrings finds the strings between backticks in JavaScript and TypeScript.
// The code inside of ${} belongs to its string.
func scriptStrings(text string, mark func(from, to int)) {
	line, first := 0, 0
	// open holds for every open string how many braces are open inside of its ${}.
	var open []int
	inText := false
	// ended is true after a value, where a slash divides.
	ended := false
	for at := 0; at < len(text); at++ {
		letter, rest := text[at], text[at:]
		if letter == '\n' {
			line++
			continue
		}
		if inText {
			switch {
			case letter == '\\' && at+1 < len(text) && text[at+1] != '\n':
				at++
			case letter == '`':
				open = open[:len(open)-1]
				inText, ended = false, true
				if len(open) == 0 {
					mark(first+1, line)
				}
			case strings.HasPrefix(rest, "${"):
				at++
				inText, ended = false, false
			}
			continue
		}
		switch {
		case letter == ' ' || letter == '\t' || letter == '\r':
		case strings.HasPrefix(rest, "//"):
			at += lineEnd(rest) - 1
		case strings.HasPrefix(rest, "/*"):
			comment, _, _ := strings.Cut(rest[2:], "*/")
			line += strings.Count(comment, "\n")
			at += len(comment) + 3
		case letter == '/' && !ended && expressionEnd(rest) > 0:
			at += expressionEnd(rest)
			ended = true
		case letter == '"' || letter == '\'':
			for at++; at < len(text) && text[at] != letter; at++ {
				if text[at] == '\n' {
					// The apostrophe of a text in JSX.
					at--
					break
				}
				if text[at] == '\\' && at+1 < len(text) && text[at+1] != '\n' {
					at++
				}
			}
			ended = true
		case letter == '`':
			if len(open) == 0 {
				first = line
			}
			open = append(open, 0)
			inText = true
		case isWord(letter):
			start := at
			for at+1 < len(text) && isWord(text[at+1]) {
				at++
			}
			ended = start > 0 && text[start-1] == '.' || !slices.Contains(beforeExpression, text[start:at+1])
		default:
			if last := len(open) - 1; last >= 0 && letter == '{' {
				open[last]++
			} else if last >= 0 && letter == '}' {
				if open[last] == 0 {
					inText = true
					continue
				}
				open[last]--
			}
			// Behind < and > the slash belongs to a tag, except in =>.
			ended = strings.IndexByte(")]}<", letter) >= 0 || letter == '>' && (at == 0 || text[at-1] != '=')
		}
	}
	if len(open) > 0 {
		mark(first+1, line)
	}
}

func lineEnd(text string) int {
	if end := strings.IndexByte(text, '\n'); end >= 0 {
		return end
	}
	return len(text)
}

// expressionEnd returns where the regular expression at the start of a text ends,
// or zero if it does not end in its line.
func expressionEnd(text string) int {
	class := false
	for at := 1; at < lineEnd(text); at++ {
		switch text[at] {
		case '\\':
			at++
		case '[':
			class = true
		case ']':
			class = false
		case '/':
			if !class {
				return at
			}
		}
	}
	return 0
}
