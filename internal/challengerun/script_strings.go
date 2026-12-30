package challengerun

import (
	"slices"
	"strings"
)

// Words after which a slash starts a regular expression.
var beforeExpression = []string{"await", "case", "default", "delete", "do", "else", "in", "instanceof", "new", "of", "return", "throw", "typeof", "void", "yield"}

// Words whose brackets stand before a statement, so a slash behind them starts a
// regular expression.
var beforeCondition = []string{"for", "if", "while", "with"}

// scriptStrings finds the strings between backticks in JavaScript and TypeScript.
// The code inside of ${} belongs to its string.
func scriptStrings(text string, mark func(from, to int)) {
	line, first := 0, 0
	// open holds for every open string how many braces are open inside of its ${}.
	var open []int
	inText := false
	// ended is true after a value, where a slash divides.
	ended := false
	// condition is true after a word such as if, conditions tells it for every open bracket.
	condition := false
	var conditions []bool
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
		case letter == '/' && (!ended || startsStatement(text, at, expressionEnd(rest))):
			// Without an end it divides or closes a tag.
			end := expressionEnd(rest)
			at, ended = at+end, end > 0
		case letter == '"' || letter == '\'':
			for at++; at < len(text) && text[at] != letter; at++ {
				if text[at] == '\n' {
					// The apostrophe of a text in JSX.
					at--
					break
				}
				if text[at] == '\\' {
					// At the end of a line it joins the next one.
					at++
					if strings.HasPrefix(text[at:], "\r\n") {
						at++
					}
					if at < len(text) && text[at] == '\n' {
						line++
					}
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
			word, member := text[start:at+1], start > 0 && text[start-1] == '.'
			ended = member || !slices.Contains(beforeExpression, word)
			condition = !member && slices.Contains(beforeCondition, word) || condition && word == "await"
		case letter == '(':
			conditions = append(conditions, condition)
			ended, condition = false, false
		case letter == ')':
			ended = true
			if last := len(conditions) - 1; last >= 0 {
				ended = !conditions[last]
				conditions = conditions[:last]
			}
		case ended && changesNothing(text, at):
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
			condition = false
			// Behind < and > the slash belongs to a tag, except in =>.
			ended = strings.IndexByte("]}<", letter) >= 0 || letter == '>' && (at == 0 || text[at-1] != '=')
		}
	}
	if len(open) > 0 {
		mark(first+1, line)
	}
}

// startsStatement reports whether a slash behind a value starts a regular expression
// of a length, because it stands at the start of a line and something is asked of
// it, as in /a/.test(b). Otherwise it divides or closes a tag of JSX.
func startsStatement(text string, at, length int) bool {
	before := strings.TrimRight(text[:at], " \t")
	if length == 0 || !strings.HasSuffix(before, "\n") || strings.IndexByte(" \t=>", text[at+1]) >= 0 {
		return false
	}
	return strings.HasPrefix(strings.TrimLeft(text[at+length+1:], "dgimsuvy"), ".")
}

// changesNothing reports whether the sign behind a value leaves it a value: ++, --
// and the ! of TypeScript.
func changesNothing(text string, at int) bool {
	switch letter := text[at]; letter {
	case '+', '-':
		return text[at-1] == letter || at+1 < len(text) && text[at+1] == letter
	case '!':
		return strings.IndexByte(" \t\r\n}", text[at-1]) < 0
	}
	return false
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
	for at := 1; at < len(text) && text[at] != '\n'; at++ {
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
