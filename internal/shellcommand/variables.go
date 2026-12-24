package shellcommand

import (
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// variables holds the values that a command assigns literally before it uses
// them: `S=tools; $S/check`. Each scope is one statement of the outermost list
// with the values that certainly hold in it. A name with any doubt has none, so
// its use stays an unknown word.
type variables struct {
	scopes []variableScope
	// directories holds the names whose every assignment is a plain path.
	// Without a certain value such a name still cannot split into several words.
	directories map[string]bool
}

// wordScope is what is known where a word stands.
type wordScope struct {
	values      map[string]string
	directories map[string]bool
}

type variableScope struct {
	start, end uint
	values     map[string]string
}

func (known variables) at(node syntax.Node) wordScope {
	found := wordScope{directories: known.directories}
	offset := node.Pos().Offset()
	for _, scope := range known.scopes {
		if offset >= scope.start && offset < scope.end {
			found.values = scope.values
			break
		}
	}
	return found
}

// literalVariables walks the outermost statements in order.
func literalVariables(file *syntax.File) variables {
	tracker := variableTracker{variables: variables{directories: directoryVariables(file)}, values: map[string]string{}}
	for _, statement := range file.Stmts {
		tracker.list(statement)
		if tracker.lost {
			break
		}
	}
	return tracker.variables
}

type variableTracker struct {
	variables
	values map[string]string
	// lost is true once a statement can change what every later one means.
	lost bool
}

// list follows `a && b`. A later part runs only if all earlier ones succeeded,
// so its assignment is certain within the list but not after it.
func (tracker *variableTracker) list(statement *syntax.Stmt) {
	var parts []*syntax.Stmt
	var flatten func(*syntax.Stmt)
	flatten = func(statement *syntax.Stmt) {
		binary, isBinary := statement.Cmd.(*syntax.BinaryCmd)
		if isBinary && binary.Op == syntax.AndStmt && plainStatement(statement) {
			flatten(binary.X)
			flatten(binary.Y)
			return
		}
		parts = append(parts, statement)
	}
	flatten(statement)
	certain := true
	var doubtful []string
	for _, part := range parts {
		if assigns := pureAssignment(part); assigns != nil {
			for _, assign := range assigns {
				tracker.assign(assign)
				if !certain {
					doubtful = append(doubtful, assign.Name.Value)
				}
			}
			continue
		}
		certain = certain && changesToLiteralDirectory(part)
		if tracker.statement(part); tracker.lost {
			return
		}
	}
	for _, name := range doubtful {
		delete(tracker.values, name)
	}
}

// changesToLiteralDirectory reports `cd DIR`. If it failed, the command would do
// its whole work in the wrong place, so what follows counts as reached.
func changesToLiteralDirectory(statement *syntax.Stmt) bool {
	call, isCall := statement.Cmd.(*syntax.CallExpr)
	if !isCall || len(call.Args) != 2 || len(call.Assigns) > 0 || !plainStatement(statement) {
		return false
	}
	name, static := staticWordParts(call.Args[0].Parts)
	_, target := staticWordParts(call.Args[1].Parts)
	return static && target && name == "cd"
}

// environmentDirectories are variables that hold one path by convention.
var environmentDirectories = []string{"HOME", "PWD", "OLDPWD", "TMPDIR", "GOPATH", "GOBIN", "GOROOT", "CARGO_HOME", "VIRTUAL_ENV", "CLAUDE_PROJECT_DIR"}

// directoryVariables looks at every assignment of a command, wherever it is.
func directoryVariables(file *syntax.File) map[string]bool {
	directories := map[string]bool{}
	for _, name := range environmentDirectories {
		directories[name] = true
	}
	other, hidden := map[string]bool{}, false
	syntax.Walk(file, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Assign:
			if node.Name == nil || node.Value == nil && node.Naked {
				return true
			}
			if !node.Append && node.Index == nil && node.Array == nil && node.Value != nil && plainPath(node.Value.Parts, directories) {
				directories[node.Name.Value] = true
			} else {
				other[node.Name.Value] = true
			}
		case *syntax.WordIter:
			other[node.Name.Value] = true
		case *syntax.CallExpr:
			if len(node.Args) > 1 {
				name, _ := staticWordParts(node.Args[0].Parts)
				hidden = hidden || name == "eval"
				if name == "read" || name == "printf" || name == "mapfile" || name == "readarray" || name == "getopts" {
					for _, word := range node.Args[1:] {
						text, _ := staticWordParts(word.Parts)
						other[text] = true
					}
				}
			}
		}
		return true
	})
	if hidden || other["IFS"] || directories["IFS"] {
		// Words would split at other characters, or an assignment is not visible.
		return nil
	}
	for name := range other {
		delete(directories, name)
	}
	return directories
}

