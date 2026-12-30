package shellcommand

import (
	"path"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Call is a simple command without expansions, and the directory it ran in,
// relative to the start of the command line.
type Call struct {
	Directory string
	Words     []string
	// Text is the call as written, with its redirects and without the
	// variables in front of it.
	Text string
	// Alone means that a failure of the command line is one of this call.
	Alone bool
	// Enclosed means that steps before and after the call may exchange files,
	// as in `git stash && go test && git stash pop`. Then neither the content
	// before the command line nor the one after it is what the call saw.
	Enclosed bool
	step     int
}

// testEnvironment names variables that tests commonly get and that do not
// select them.
var testEnvironment = []string{"CI", "FORCE_COLOR", "NO_COLOR", "NODE_ENV", "RUST_BACKTRACE"}

// shellStateBuiltins of bash, dash and zsh change what a later call of the same
// shell runs or what the shell itself reports.
var shellStateBuiltins = []string{
	"pushd", "popd", "eval", "source", ".", "exec", "exit", "return", "set", "export", "unset", "alias",
	"builtin", "command", "enable", "getopts", "hash", "let", "mapfile", "read", "readarray", "shopt", "trap", "unalias", "wait",
	"autoload", "disable", "emulate", "setopt", "unsetopt", "vared", "zmodload",
}

// transparentWrappers start the program behind them and report its result. They change
// neither what it reads nor where it runs.
var transparentWrappers = []string{"caffeinate", "command", "env", "genv", "gnice", "gnohup", "gstdbuf", "gtime", "gtimeout", "nice", "nocorrect", "noglob", "nohup", "stdbuf", "time", "timeout"}

// SuccessfulCalls returns the calls that must have succeeded when the whole
// command line did: a single call, a chain joined by &&, or the last one of
// several in sequence, whose result is the one of the line. Everything it
// cannot follow is left out, so the list is never too long.
func SuccessfulCalls(command string) []Call {
	if len(command) > maxCommandBytes {
		return nil
	}
	state := newParserState()
	file, err := state.parse(command, "successful-calls")
	if err != nil {
		return nil
	}
	walk := callWalk{source: command, directory: "."}
	walk.statements(file.Stmts)
	if walk.lost {
		walk.steps = append(walk.steps, chainStep{})
	}
	unsteady := func(step chainStep) bool { return !step.steady }
	heard := 0
	for _, step := range walk.steps {
		if !step.unheard {
			heard++
		}
	}
	for index := range walk.calls {
		call := &walk.calls[index]
		call.Alone = heard == 1
		call.Enclosed = slices.ContainsFunc(walk.steps[:call.step], unsteady) && slices.ContainsFunc(walk.steps[call.step+1:], unsteady)
	}
	return walk.calls
}

// chainStep is one command of a command line, except for a change of the directory.
type chainStep struct {
	// steady says that it is known not to exchange files.
	steady bool
	// unheard says that the command line does not tell how it ended.
	unheard bool
}

// CommandLine spells the call as the command line it would be alone.
func (call Call) CommandLine() string {
	if call.Directory == "." {
		return call.Text
	}
	directory, err := syntax.Quote(call.Directory, syntax.LangPOSIX)
	if err != nil {
		return ""
	}
	return "cd " + directory + " && " + call.Text
}

type callWalk struct {
	source    string
	calls     []Call
	steps     []chainStep
	directory string
	// lost is true after a step whose directory or outcome is unknown.
	lost bool
	// stops is true after set -e: a script that goes on had no failing command.
	stops bool
}

// statements follows commands in sequence. The last one gives the result, and nobody
// learns how the others ended, so a change of the directory among them is uncertain.
func (walk *callWalk) statements(statements []*syntax.Stmt) {
	if len(statements) == 0 {
		walk.lost = true
		return
	}
	last := len(statements) - 1
	for _, statement := range statements[:last] {
		calls, steps, directory := len(walk.calls), len(walk.steps), walk.directory
		walk.statement(statement)
		walk.calls = walk.calls[:calls]
		for index := steps; index < len(walk.steps); index++ {
			walk.steps[index].unheard = true
		}
		if _, plain := statement.Cmd.(*syntax.CallExpr); !plain || !walk.stops {
			walk.lost = walk.lost || walk.directory != directory
		}
	}
	walk.statement(statements[last])
}

func (walk *callWalk) statement(statement *syntax.Stmt) {
	if walk.lost || statement.Negated || statement.Background || statement.Coprocess {
		walk.lost = true
		return
	}
	switch command := statement.Cmd.(type) {
	case *syntax.BinaryCmd:
		if command.Op == syntax.AndStmt {
			walk.statement(command.X)
			walk.statement(command.Y)
			return
		}
		// zsh runs the last part of a pipeline in the shell itself. After || it is
		// unknown which side ran.
		walk.lost = command.Op != syntax.Pipe && command.Op != syntax.PipeAll || changesItsShell(command.Y)
		walk.steps = append(walk.steps, chainStep{steady: steady(statement)})
	case *syntax.Subshell:
		inner := callWalk{source: walk.source, directory: walk.directory, steps: walk.steps}
		inner.statements(command.Stmts)
		walk.calls, walk.steps = append(walk.calls, inner.calls...), inner.steps
		if inner.lost || slices.ContainsFunc(statement.Redirs, unsteadyRedirect) {
			walk.steps = append(walk.steps, chainStep{})
		}
	case *syntax.Block:
		walk.statements(command.Stmts)
		if slices.ContainsFunc(statement.Redirs, unsteadyRedirect) {
			walk.steps = append(walk.steps, chainStep{})
		}
	case *syntax.TimeClause:
		if command.Stmt == nil {
			walk.lost = true
			return
		}
		walk.statement(command.Stmt)
	case *syntax.DeclClause:
		walk.lost = command.Variant.Value != "export" || !harmlessVariables(command.Args)
	case *syntax.CallExpr:
		walk.steps = append(walk.steps, chainStep{steady: steady(statement)})
		walk.call(command, statement.End().Offset())
	default:
		walk.lost = true
	}
}

func (walk *callWalk) call(call *syntax.CallExpr, end uint) {
	words := make([]string, 0, len(call.Args))
	for _, word := range call.Args {
		value, static := staticWordParts(word.Parts)
		if !static {
			// An argument the shell computes, for example of echo, changes
			// neither the directory nor the outcome of the other calls.
			unknownOption := len(words) == 1 && words[0] == "printf"
			walk.lost = len(words) == 0 || words[0] == "cd" || unknownOption || changesShellState(words)
			return
		}
		words = append(words, value)
	}
	if len(words) == 0 {
		walk.lost = true
		return
	}
	if (activatesEnvironment(words) || harmlessShellOptions(words)) && len(call.Assigns) == 0 {
		walk.steps = walk.steps[:len(walk.steps)-1]
		if words[0] == "set" {
			walk.stops = (walk.stops || stopsAtFailure(words, "-")) && !stopsAtFailure(words, "+")
		}
		return
	}
	arguments := call.Args
	if skipped := transparentWords(words); skipped > 0 {
		words, arguments = words[skipped:], arguments[skipped:]
	}
	if changesShellState(words) {
		walk.lost = true
		return
	}
	if words[0] == "cd" {
		if len(words) != 2 || strings.HasPrefix(words[1], "-") || strings.HasPrefix(words[1], "~") || path.IsAbs(words[1]) || len(call.Assigns) > 0 {
			walk.lost = true
			return
		}
		walk.directory = path.Join(walk.directory, words[1])
		walk.steps = walk.steps[:len(walk.steps)-1]
		return
	}
	if !harmlessVariables(call.Assigns) {
		return
	}
	text := walk.source[arguments[0].Pos().Offset():end]
	walk.calls = append(walk.calls, Call{Directory: walk.directory, Words: words, Text: text, step: len(walk.steps) - 1})
}

// changesItsShell reports a statement that may change the directory or the state of the
// shell that runs it.
func changesItsShell(statement *syntax.Stmt) bool {
	changes := false
	syntax.Walk(statement, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Subshell, *syntax.CmdSubst, *syntax.ProcSubst:
			return false
		case *syntax.DeclClause, *syntax.LetClause, *syntax.ArithmCmd, *syntax.FuncDecl, *syntax.ForClause:
			changes = true
		case *syntax.CallExpr:
			name, static := "", len(node.Args) > 0
			if static {
				name, static = staticWordParts(node.Args[0].Parts)
			}
			changes = changes || !static || name == "cd" || changesShellState([]string{name})
		}
		return !changes
	})
	return changes
}

