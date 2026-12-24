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
}

type variableScope struct {
	start, end uint
	values     map[string]string
}

func (known variables) at(node syntax.Node) map[string]string {
	if len(known.scopes) == 0 {
		return nil
	}
	offset := node.Pos().Offset()
	for _, scope := range known.scopes {
		if offset >= scope.start && offset < scope.end {
			return scope.values
		}
	}
	return nil
}

// literalVariables walks the outermost statements in order.
func literalVariables(file *syntax.File) variables {
	tracker := variableTracker{values: map[string]string{}}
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
		certain = false
		if tracker.statement(part); tracker.lost {
			return
		}
	}
	for _, name := range doubtful {
		delete(tracker.values, name)
	}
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
	if parameter.Param == nil || parameter.Flags != nil || parameter.Excl || parameter.Length || parameter.Width || parameter.IsSet || parameter.NestedParam != nil ||
		parameter.Index != nil || len(parameter.Modifiers) > 0 || parameter.Slice != nil || parameter.Repl != nil || parameter.Names != 0 || parameter.Exp != nil {
		return "", false
	}
	value, known := values[parameter.Param.Value]
	return value, known
}