// plainPath reports a value that is one path without white space or patterns:
// literal text, a directory variable, or the answer of a command that prints one.
func plainPath(parts []syntax.WordPart, directories map[string]bool) bool {
	for _, part := range parts {
		switch part := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(part.Value, " \t\r\n*?[]{}\\") {
				return false
			}
		case *syntax.SglQuoted:
			if part.Dollar || strings.ContainsAny(part.Value, " \t\r\n*?[]{}\\") {
				return false
			}
		case *syntax.DblQuoted:
			if !plainPath(part.Parts, directories) {
				return false
			}
		case *syntax.ParamExp:
			if !plainParameter(part) || !directories[part.Param.Value] {
				return false
			}
		case *syntax.CmdSubst:
			if len(part.Stmts) != 1 {
				return false
			}
			call, isCall := part.Stmts[0].Cmd.(*syntax.CallExpr)
			if !isCall || len(call.Args) == 0 {
				return false
			}
			if name, static := staticWordParts(call.Args[0].Parts); !static || !slices.Contains([]string{"pwd", "mktemp", "dirname", "realpath"}, name) {
				return false
			}
		default:
			return false
		}
	}
	return len(parts) > 0
}

func plainStatement(statement *syntax.Stmt) bool {
	return !statement.Negated && !statement.Background && !statement.Coprocess && !statement.Disown && len(statement.Redirs) == 0
}

func pureAssignment(statement *syntax.Stmt) []*syntax.Assign {
	call, isCall := statement.Cmd.(*syntax.CallExpr)
	if !isCall || len(call.Args) > 0 || !plainStatement(statement) {
		return nil
	}
	return call.Assigns
}

func (tracker *variableTracker) assign(assign *syntax.Assign) {
	name := assign.Name.Value
	delete(tracker.values, name)
	if name == "IFS" {
		tracker.lost = true
		return
	}
	if assign.Append || assign.Naked || assign.Index != nil || assign.Array != nil || assign.Value == nil || specialVariable(name) {
		return
	}
	// Splitting, globbing and brace expansion would change an unquoted use.
	value, static := staticWordPartsIn(assign.Value.Parts, false, tracker.values)
	if static && value != "" && !strings.ContainsAny(value, " \t\r\n*?[]{}~\\") {
		tracker.values[name] = value
	}
}

// specialVariable names variables whose value is not what was assigned, in Bash
// or in zsh.
func specialVariable(name string) bool {
	return strings.HasPrefix(name, "BASH") || slices.Contains([]string{
		"_", "COLUMNS", "DIRSTACK", "EPOCHREALTIME", "EPOCHSECONDS", "EUID", "FUNCNAME", "GID", "GROUPS", "HISTCMD", "LINENO", "LINES", "OPTARG",
		"OPTIND", "PIPESTATUS", "PPID", "RANDOM", "REPLY", "SECONDS", "SHELLOPTS", "SRANDOM", "UID", "EGID", "USERNAME",
		"argv", "cdpath", "fpath", "mailpath", "manpath", "module_path", "options", "path", "pipestatus", "signals", "status",
	}, name)
}