// harmlessVariables reports assignments that select no test.
func harmlessVariables(assignments []*syntax.Assign) bool {
	return !slices.ContainsFunc(assignments, func(assignment *syntax.Assign) bool {
		return assignment.Name == nil || assignment.Naked || assignment.Append || assignment.Index != nil || assignment.Array != nil ||
			!slices.Contains(testEnvironment, assignment.Name.Value)
	})
}

// harmlessShellOptions recognizes set -e and its companions. They end a script early or
// print it, but a script that succeeds ran to its end.
func harmlessShellOptions(words []string) bool {
	if words[0] != "set" || len(words) == 1 {
		return false
	}
	for index := 1; index < len(words); index++ {
		option := words[index]
		if len(option) < 2 || option[0] != '-' && option[0] != '+' || strings.Trim(option[1:], "euxo") != "" {
			return false
		}
		if strings.Contains(option, "o") {
			if index++; index == len(words) || !slices.Contains([]string{"errexit", "nounset", "pipefail", "xtrace"}, words[index]) {
				return false
			}
		}
	}
	return true
}

// stopsAtFailure reports whether set turns errexit on (sign -) or off (sign +).
func stopsAtFailure(words []string, sign string) bool {
	for index, word := range words[1:] {
		if options, found := strings.CutPrefix(word, sign); found && (strings.Contains(options, "e") ||
			strings.Contains(options, "o") && index+2 < len(words) && words[index+2] == "errexit") {
			return true
		}
	}
	return false
}

