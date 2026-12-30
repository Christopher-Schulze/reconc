package shellcommand

import (
	"errors"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"reconc.dev/reconc/internal/lazyregexp"
)

var errHiddenText = errors.New("a shell can read this text as commands")

var (
	// A shell takes a carriage return for a letter, the parser for white space.
	strayReturn = lazyregexp.New(`\r(?:[^\n]|$)|\\\r`)
	joinedLines = lazyregexp.New(`\\+\n`)
)

// hiddenText refuses a parsed command in which the parser takes text for data that
// a shell can run: a here-document without a clear start and end, a # right behind
// an array, text right behind a closed descriptor, a quoted command in an index, and a
// carriage return inside of a line.
func hiddenText(file *syntax.File, command string) error {
	if strayReturn.MatchString(command) {
		return errHiddenText
	}
	var hidden error
	// documents are the here-documents so far, one behind the other.
	var documents []textRange
	count := 0
	// ends holds for every open node where the innermost substitution around it ends.
	ends := []int{len(command)}
	syntax.Walk(file, func(node syntax.Node) bool {
		if node == nil {
			ends = ends[:len(ends)-1]
			return true
		}
		end := ends[len(ends)-1]
		switch node := node.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			end = int(node.End().Offset())
		case *syntax.ArrayExpr:
			behind := command[min(int(node.End().Offset()), len(command)):]
			for strings.HasPrefix(behind, "\\\n") {
				behind = behind[2:]
			}
			if strings.HasPrefix(behind, "#") {
				hidden = errHiddenText
			}
		case *syntax.Assign:
			if quotesCommand(node.Index, command) {
				hidden = errHiddenText
			}
		case *syntax.ParamExp:
			if quotesCommand(node.Index, command) {
				hidden = errHiddenText
			}
		case *syntax.Redirect:
			if (node.Op == syntax.DplIn || node.Op == syntax.DplOut) && sourceOf(node.Word, command) != "-" && strings.HasPrefix(sourceOf(node.Word, command), "-") {
				// A shell closes the descriptor and reads on behind the sign.
				hidden = errHiddenText
			}
			if node.Op != syntax.Hdoc && node.Op != syntax.DashHdoc {
				break
			}
			// Each document is compared with the ones before it.
			if count++; count > maxDocuments || !clearDocument(node, command, end, documents) {
				hidden = errHiddenText
			} else if node.Hdoc != nil {
				documents = append(documents, textRange{int(node.Hdoc.Pos().Offset()), int(node.Hdoc.End().Offset())})
			}
		}
		if hidden != nil {
			return false
		}
		ends = append(ends, end)
		return true
	})
	return hidden
}

// quotesCommand reports a command between backticks in the index of an array. Shells
// do not agree on the quotes inside of it.
func quotesCommand(index syntax.ArithmExpr, command string) bool {
	return index != nil && strings.Contains(sourceOf(index, command), "`")
}

func sourceOf(node syntax.Node, command string) string {
	start, end := int(node.Pos().Offset()), int(node.End().Offset())
	if start > end || end > len(command) {
		return ""
	}
	return command[start:end]
}

const maxDocuments = 200

type textRange struct{ start, end int }

// clearDocument reports whether a here-document starts in the line behind its
// operator, before an offset, and ends at the first line that any shell can take
// for its marker. Other documents of the same line can stand before it.
func clearDocument(redirect *syntax.Redirect, command string, before int, others []textRange) bool {
	marker, static := documentMarker(redirect.Word)
	if !static {
		return false
	}
	isMarker := func(line string) bool {
		if redirect.Op == syntax.DashHdoc {
			line = strings.TrimLeft(line, "\t")
		}
		return strings.TrimSuffix(line, "\r") == marker
	}
	contains := func(text string) bool {
		for line := range strings.SplitSeq(text, "\n") {
			if isMarker(line) {
				return true
			}
		}
		return false
	}
	if redirect.Hdoc == nil {
		// It is empty, so its marker stands somewhere behind it.
		return contains(command[min(int(redirect.Word.End().Offset()), len(command)):])
	}
	start, end := int(redirect.Hdoc.Pos().Offset()), int(redirect.Hdoc.End().Offset())
	if start >= before || start > end || end > len(command) {
		return false
	}
	from, lines := int(redirect.Word.End().Offset()), 0
	for _, other := range others {
		if other.start >= from && other.end < start {
			lines += strings.Count(strings.ReplaceAll(command[from:other.start], "\\\n", ""), "\n")
			// The line break behind its marker belongs to it.
			from = other.end + 1
		}
	}
	if lines += strings.Count(strings.ReplaceAll(command[min(from, start):start], "\\\n", ""), "\n"); lines != 1 {
		return false
	}
	text := command[start:end]
	last := strings.LastIndexByte(text, '\n') + 1
	// A backslash at the end of a line joins it with the next one. A text inside of
	// another one can have more of them.
	return isMarker(text[last:]) && !contains(text[:max(0, last-1)]) && !contains(joinedLines.ReplaceAllString(text[:max(0, last-1)], ""))
}

// documentMarker returns the word of a here-document without its quotes.
func documentMarker(word *syntax.Word) (string, bool) {
	var marker strings.Builder
	write := func(text string, escaped string) {
		for index := 0; index < len(text); index++ {
			if text[index] == '\\' && index+1 < len(text) && (escaped == "" || strings.IndexByte(escaped, text[index+1]) >= 0) {
				index++
			}
			marker.WriteByte(text[index])
		}
	}
	for _, part := range word.Parts {
		switch part := part.(type) {
		case *syntax.Lit:
			write(part.Value, "")
		case *syntax.SglQuoted:
			if part.Dollar {
				return "", false
			}
			marker.WriteString(part.Value)
		case *syntax.DblQuoted:
			for _, inner := range part.Parts {
				literal, isLiteral := inner.(*syntax.Lit)
				if part.Dollar || !isLiteral {
					return "", false
				}
				write(literal.Value, "$`\"\\")
			}
		default:
			return "", false
		}
	}
	return marker.String(), true
}
