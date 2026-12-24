package shellcommand

import (
	"maps"
	"path"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// variables holds the values that a command assigns literally before it uses
// them: `S=tools; $S/check`. A name with any doubt has none, so its use stays an
// unknown word.
type variables struct {
	// values holds for every name the parts of the source in which its value is
	// certain, in the order of the source.
	values      map[string][]certainValue
	directories pathVariables
	// plain is the scope without a certain value.
	plain []wordScope
}

// certainValue holds from start up to end. Several values are the turns of a
// loop. A value without certain text has the certain name of a program at the
// end of its path.
type certainValue struct {
	start, end uint
	values     []assignedValue
}

type assignedValue struct{ text, program string }

// wordScope is what is known where a word stands.
type wordScope struct {
	values      map[string]assignedValue
	directories pathVariables
}

// maxLoopTurns bounds how often a command in nested loops is analyzed.
const maxLoopTurns = 64

// at returns what is known where node stands, once for every combination of the
// values that loops over literal words give the variables of words.
func (known variables) at(node syntax.Node, words []*syntax.Word) []wordScope {
	scopes := known.plain
	if len(known.values) == 0 {
		return scopes
	}
	offset := node.Pos().Offset()
	visitParameters(words, func(name string) {
		spans := known.values[name]
		index, _ := slices.BinarySearchFunc(spans, offset, func(span certainValue, offset uint) int {
			if span.end <= offset {
				return -1
			}
			return 1
		})
		if index == len(spans) || offset < spans[index].start {
			return
		}
		if _, visited := scopes[0].values[name]; visited || len(scopes)*len(spans[index].values) > maxLoopTurns {
			return
		}
		turns := make([]wordScope, 0, len(scopes)*len(spans[index].values))
		for _, scope := range scopes {
			for _, value := range spans[index].values {
				values := make(map[string]assignedValue, len(scope.values)+1)
				maps.Copy(values, scope.values)
				values[name] = value
				turns = append(turns, wordScope{values: values, directories: known.directories})
			}
		}
		scopes = turns
	})
	return scopes
}

// visitParameters visits the variables that expand in words themselves.
func visitParameters(words []*syntax.Word, visit func(name string)) {
	var parts func(parts []syntax.WordPart)
	parts = func(list []syntax.WordPart) {
		for _, part := range list {
			switch part := part.(type) {
			case *syntax.DblQuoted:
				parts(part.Parts)
			case *syntax.ParamExp:
				if part.Param != nil {
					visit(part.Param.Value)
				}
			}
		}
	}
	for _, word := range words {
		parts(word.Parts)
	}
}

// literalVariables walks the outermost statements in order.
func literalVariables(file *syntax.File) variables {
	directories := findPathVariables(file)
	tracker := variableTracker{variables: variables{directories: directories, plain: []wordScope{{directories: directories}}}}
	for _, statement := range file.Stmts {
		tracker.list(statement)
		if tracker.lost {
			break
		}
	}
	tracker.forgetAll(file.End().Offset() + 1)
	return tracker.variables
}

type currentValue struct {
	since uint
	value assignedValue
}

type variableTracker struct {
	variables
	current map[string]currentValue
	// lost is true once a statement can change what every later one means.
	lost bool
}

// forget ends the certain value of name in front of the source from end on.
func (tracker *variableTracker) forget(name string, end uint) {
	if value, known := tracker.current[name]; known {
		delete(tracker.current, name)
		if value.since < end {
			tracker.keep(name, certainValue{start: value.since, end: end, values: []assignedValue{value.value}})
		}
	}
}

func (tracker *variableTracker) keep(name string, value certainValue) {
	if tracker.values == nil {
		tracker.values = map[string][]certainValue{}
	}
	tracker.values[name] = append(tracker.values[name], value)
}

func (tracker *variableTracker) forgetAll(end uint) {
	for name := range tracker.current {
		tracker.forget(name, end)
	}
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
		tracker.forget(name, statement.End().Offset())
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

// pathVariables says which variables hold one path. Such a name cannot split
// into several words although its value is not certain.
type pathVariables struct {
	// assigned has every name that the command itself sets.
	assigned map[string]pathKind
	// hidden is true if an assignment can be invisible or words split at other
	// characters. Then nothing is known.
	hidden bool
}

type pathKind int

const (
	noPath pathKind = iota
	// spacedPath is a path that can contain blanks, so it is one word in quotes.
	spacedPath
	plainPath
)

// conventionalDirectories are variables that hold one path by convention, as do
// names like JAVA_HOME, NVM_DIR, ANDROID_SDK_ROOT and CONDA_PREFIX.
var conventionalDirectories = []string{"HOME", "PWD", "OLDPWD", "TMPDIR", "GOPATH", "GOBIN", "VIRTUAL_ENV", "GOROOT"}

func (paths pathVariables) kind(name string) pathKind {
	if paths.hidden {
		return noPath
	}
	if kind, assigned := paths.assigned[name]; assigned {
		return kind
	}
	if slices.Contains(conventionalDirectories, name) || strings.HasSuffix(name, "_HOME") || strings.HasSuffix(name, "_DIR") || strings.HasSuffix(name, "_ROOT") || strings.HasSuffix(name, "_PREFIX") {
		return plainPath
	}
	return noPath
}

// findPathVariables looks at every assignment of a command, wherever it is.
func findPathVariables(file *syntax.File) pathVariables {
	paths := pathVariables{}
	set := func(name string, kind pathKind) {
		if paths.assigned == nil {
			paths.assigned = map[string]pathKind{}
		}
		if known, assigned := paths.assigned[name]; assigned {
			kind = min(kind, known)
		}
		paths.assigned[name] = kind
		paths.hidden = paths.hidden || name == "IFS"
	}
	syntax.Walk(file, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Assign:
			if node.Name == nil || node.Value == nil && node.Naked {
				return true
			}
			if !node.Append && node.Index == nil && node.Array == nil && node.Value != nil {
				set(node.Name.Value, paths.word(node.Value))
			} else {
				set(node.Name.Value, noPath)
			}
		case *syntax.WordIter:
			kind := plainPath
			for _, item := range node.Items {
				kind = min(kind, paths.word(matchedName(item)))
			}
			set(node.Name.Value, kind)
		case *syntax.CallExpr:
			// `A=x command` reaches only the environment of that command.
			if len(node.Args) > 1 {
				name, _ := staticWordParts(node.Args[0].Parts)
				paths.hidden = paths.hidden || name == "eval"
				if name == "read" || name == "printf" || name == "mapfile" || name == "readarray" || name == "getopts" {
					for _, word := range node.Args[1:] {
						text, _ := staticWordParts(word.Parts)
						set(text, noPath)
					}
				}
			}
		}
		return true
	})
	return paths
}