// transparentWords counts the words in front of a program that only start it, with
// their options, as in timeout 60 go test. It returns 0 if one of them changes more.
func transparentWords(words []string) int {
	literal := make([]commandWord, len(words))
	for index, word := range words {
		literal[index].value = word
	}
	program, through, resolved := effectiveWords(literal)
	if !resolved || len(program) == 0 || len(through) == 0 {
		return 0
	}
	skipped := len(words) - len(program)
	for _, name := range through {
		if !slices.Contains(transparentWrappers, name) {
			return 0
		}
	}
	for index, word := range words[:skipped] {
		name, _, _ := strings.Cut(word, "=")
		environment := index > 0 && (words[index-1] == "env" || words[index-1] == "genv")
		if isAssignment(word) && !slices.Contains(testEnvironment, name) || environment && strings.HasPrefix(word, "-") {
			return 0
		}
	}
	return skipped
}

// activatesEnvironment recognizes the activation of a Python environment in the
// working directory. It only puts the programs of that environment first.
func activatesEnvironment(words []string) bool {
	return len(words) == 2 && (words[0] == "source" || words[0] == ".") &&
		slices.Contains([]string{".venv/bin/activate", "venv/bin/activate"}, strings.TrimPrefix(words[1], "./"))
}

func changesShellState(words []string) bool {
	return slices.Contains(shellStateBuiltins, words[0]) || words[0] == "printf" && len(words) > 1 && strings.HasPrefix(words[1], "-v")
}

// TestSelection returns the arguments of a test command that can select
// tests. It reports false when no known runner is called.
func TestSelection(words []string) ([]string, bool) {
	for _, runner := range testRunners {
		if len(words) >= len(runner.words) && slices.Equal(words[:len(runner.words)], runner.words) {
			rest, _ := runner.split(words[len(runner.words):])
			return rest, true
		}
	}
	return nil, false
}

// NeutralScriptArgument reports whether an argument for the script of a package
// manager leaves every test in.
func NeutralScriptArgument(argument string) bool {
	return slices.Contains(scriptFlags, argument)
}
