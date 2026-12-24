package shellcommand

import (
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"mvdan.cc/sh/v3/syntax"
)

// workingDirectory is the directory at one place of a command: a path relative
// to the start of the command, a path from the root, or a path in the home
// directory. It is empty where only the shell knows it.
type workingDirectory string

const startDirectory workingDirectory = "."

// place returns target as seen from the start of the command.
func (directory workingDirectory) place(target string) (string, bool) {
	switch {
	case rootedPath(target) || directory == startDirectory:
		return target, true
	case directory == "":
		return "", false
	}
	return path.Join(string(directory), target), true
}

func rootedPath(target string) bool {
	return path.IsAbs(target) || filepath.IsAbs(target) || target == "~" || strings.HasPrefix(target, "~/")
}

// directoryChange is the directory from one place of the source on.
type directoryChange struct {
	from      uint
	directory workingDirectory
}

// pushedDirectory is the top of a stack that a subshell shares and never changes.
type pushedDirectory struct {
	directory workingDirectory
	below     *pushedDirectory
}

// workingDirectories follows `cd`, `pushd` and `popd` through a command. As
// everywhere, a `cd` to a literal directory counts as successful.
type workingDirectories struct {
	known    variables
	changes  []directoryChange
	current  workingDirectory
	previous workingDirectory
	stack    *pushedDirectory
	// functions holds the bodies, which run in the directory of their caller.
	functions []*syntax.FuncDecl
}

func followDirectories(file *syntax.File, known variables, start workingDirectory) *workingDirectories {
	followed := &workingDirectories{known: known, current: start, changes: []directoryChange{{directory: start}}}
	followed.statements(file.Stmts)
	slices.SortStableFunc(followed.changes, func(left, right directoryChange) int { return int(left.from) - int(right.from) })
	return followed
}

func (followed *workingDirectories) at(node syntax.Node) workingDirectory {
	offset := node.Pos().Offset()
	last := followed.changes[len(followed.changes)-1].from
	if slices.ContainsFunc(followed.functions, func(function *syntax.FuncDecl) bool {
		// Without a later change every caller is in the directory it stands in.
		return function.Pos().Offset() <= offset && offset < function.End().Offset() && last >= function.End().Offset()
	}) {
		return ""
	}
	after, _ := slices.BinarySearchFunc(followed.changes, offset+1, func(change directoryChange, offset uint) int { return int(change.from) - int(offset) })
	return followed.changes[after-1].directory
}

func (followed *workingDirectories) set(directory workingDirectory, from syntax.Pos) {
	if directory != followed.current {
		followed.current = directory
		followed.changes = append(followed.changes, directoryChange{from: from.Offset(), directory: directory})
	}
}

func (followed *workingDirectories) statements(statements []*syntax.Stmt) {
	for _, statement := range statements {
		followed.statement(statement)
	}
}

// isolated follows statements that run in a process of their own.
func (followed *workingDirectories) isolated(statements []*syntax.Stmt, end syntax.Pos) {
	before, previous, stack := followed.current, followed.previous, followed.stack
	followed.statements(statements)
	followed.set(before, end)
	followed.previous, followed.stack = previous, stack
}

// alternatives follows parts that perhaps do not run.
func (followed *workingDirectories) alternatives(end syntax.Pos, parts ...[]*syntax.Stmt) {
	before, changed := followed.current, false
	for _, part := range parts {
		if len(part) > 0 {
			followed.set(before, part[0].Pos())
		}
		followed.statements(part)
		changed = changed || followed.current != before
	}
	if changed {
		followed.set("", end)
	}
}

