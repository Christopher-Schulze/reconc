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
// content its cat, sed -n and similar programs surely showed when the line succeeded. A
// program that passes on only some lines, such as grep, shows no file, and a reader
// that a condition, a loop or || can skip may never have run.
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
	walk := readWalk{directories: followDirectories(file, known, startDirectory)}
	walk.statements(file.Stmts, true)
	return dedupeStrings(walk.files)
}

type readWalk struct {
	directories *workingDirectories
	files       []string
	// left is true after a command that ends the shell.
	left bool
}

// statements follows commands in sequence. All of them ran, but only the last one is
// known to have succeeded, and that only if the whole sequence did.
func (walk *readWalk) statements(statements []*syntax.Stmt, succeeded bool) {
	for index, statement := range statements {
		walk.statement(statement, succeeded && index == len(statements)-1)
	}
}

func (walk *readWalk) statement(statement *syntax.Stmt, succeeded bool) {
	if walk.left || statement.Background || statement.Coprocess || slices.ContainsFunc(statement.Redirs, redirectHidesOutput) {
		return
	}
	succeeded = succeeded && !statement.Negated
	switch command := statement.Cmd.(type) {
	case *syntax.CallExpr:
		words := staticWords(command.Args)
		if len(words) > 0 && slices.Contains([]string{"exit", "return", "exec"}, words[0]) {
			walk.left = true
			return
		}
		operands, _ := shownBy(words)
		for _, operand := range operands {
			if place, certain := walk.directories.at(command).place(operand); certain {
				walk.files = append(walk.files, place)
			}
		}
	case *syntax.BinaryCmd:
		switch command.Op {
		case syntax.AndStmt:
			walk.statement(command.X, succeeded)
			if succeeded || alwaysSucceeds(command.X) {
				walk.statement(command.Y, succeeded)
			}
		case syntax.OrStmt:
			walk.statement(command.X, false)
		default:
			// What stands in front of a pipe is shown if the end passes everything on.
			if last, plain := command.Y.Cmd.(*syntax.CallExpr); plain && !slices.ContainsFunc(command.Y.Redirs, redirectHidesOutput) {
				if files, shows := shownBy(staticWords(last.Args)); shows && len(files) == 0 {
					walk.statement(command.X, false)
				}
			}
			walk.statement(command.Y, succeeded)
		}
	case *syntax.Block:
		walk.statements(command.Stmts, succeeded)
	case *syntax.Subshell:
		inner := readWalk{directories: walk.directories}
		inner.statements(command.Stmts, succeeded)
		walk.files = append(walk.files, inner.files...)
	case *syntax.TimeClause:
		if command.Stmt != nil {
			walk.statement(command.Stmt, succeeded)
		}
	}
}

// alwaysSucceeds reports a step in front of && that agents use to change the directory
// or to print a title. A cd that fails names a directory without the file.
func alwaysSucceeds(statement *syntax.Stmt) bool {
	if call, plain := statement.Cmd.(*syntax.CallExpr); plain && !statement.Negated && len(call.Args) > 0 {
		name, static := staticWordParts(call.Args[0].Parts)
		return static && slices.Contains([]string{"cd", "echo", "printf", "pwd", "true", ":"}, name)
	}
	binary, joined := statement.Cmd.(*syntax.BinaryCmd)
	return joined && binary.Op == syntax.AndStmt && alwaysSucceeds(binary.X) && alwaysSucceeds(binary.Y)
}

// redirectHidesOutput reports a redirect that takes the standard output away from the
// person or agent who ran the command.
func redirectHidesOutput(redirect *syntax.Redirect) bool {
	switch redirect.Op {
	case syntax.RdrIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc, syntax.DplIn:
		return false
	case syntax.RdrAll, syntax.AppAll:
		return true
	}
	if redirect.N != nil && redirect.N.Value != "1" {
		return false
	}
	target, static := "", false
	if redirect.Word != nil {
		target, static = staticWordParts(redirect.Word.Parts)
	}
	return !static || !slices.Contains([]string{"/dev/stdout", "/dev/stderr", "/dev/tty"}, target) && (redirect.Op != syntax.DplOut || target != "1" && target != "2")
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

// isReader reports a program that shows its files and changes none.
func isReader(words []string) bool {
	return len(words) > 0 && slices.Contains(readers, baseName(words[0])) && !editsInPlace(words)
}

func editsInPlace(words []string) bool {
	return baseName(words[0]) == "sed" && slices.ContainsFunc(words[1:], func(word string) bool {
		return strings.HasPrefix(word, "-i") || strings.HasPrefix(word, "--in-place")
	})
}

// shownBy returns the operands of a reader that shows what it reads, and false for any other
// command. The value of an option can be among them, but none of head and tail.
func shownBy(words []string) (operands []string, shows bool) {
	if !isReader(words) {
		return nil, false
	}
	var scripts []string
	name := baseName(words[0])
	sed, counts := name == "sed", name == "head" || name == "tail"
	script, quiet := sed, false
	for index := 1; index < len(words); index++ {
		word := words[index]
		switch {
		case word == "--" && !script:
			operands = append(operands, words[index+1:]...)
			index = len(words)
		case sed && (word == "-f" || word == "--file"):
			return nil, false
		case sed && (word == "-e" || word == "--expression") && index+1 < len(words):
			script = false
			index++
			scripts = append(scripts, words[index])
		case strings.HasPrefix(word, "-"):
			quiet = quiet || sed && (word == "--quiet" || word == "--silent" || !strings.HasPrefix(word, "--") && strings.Contains(word, "n"))
			if !sed && (noLines.MatchString(word) || (word == "-n" || word == "-c") && index+1 < len(words) && strings.Trim(words[index+1], "0") == "") {
				return nil, false
			}
			if counts && (word == "-n" || word == "-c") {
				index++
			}
		case script:
			script = false
			scripts = append(scripts, word)
		default:
			operands = append(operands, word)
		}
	}
	if sed && !scriptShows(strings.Join(scripts, ";"), quiet) {
		return nil, false
	}
	return operands, true
}

var (
	noLines = lazyregexp.New(`^-(?:[nc]|-lines=|-bytes=)?0+$`)
	// sedPrints is a range that begins at a line, so it prints whatever stands there.
	sedPrints = lazyregexp.New(`^(?:(?:\d+|\$)(?:,(?:\d+|\$|\+\d+|/[^/;]*/))?)?\s*p$`)
	sedQuits  = lazyregexp.New(`^\d+\s*q$`)
	sedEdits  = lazyregexp.New(`^s([/|#,]).*$`)
)

// scriptShows reports a sed script that prints whole lines whatever they say. With -n
// only a printed range counts, and without it nothing may delete lines.
func scriptShows(script string, quiet bool) bool {
	prints := false
	for part := range strings.SplitSeq(script, ";") {
		part = strings.TrimSpace(part)
		switch {
		case sedPrints.MatchString(part):
			prints = true
		case part == "", sedQuits.MatchString(part):
		case !quiet && sedEdits.MatchString(part):
		default:
			return false
		}
	}
	return prints || !quiet
}
