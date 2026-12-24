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
	// Alone means that no other step of the command line can have failed.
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

// SuccessfulCalls returns the calls that must have succeeded when the whole
// command line did: a single call, or a chain joined by &&. Everything it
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
		walk.steps = append(walk.steps, false)
	}
	for index := range walk.calls {
		call := &walk.calls[index]
		call.Alone = len(walk.steps) == 1
		call.Enclosed = slices.Contains(walk.steps[:call.step], false) && slices.Contains(walk.steps[call.step+1:], false)
	}
	return walk.calls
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
	source string
	calls  []Call
	// steps says for each step in order whether it is known not to exchange
	// files. A change of the directory is no step.
	steps     []bool
	directory string
	// lost is true after a step whose directory or outcome is unknown.
	lost bool
}

func (walk *callWalk) statements(statements []*syntax.Stmt) {
	if len(statements) != 1 {
		walk.lost = true
		return
	}
	walk.statement(statements[0])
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
		// The parts of a pipeline cannot change the directory. After || it is
		// unknown which side ran.
		walk.lost = command.Op != syntax.Pipe && command.Op != syntax.PipeAll
		walk.steps = append(walk.steps, steady(statement))
	case *syntax.Subshell:
		inner := callWalk{source: walk.source, directory: walk.directory, steps: walk.steps}
		inner.statements(command.Stmts)
		walk.calls, walk.steps = append(walk.calls, inner.calls...), inner.steps
		if inner.lost || slices.ContainsFunc(statement.Redirs, unsteadyRedirect) {
			walk.steps = append(walk.steps, false)
		}
	case *syntax.Block:
		walk.statements(command.Stmts)
		if slices.ContainsFunc(statement.Redirs, unsteadyRedirect) {
			walk.steps = append(walk.steps, false)
		}
	case *syntax.CallExpr:
		walk.steps = append(walk.steps, steady(statement))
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
	if activatesEnvironment(words) && len(call.Assigns) == 0 {
		walk.steps = walk.steps[:len(walk.steps)-1]
		return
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
	for _, assignment := range call.Assigns {
		if assignment.Name == nil || !slices.Contains(testEnvironment, assignment.Name.Value) {
			return
		}
	}
	text := walk.source[call.Args[0].Pos().Offset():end]
	walk.calls = append(walk.calls, Call{Directory: walk.directory, Words: words, Text: text, step: len(walk.steps) - 1})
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