// matchedName stands for the names that a pattern such as `scripts/*.sh` gives a
// loop: each is one path that starts like the pattern.
func matchedName(item *syntax.Word) *syntax.Word {
	name := &syntax.Word{}
	for index, part := range item.Parts {
		if literal, isLiteral := part.(*syntax.Lit); isLiteral && (index > 0 || !strings.ContainsAny(literal.Value[:min(1, len(literal.Value))], "*?[")) {
			part = &syntax.Lit{Value: strings.NewReplacer("*", "", "?", "", "[", "", "]", "").Replace(literal.Value)}
		}
		name.Parts = append(name.Parts, part)
	}
	return name
}

// splittingCharacters end or change a word that holds them outside of quotes.
const splittingCharacters = " \t\r\n*?[]{}\\;&|<>()$`'\""

// word reports whether a value is one path: literal text, a path variable, or
// the answer of a command that prints one.
func (paths pathVariables) word(word *syntax.Word) pathKind {
	kind, first := plainPath, true
	var walk func(parts []syntax.WordPart)
	walk = func(parts []syntax.WordPart) {
		for _, part := range parts {
			text := ""
			switch part := part.(type) {
			case *syntax.DblQuoted:
				walk(part.Parts)
				continue
			case *syntax.Lit:
				text = part.Value
			case *syntax.SglQuoted:
				text = part.Value
				if part.Dollar {
					kind = noPath
				}
			case *syntax.ParamExp:
				inner := noPath
				if plainParameter(part) {
					inner = paths.kind(part.Param.Value)
				}
				if kind = min(kind, max(inner, spacedPath)); first {
					kind = min(kind, inner)
				}
			case *syntax.CmdSubst:
				if !printsOnePath(part.Stmts) {
					if kind = min(kind, spacedPath); first {
						kind = noPath
					}
				}
			default:
				kind = noPath
			}
			if strings.ContainsAny(text, splittingCharacters) {
				kind = min(kind, spacedPath)
			}
			if first && (text != "" && strings.ContainsAny(text[:1], "-+*?[{\\")) {
				kind = noPath
			}
			first = false
		}
	}
	walk(word.Parts)
	if first {
		return noPath
	}
	return kind
}