func (followed *workingDirectories) statement(statement *syntax.Stmt) {
	before := followed.current
	switch command := statement.Cmd.(type) {
	case nil:
	case *syntax.CallExpr:
		followed.substitutions(command)
		followed.call(command, statement.End())
	case *syntax.BinaryCmd:
		switch command.Op {
		case syntax.AndStmt:
			followed.statement(command.X)
			followed.statement(command.Y)
		case syntax.OrStmt:
			// Behind a lone `cd` the right side runs where that failed to go.
			// Behind a longer list any later part may have failed.
			followed.statement(command.X)
			reached := followed.current
			fallback := reached
			if _, isCall := command.X.Cmd.(*syntax.CallExpr); isCall {
				fallback = before
			}
			followed.set(fallback, command.Y.Pos())
			followed.statement(command.Y)
			if followed.current == fallback {
				followed.set(reached, command.Y.End())
			} else {
				followed.set("", command.Y.End())
			}
		default:
			followed.isolated([]*syntax.Stmt{command.X}, command.X.End())
			followed.isolated([]*syntax.Stmt{command.Y}, command.Y.End())
		}
	case *syntax.Subshell:
		followed.isolated(command.Stmts, command.End())
	case *syntax.Block:
		followed.statements(command.Stmts)
	case *syntax.TimeClause:
		if command.Stmt != nil {
			followed.statement(command.Stmt)
		}
	case *syntax.CoprocClause:
		followed.isolated([]*syntax.Stmt{command.Stmt}, command.End())
	case *syntax.IfClause:
		parts := [][]*syntax.Stmt{}
		for clause := command; clause != nil; clause = clause.Else {
			followed.statements(clause.Cond)
			parts = append(parts, clause.Then)
		}
		followed.alternatives(command.End(), parts...)
	case *syntax.WhileClause:
		followed.statements(command.Cond)
		followed.alternatives(command.End(), command.Do)
	case *syntax.ForClause:
		followed.substitutions(command.Loop)
		followed.alternatives(command.End(), command.Do)
	case *syntax.CaseClause:
		followed.substitutions(command.Word)
		parts := [][]*syntax.Stmt{}
		for _, item := range command.Items {
			parts = append(parts, item.Stmts)
		}
		followed.alternatives(command.End(), parts...)
	case *syntax.FuncDecl:
		// A function that changes the directory can do so with every call.
		followed.functions = append(followed.functions, command)
		followed.alternatives(command.End(), []*syntax.Stmt{command.Body})
	default:
		followed.substitutions(command)
	}
	if len(statement.Redirs) > 0 {
		// Redirections are opened before the command runs.
		after := followed.current
		for _, redirect := range statement.Redirs {
			followed.set(before, redirect.Pos())
			followed.substitutions(redirect)
		}
		followed.set(after, statement.End())
	}
	if statement.Background || statement.Coprocess {
		followed.set(before, statement.End())
	}
}

// substitutions follows the commands inside of words.
func (followed *workingDirectories) substitutions(node syntax.Node) {
	syntax.Walk(node, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.CmdSubst:
			followed.isolated(node.Stmts, node.End())
			return false
		case *syntax.ProcSubst:
			followed.isolated(node.Stmts, node.End())
			return false
		}
		return true
	})
}

func (followed *workingDirectories) call(call *syntax.CallExpr, end syntax.Pos) {
	if len(call.Args) == 0 {
		return
	}
	switch name, _ := staticWordParts(call.Args[0].Parts); name {
	case "cd", "chdir", "pushd", "popd", "eval", "builtin", "command":
	default:
		return
	}
	scopes := followed.known.at(call, call.Args, new(int))
	words := commandWords(call.Args, scopes[0])
	if len(scopes) > 1 {
		// Every turn of the loop goes somewhere else.
		words = commandWords(call.Args, wordScope{})
	}
	for len(words) > 1 && (words[0].value == "builtin" || words[0].value == "command") {
		words = words[1:]
	}
	name, operands := words[0].value, words[1:]
	for len(operands) > 0 && !operands[0].dynamic && len(operands[0].value) > 1 && operands[0].value[0] == '-' {
		operands = operands[1:]
	}
	before, target := followed.current, workingDirectory("")
	switch {
	case name == "eval":
		names := strings.FieldsFunc(wordsSource(operands), func(letter rune) bool { return !unicode.IsLetter(letter) && letter != '_' })
		if !slices.ContainsFunc(names, func(name string) bool { return slices.Contains([]string{"cd", "chdir", "pushd", "popd"}, name) }) {
			return
		}
	case name == "popd":
		if followed.stack != nil {
			target, followed.stack = followed.stack.directory, followed.stack.below
		}
	case name != "cd" && name != "chdir" && name != "pushd":
		return
	case len(operands) != 1 || operands[0].dynamic || operands[0].glob || operands[0].value == "":
	case operands[0].value == "-":
		target = followed.previous
	default:
		placed, _ := before.place(operands[0].value)
		target = workingDirectory(placed)
		if before != "" || rootedPath(operands[0].value) {
			target = workingDirectory(path.Clean(placed))
		}
	}
	if name == "pushd" {
		followed.stack = &pushedDirectory{directory: before, below: followed.stack}
	}
	followed.previous = before
	followed.set(target, end)
}