// statement records the values that hold everywhere in a statement and forgets
// every name the statement can change.
func (tracker *variableTracker) statement(statement *syntax.Stmt) {
	syntax.Walk(statement, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.FuncDecl, *syntax.CoprocClause:
			tracker.lost = true
		case *syntax.DeclClause:
			exported := node.Variant.Value == "export"
			for _, assign := range node.Args {
				if !exported || assign.Name == nil || assign.Name.Value == "IFS" {
					tracker.lost = true
					break
				}
				delete(tracker.values, assign.Name.Value)
			}
		case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause:
			clear(tracker.values)
		case *syntax.WordIter:
			delete(tracker.values, node.Name.Value)
		case *syntax.ParamExp:
			if node.Exp != nil && (node.Exp.Op == syntax.AssignUnset || node.Exp.Op == syntax.AssignUnsetOrNull) && node.Param != nil {
				delete(tracker.values, node.Param.Value)
			}
		case *syntax.Redirect:
			if node.N != nil {
				// `{name}>file` stores a descriptor.
				delete(tracker.values, strings.Trim(node.N.Value, "{}"))
			}
		case *syntax.CallExpr:
			for _, assign := range node.Assigns {
				delete(tracker.values, assign.Name.Value)
				tracker.lost = tracker.lost || assign.Name.Value == "IFS"
			}
			tracker.builtin(node)
		}
		return !tracker.lost
	})
	if !tracker.lost && len(tracker.values) > 0 {
		values := make(map[string]string, len(tracker.values))
		for name, value := range tracker.values {
			values[name] = value
		}
		tracker.scopes = append(tracker.scopes, variableScope{start: statement.Pos().Offset(), end: statement.End().Offset(), values: values})
	}
}

// builtin handles commands of the shell itself that can set variables.
func (tracker *variableTracker) builtin(call *syntax.CallExpr) {
	for _, word := range call.Args {
		text, static := staticWordPartsIn(word.Parts, false, tracker.values)
		if !static {
			// The executable is unknown, so the command is refused anyway.
			clear(tracker.values)
			return
		}
		switch text {
		case "builtin", "command":
			continue
		case "eval", "source", ".", "trap", "alias", "enable", "emulate", "setopt", "unsetopt":
			tracker.lost = true
		case "read", "unset", "mapfile", "readarray", "getopts", "printf", "wait", "let", "vared", "zparseopts":
			clear(tracker.values)
		}
		return
	}
}

// literalParameter returns the value of `$name` or `${name}`.
func literalParameter(parameter *syntax.ParamExp, values map[string]string) (string, bool) {
	if !plainParameter(parameter) {
		return "", false
	}
	value, known := values[parameter.Param.Value]
	return value, known
}

func plainParameter(parameter *syntax.ParamExp) bool {
	return parameter.Param != nil && parameter.Flags == nil && !parameter.Excl && !parameter.Length && !parameter.Width && !parameter.IsSet && parameter.NestedParam == nil &&
		parameter.Index == nil && len(parameter.Modifiers) == 0 && parameter.Slice == nil && parameter.Repl == nil && parameter.Names == 0 && parameter.Exp == nil
}

// unknownDirectory stands for the part of a program path that only the shell
// knows. The name of the program behind it is certain.
const unknownDirectory = "$DIRECTORY/"

// pathShape describes a dynamic word: whether it stays one word, whether it is a
// path, and the certain name at the end of that path.
func pathShape(word *syntax.Word, directories map[string]bool) (single, isPath bool, name string) {
	tail, dynamic := "", false
	single = true
	var walk func(parts []syntax.WordPart, quoted bool)
	walk = func(parts []syntax.WordPart, quoted bool) {
		for _, part := range parts {
			switch part := part.(type) {
			case *syntax.Lit:
				text := unescapeShellLiteral(part.Value, quoted)
				single = single && (quoted || !strings.ContainsAny(part.Value, "*?["))
				tail += text
			case *syntax.SglQuoted:
				tail += part.Value
			case *syntax.DblQuoted:
				walk(part.Parts, true)
			case *syntax.ParamExp:
				single = single && plainParameter(part) && (quoted && part.Param.Value != "@" || directories[part.Param.Value])
				isPath = isPath || plainParameter(part) && directories[part.Param.Value]
				tail, dynamic = "", true
			default:
				single, tail, dynamic = single && quoted, "", true
			}
		}
	}
	walk(word.Parts, false)
	slash := strings.LastIndexByte(tail, '/')
	if !single || !dynamic {
		return single, false, ""
	}
	if slash >= 0 {
		return true, true, tail[slash+1:]
	}
	return true, isPath && tail == "", ""
}
