package shellcommand

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"reconc.dev/reconc/internal/lazyregexp"
)

// readers show the content of their files.
var readers = []string{"bat", "batcat", "cat", "head", "less", "more", "nl", "sed", "tac", "tail"}

var namesReader = lazyregexp.New(`(?:^|[\s;&|(/])(?:` + strings.Join(readers, "|") + `)\s`)

// ReadFiles returns the literal paths, seen from the start of the command line, whose
// content its cat, sed -n and similar programs show. A program that passes on only some
// lines, such as grep, shows no file.
func ReadFiles(command string) []string {
	if len(command) > maxCommandBytes || !namesReader.MatchString(command) {
		return nil
	}
	state := newParserState()
	file, err := state.parse(command, "read-files")
	if err != nil {
		return nil
	}
	known := literalVariables(file, pathVariables{})
	directories := followDirectories(file, known, startDirectory)
	var files []string
	syntax.Walk(file, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Stmt:
			return !slices.ContainsFunc(node.Redirs, redirectWritesFile)
		case *syntax.CmdSubst, *syntax.ProcSubst:
			return false
		case *syntax.BinaryCmd:
			if node.Op == syntax.Pipe || node.Op == syntax.PipeAll {
				last, plain := node.Y.Cmd.(*syntax.CallExpr)
				if !plain || shownBy(staticWords(last.Args)) == nil && !passesEverything(staticWords(last.Args)) {
					return false
				}
			}
		case *syntax.CallExpr:
			for _, operand := range shownBy(staticWords(node.Args)) {
				if place, certain := directories.at(node).place(operand); certain {
					files = append(files, place)
				}
			}
		}
		return true
	})
	return dedupeStrings(files)
}

// staticWords returns the words of a call without the programs that only start it, or
// nothing if one of them is computed.
func staticWords(arguments []*syntax.Word) []string {
	words := make([]string, 0, len(arguments))
	for _, argument := range arguments {
		word, static := staticWordParts(argument.Parts)
		if !static {
			return nil
		}
		words = append(words, word)
	}
	return Unwrap(words)
}

// passesEverything reports a reader without a file of its own, as behind a pipe.
func passesEverything(words []string) bool {
	return len(words) > 0 && slices.Contains(readers, baseName(words[0])) && !editsInPlace(words)
}

func editsInPlace(words []string) bool {
	return baseName(words[0]) == "sed" && slices.ContainsFunc(words[1:], func(word string) bool {
		return strings.HasPrefix(word, "-i") || strings.HasPrefix(word, "--in-place")
	})
}

// shownBy returns the operands of a reader. The value of an option can be among them.
func shownBy(words []string) []string {
	if !passesEverything(words) {
		return nil
	}
	var operands []string
	script := baseName(words[0]) == "sed"
	for index := 1; index < len(words); index++ {
		word := words[index]
		switch {
		case word == "--":
			return append(operands, words[index+1:]...)
		case script && (word == "-e" || word == "-f" || word == "--expression" || word == "--file"):
			script = false
			index++
		case strings.HasPrefix(word, "-"):
		case script:
			script = false
		default:
			operands = append(operands, word)
		}
	}
	return operands
}