// printsOnePath reports commands whose output is one path, one hash or one
// number, such as `pwd`, `cd DIR && pwd` or `git rev-parse --show-toplevel`.
func printsOnePath(statements []*syntax.Stmt) bool {
	if len(statements) != 1 {
		return false
	}
	switch command := statements[0].Cmd.(type) {
	case *syntax.BinaryCmd:
		right := printsOnePath([]*syntax.Stmt{command.Y})
		if command.Op == syntax.OrStmt {
			return right && printsOnePath([]*syntax.Stmt{command.X})
		}
		change, isCall := command.X.Cmd.(*syntax.CallExpr)
		if !isCall || len(change.Args) == 0 || command.Op != syntax.AndStmt {
			return false
		}
		name, _ := staticWordParts(change.Args[0].Parts)
		return right && name == "cd"
	case *syntax.CallExpr:
		words := [3]string{}
		for index, word := range command.Args {
			if index < len(words) {
				words[index], _ = staticWordParts(word.Parts)
			}
		}
		switch words[0] {
		case "pwd", "mktemp", "dirname", "realpath", "nproc":
			return true
		case "which", "command":
			return locatedProgram(statements) != ""
		case "git":
			return words[1] == "merge-base" || words[1] == "rev-parse" &&
				(slices.Contains([]string{"--show-toplevel", "--git-dir", "--absolute-git-dir", "--git-common-dir"}, words[2]) || len(command.Args) == 3 && words[2] != "" && words[2][0] != '-')
		case "go":
			return words[1] == "env" && len(command.Args) == 3 && words[2] != "" && !strings.Contains(words[2], "FLAGS")
		case "brew":
			return words[1] == "--prefix"
		}
	}
	return false
}

func plainStatement(statement *syntax.Stmt) bool {
	return !statement.Negated && !statement.Background && !statement.Coprocess && !statement.Disown && len(statement.Redirs) == 0
}

// pureAssignment returns the variables that `A=x B=y` or `export A=x` sets.
func pureAssignment(statement *syntax.Stmt) []*syntax.Assign {
	if !plainStatement(statement) {
		return nil
	}
	switch command := statement.Cmd.(type) {
	case *syntax.CallExpr:
		if len(command.Args) == 0 {
			return command.Assigns
		}
	case *syntax.DeclClause:
		if command.Variant.Value == "export" && !slices.ContainsFunc(command.Args, func(assign *syntax.Assign) bool { return assign.Name == nil }) {
			return command.Args
		}
	}
	return nil
}

func (tracker *variableTracker) assign(assign *syntax.Assign) {
	name, end := assign.Name.Value, assign.End().Offset()
	if assign.Naked && assign.Value == nil {
		// `export NAME` changes no value.
		return
	}
	if name == "IFS" {
		tracker.forgetAll(assign.Pos().Offset())
		tracker.lost = true
		return
	}
	var value assignedValue
	if !assign.Append && assign.Index == nil && assign.Array == nil && assign.Value != nil && !specialVariable(name) {
		value = tracker.assigned(assign.Value)
	}
	tracker.forget(name, assign.Pos().Offset())
	if value != (assignedValue{}) {
		if tracker.current == nil {
			tracker.current = map[string]currentValue{}
		}
		tracker.current[name] = currentValue{since: end, value: value}
	}
}

// uncertainCharacters change the text of an unquoted use.
const uncertainCharacters = " \t\r\n*?[]{}~\\"

// assigningOperators are the arithmetic operators that change a variable.
var assigningOperators = map[syntax.BinAritOperator]bool{
	syntax.Assgn: true, syntax.AddAssgn: true, syntax.SubAssgn: true, syntax.MulAssgn: true, syntax.QuoAssgn: true, syntax.RemAssgn: true,
	syntax.AndAssgn: true, syntax.OrAssgn: true, syntax.XorAssgn: true, syntax.ShlAssgn: true, syntax.ShrAssgn: true,
	syntax.AndBoolAssgn: true, syntax.OrBoolAssgn: true, syntax.XorBoolAssgn: true, syntax.PowAssgn: true,
}

