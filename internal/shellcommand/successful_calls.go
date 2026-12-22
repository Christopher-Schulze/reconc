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
}

// testEnvironment names variables that tests commonly get and that do not
// select them.
var testEnvironment = []string{"CI", "FORCE_COLOR", "NO_COLOR", "NODE_ENV", "RUST_BACKTRACE"}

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
	walk := callWalk{directory: "."}
	walk.statements(file.Stmts)
	return walk.calls
}

type callWalk struct {
	calls     []Call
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
	case *syntax.Subshell:
		inner := callWalk{directory: walk.directory}
		inner.statements(command.Stmts)
		walk.calls = append(walk.calls, inner.calls...)
	case *syntax.Block:
		walk.statements(command.Stmts)
	case *syntax.CallExpr:
		walk.call(command)
	default:
		walk.lost = true
	}
}

func (walk *callWalk) call(call *syntax.CallExpr) {
	words := make([]string, 0, len(call.Args))
	for _, word := range call.Args {
		text, static := staticWordParts(word.Parts)
		if !static {
			// An argument the shell computes, for example of echo, changes
			// neither the directory nor the outcome of the other calls.
			walk.lost = len(words) == 0 || slices.Contains([]string{"cd", "pushd", "popd", "eval", "source", ".", "exec"}, words[0])
			return
		}
		words = append(words, text)
	}
	if len(words) == 0 {
		walk.lost = true
		return
	}
	switch words[0] {
	case "cd":
		if len(words) != 2 || strings.HasPrefix(words[1], "-") || strings.HasPrefix(words[1], "~") || path.IsAbs(words[1]) || len(call.Assigns) > 0 {
			walk.lost = true
			return
		}
		walk.directory = path.Join(walk.directory, words[1])
		return
	case "pushd", "popd", "eval", "source", ".", "exec", "exit", "return", "set", "export", "unset", "alias":
		walk.lost = true
		return
	}
	for _, assignment := range call.Assigns {
		if assignment.Name == nil || !slices.Contains(testEnvironment, assignment.Name.Value) {
			return
		}
	}
	walk.calls = append(walk.calls, Call{Directory: walk.directory, Words: words})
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