// storesOutput reports a builtin that changes variables. printf does so only
// with -v.
func storesOutput(call *syntax.CallExpr) bool {
	name, static := staticWordParts(call.Args[0].Parts)
	if !static || name != "printf" || len(call.Args) < 2 {
		return true
	}
	first, static := staticWordParts(call.Args[1].Parts)
	return !static || strings.HasPrefix(first, "-v")
}

// assigned returns the certain part of an assigned value. Splitting, globbing
// and brace expansion would change an unquoted use, so such text is unknown.
func (tracker *variableTracker) assigned(word *syntax.Word) assignedValue {
	scope := wordScope{directories: tracker.directories}
	if len(tracker.current) > 0 {
		scope.values = map[string]assignedValue{}
		visitParameters([]*syntax.Word{word}, func(name string) {
			if value, known := tracker.current[name]; known {
				scope.values[name] = value.value
			}
		})
	}
	text, static := staticWordPartsIn(word.Parts, false, scope.values)
	if static {
		if rest, inHome := strings.CutPrefix(text, "~/"); inHome && !strings.ContainsAny(rest, uncertainCharacters) {
			// The assignment expands the home directory.
			return assignedValue{program: path.Base(rest)}
		}
		if strings.ContainsAny(text, uncertainCharacters) {
			text = ""
		}
		return assignedValue{text: text}
	}
	_, program := pathShape(&syntax.Word{Parts: quoteParts(word.Parts)}, scope)
	return assignedValue{program: program}
}

// quoteParts treats an assigned value as quoted, because it never splits.
func quoteParts(parts []syntax.WordPart) []syntax.WordPart {
	quoted := make([]syntax.WordPart, len(parts))
	for index, part := range parts {
		quoted[index] = part
		switch part.(type) {
		case *syntax.ParamExp, *syntax.CmdSubst:
			quoted[index] = &syntax.DblQuoted{Parts: []syntax.WordPart{part}}
		}
	}
	return quoted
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

// statement forgets every name the statement can change, from its start on, and
// records the variables of loops over literal words.
func (tracker *variableTracker) statement(statement *syntax.Stmt) {
	start := statement.Pos().Offset()
	var loops []*syntax.ForClause
	var unknown []*syntax.Word
	var changed, behind []string
	cleared := false
	forget := func(name string) {
		changed = append(changed, name)
		tracker.forget(name, start)
	}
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
				forget(assign.Name.Value)
			}
		case *syntax.LetClause:
			cleared = true
		case *syntax.ArithmExp, *syntax.ArithmCmd:
			// The text of a variable is evaluated as well.
			for _, value := range tracker.current {
				cleared = cleared || strings.Contains(value.value.text, "=")
			}
		case *syntax.BinaryArithm:
			cleared = cleared || assigningOperators[node.Op]
		case *syntax.UnaryArithm:
			cleared = cleared || node.Op == syntax.Inc || node.Op == syntax.Dec
		case *syntax.ForClause:
			if _, isList := node.Loop.(*syntax.WordIter); isList && !node.Select {
				loops = append(loops, node)
			}
		case *syntax.WordIter:
			forget(node.Name.Value)
		case *syntax.ParamExp:
			if node.Exp != nil && (node.Exp.Op == syntax.AssignUnset || node.Exp.Op == syntax.AssignUnsetOrNull) && node.Param != nil {
				forget(node.Param.Value)
			}
		case *syntax.Redirect:
			if node.N != nil {
				// `{name}>file` stores a descriptor.
				forget(strings.Trim(node.N.Value, "{}"))
			}
		case *syntax.CallExpr:
			for _, assign := range node.Assigns {
				if node == statement.Cmd && len(node.Args) > 0 {
					// The shell expands the words of the command first. Some shells
					// keep the value in front of their own commands.
					behind = append(behind, assign.Name.Value)
				} else {
					forget(assign.Name.Value)
				}
				tracker.lost = tracker.lost || assign.Name.Value == "IFS"
			}
			executable, change := tracker.builtin(node)
			if change == changesVariables && !storesOutput(node) {
				change = changesNothing
			}
			tracker.lost = tracker.lost || change == changesEverything
			cleared = cleared || change == changesVariables
			if executable != nil {
				unknown = append(unknown, executable)
			}
		}
		return !tracker.lost
	})
	var turns map[string]assignedTurns
	for _, loop := range loops {
		iteration := loop.Loop.(*syntax.WordIter)
		name := iteration.Name.Value
		// The loop itself is the first change, wherever it stands.
		own := slices.Index(changed, name)
		if tracker.lost || own < 0 || slices.Contains(changed[own+1:], name) {
			continue
		}
		if values := tracker.turns(iteration); len(values) > 0 {
			if turns == nil {
				turns = map[string]assignedTurns{}
			}
			turns[name] = assignedTurns{loop: loop, values: values}
		}
	}
	for _, executable := range unknown {
		// A command that stays unknown is refused anyway, but one that a loop
		// names must not change variables.
		cleared = cleared || !tracker.isProgram(executable, turns)
	}
	if tracker.lost || cleared {
		tracker.forgetAll(start)
		return
	}
	for _, name := range behind {
		tracker.forget(name, statement.End().Offset())
	}
	for name, turn := range turns {
		tracker.keep(name, certainValue{start: turn.loop.DoPos.Offset(), end: turn.loop.DonePos.Offset(), values: turn.values})
	}
}

type assignedTurns struct {
	loop   *syntax.ForClause
	values []assignedValue
}

// turns returns the values of a loop variable if every one is certain.
func (tracker *variableTracker) turns(loop *syntax.WordIter) []assignedValue {
	if specialVariable(loop.Name.Value) || len(loop.Items) > maxLoopTurns {
		return nil
	}
	values := make([]assignedValue, 0, len(loop.Items))
	for _, item := range loop.Items {
		value := tracker.assigned(item)
		if value.text == "" {
			return nil
		}
		values = append(values, value)
	}
	return values
}

// isProgram reports an executable that a loop fills with programs only.
func (tracker *variableTracker) isProgram(executable *syntax.Word, turns map[string]assignedTurns) bool {
	var looped []string
	visitParameters([]*syntax.Word{executable}, func(name string) {
		if _, known := turns[name]; known && !slices.Contains(looped, name) {
			looped = append(looped, name)
		}
	})
	if len(looped) != 1 {
		return false
	}
	if tracker.current == nil {
		tracker.current = map[string]currentValue{}
	}
	before, assigned := tracker.current[looped[0]]
	defer func() {
		delete(tracker.current, looped[0])
		if assigned {
			tracker.current[looped[0]] = before
		}
	}()
	for _, value := range turns[looped[0]].values {
		tracker.current[looped[0]] = currentValue{value: value}
		if text := tracker.assigned(executable).text; text == "" || builtinChanges(text) != changesNothing {
			return false
		}
	}
	return true
}

// builtinChange is what a command of the shell itself can change.
type builtinChange int

const (
	changesNothing builtinChange = iota
	changesVariables
	changesEverything
)

func builtinChanges(name string) builtinChange {
	switch name {
	case "eval", "source", ".", "trap", "alias", "enable", "emulate", "setopt", "unsetopt":
		return changesEverything
	case "read", "unset", "mapfile", "readarray", "getopts", "printf", "wait", "let", "vared", "zparseopts", "builtin", "command":
		return changesVariables
	}
	return changesNothing
}

// builtin returns what a command can change, or its executable if that is
// unknown.
func (tracker *variableTracker) builtin(call *syntax.CallExpr) (unknown *syntax.Word, change builtinChange) {
	for _, word := range call.Args {
		var value assignedValue
		text, static := staticWordParts(word.Parts)
		if !static {
			value = tracker.assigned(word)
			text = value.text
		}
		switch {
		case text == "builtin" || text == "command":
			continue
		case text == "" && value.program == "" && !static:
			return word, changesNothing
		}
		return nil, builtinChanges(text)
	}
	return nil, changesNothing
}

// literalParameter returns the value of `$name` or `${name}`.
func literalParameter(parameter *syntax.ParamExp, values map[string]assignedValue) (string, bool) {
	if !plainParameter(parameter) {
		return "", false
	}
	value := values[parameter.Param.Value]
	return value.text, value.text != ""
}

// oneWordInQuotes reports every expansion but `"$@"` and lists like it.
func oneWordInQuotes(parameter *syntax.ParamExp) bool {
	if parameter.Param == nil || parameter.Param.Value == "@" || parameter.Excl || parameter.Index != nil || parameter.Names != 0 || parameter.NestedParam != nil {
		return false
	}
	if parameter.Exp == nil || parameter.Exp.Word == nil {
		return true
	}
	_, static := staticWordParts(parameter.Exp.Word.Parts)
	return static
}

func plainParameter(parameter *syntax.ParamExp) bool {
	return parameter.Param != nil && parameter.Flags == nil && !parameter.Excl && !parameter.Length && !parameter.Width && !parameter.IsSet && parameter.NestedParam == nil &&
		parameter.Index == nil && len(parameter.Modifiers) == 0 && parameter.Slice == nil && parameter.Repl == nil && parameter.Names == 0 && parameter.Exp == nil
}

// unknownDirectory stands for the part of a program path that only the shell
// knows. The name of the program behind it is certain.
const unknownDirectory = "$DIRECTORY/"

// pathShape returns what is certain of a dynamic word, and the certain name at
// the end if it is the path of a program.
func pathShape(word *syntax.Word, scope wordScope) (known KnownPart, program string) {
	text, dynamic, slash, present := "", false, false, false
	known.Unsplit = true
	expands := func() {
		if !dynamic {
			known.Prefix = text
		}
		text, dynamic, program = "", true, ""
	}
	var walk func(parts []syntax.WordPart, quoted bool)
	walk = func(parts []syntax.WordPart, quoted bool) {
		for _, part := range parts {
			switch part := part.(type) {
			case *syntax.Lit:
				if !quoted {
					if pattern := strings.IndexAny(part.Value, "*?["); pattern >= 0 {
						text += unescapeShellLiteral(part.Value[:pattern], false)
						expands()
						known.Unsplit = false
						continue
					}
				}
				text += unescapeShellLiteral(part.Value, quoted)
				slash = slash || strings.Contains(part.Value, "/")
			case *syntax.SglQuoted:
				present = true
				if part.Dollar {
					expands()
					continue
				}
				text += part.Value
				slash = slash || strings.Contains(part.Value, "/")
			case *syntax.DblQuoted:
				present = true
				walk(part.Parts, true)
			case *syntax.ParamExp:
				kind, value := noPath, assignedValue{}
				if plainParameter(part) {
					kind, value = scope.directories.kind(part.Param.Value), scope.values[part.Param.Value]
				}
				if value.text != "" {
					text += value.text
					slash = slash || strings.Contains(value.text, "/")
					continue
				}
				known.Unsplit = known.Unsplit && (kind == plainPath || quoted && oneWordInQuotes(part))
				known.Path = known.Path || kind != noPath && text == "" && !dynamic
				// A shell always has a home and a working directory.
				present = present || kind == plainPath && (part.Param.Value == "HOME" || part.Param.Value == "PWD")
				expands()
				program = value.program
			case *syntax.CmdSubst:
				onePath := printsOnePath(part.Stmts)
				known.Unsplit = known.Unsplit && (quoted || onePath)
				known.Path = known.Path || onePath && text == "" && !dynamic
				expands()
				program = locatedProgram(part.Stmts)
			default:
				known.Unsplit = known.Unsplit && quoted
				expands()
			}
		}
	}
	walk(word.Parts, false)
	known.Single = known.Unsplit && (present || known.Prefix != "" || text != "")
	if !dynamic {
		return KnownPart{Unsplit: known.Unsplit, Single: known.Single}, ""
	}
	known.Suffix = text
	known.Path = known.Path || known.Prefix != "" && known.Prefix[0] != '-' && known.Prefix[0] != '+' || known.Unsplit && known.Prefix == "" && slash
	if at := strings.LastIndexByte(text, '/'); at >= 0 {
		program = text[at+1:]
	} else if text != "" {
		program = ""
	}
	if !known.Unsplit {
		return known, ""
	}
	return known, program
}

// locatedProgram returns the name that `which NAME` or `command -v NAME` looks up.
func locatedProgram(statements []*syntax.Stmt) string {
	if len(statements) != 1 {
		return ""
	}
	call, isCall := statements[0].Cmd.(*syntax.CallExpr)
	if !isCall || len(call.Args) < 2 || len(call.Args) > 3 {
		return ""
	}
	words := make([]string, len(call.Args))
	for index, word := range call.Args {
		words[index], _ = staticWordParts(word.Parts)
	}
	if name := words[len(words)-1]; len(words) == 2 && words[0] == "which" || len(words) == 3 && words[0] == "command" && words[1] == "-v" {
		return baseName(name)
	}
	return ""
}
