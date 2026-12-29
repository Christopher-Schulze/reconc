package shellcommand

import (
	"path"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"reconc.dev/reconc/internal/lazyregexp"
)

// testRunner lists the arguments of one test runner that change its output,
// speed or strictness, but never leave out a test.
type testRunner struct {
	words []string
	// bare flags stand alone; valued flags take "=value" or the next word.
	bare   []string
	valued []string
	// passed holds the bare flags accepted after a "--" separator.
	passed []string
}

var scriptFlags = []string{
	"--ci", "--color", "--coverage", "--no-color", "--run", "--runInBand", "--silent", "--verbose",
	"--watch=false", "--watchAll=false", "-i", "-s",
}

var pytestFlags = testRunner{
	bare: []string{
		"--cov", "--no-header", "--quiet", "--showlocals", "--verbose", "-l", "-q", "-qq", "-rA", "-ra", "-s", "-v", "-vv", "-vvv", "-x",
		"--exitfirst", "--strict-markers", "--strict-config",
	},
	valued: []string{"--color", "--cov", "--cov-report", "--durations", "--junitxml", "--numprocesses", "--tb", "-n"},
}

var testRunners = []testRunner{
	{
		words:  []string{"go", "test"},
		bare:   []string{"-cover", "-failfast", "-json", "-race", "-trimpath", "-v", "-x"},
		valued: []string{"-count", "-covermode", "-coverpkg", "-coverprofile", "-cpu", "-p", "-parallel", "-shuffle", "-timeout", "-vet"},
	},
	{
		words: []string{"cargo", "test"},
		bare: []string{
			"--all", "--frozen", "--locked", "--no-fail-fast", "--offline", "--quiet", "--release", "--verbose", "--workspace", "-q", "-v", "-vv",
		},
		valued: []string{"--color", "--jobs", "-j"},
		passed: []string{"--nocapture", "--show-output", "--test-threads=1"},
	},
	{
		words:  []string{"cargo", "nextest", "run"},
		bare:   []string{"--all", "--frozen", "--locked", "--no-fail-fast", "--offline", "--release", "--verbose", "--workspace", "-v"},
		valued: []string{"--color", "--test-threads", "-j"},
	},
	pytestFlags.named("pytest"),
	pytestFlags.named("python", "-m", "pytest"),
	pytestFlags.named("python3", "-m", "pytest"),
	pytestFlags.named("uv", "run", "pytest"),
	pytestFlags.named("poetry", "run", "pytest"),
	pytestFlags.named("pdm", "run", "pytest"),
	pytestFlags.named("pipenv", "run", "pytest"),
	{words: []string{"npm", "test"}, bare: scriptFlags, passed: scriptFlags},
	{words: []string{"npm", "run", "test"}, bare: scriptFlags, passed: scriptFlags},
	{words: []string{"pnpm", "test"}, bare: scriptFlags, passed: scriptFlags},
	{words: []string{"pnpm", "run", "test"}, bare: scriptFlags, passed: scriptFlags},
	{words: []string{"yarn", "test"}, bare: scriptFlags, passed: scriptFlags},
	{words: []string{"yarn", "run", "test"}, bare: scriptFlags, passed: scriptFlags},
	{words: []string{"bun", "run", "test"}, bare: scriptFlags, passed: scriptFlags},
	{words: []string{"npx", "vitest", "run"}, bare: scriptFlags},
	{words: []string{"npx", "jest"}, bare: scriptFlags},
	{words: []string{"bun", "test"}, bare: []string{"--bail", "--coverage"}, valued: []string{"--timeout"}},
	{words: []string{"make", "test"}, bare: []string{"--silent", "-k", "-s"}, valued: []string{"-j"}},
	mavenFlags.named("mvn", "test"),
	mavenFlags.named("mvn", "verify"),
	mavenFlags.named("./mvnw", "test"),
	mavenFlags.named("./mvnw", "verify"),
	gradleFlags.named("gradle", "test"),
	gradleFlags.named("./gradlew", "test"),
	gradleFlags.named("./gradlew", "check"),
	gradleFlags.named("./gradlew", "build"),
	{words: []string{"dotnet", "test"}, bare: []string{"--no-restore", "--nologo"}, valued: []string{"--configuration", "--verbosity", "-c", "-v"}},
}

var mavenFlags = testRunner{bare: []string{"--batch-mode", "--no-transfer-progress", "--quiet", "-B", "-ntp", "-q"}}

var gradleFlags = testRunner{bare: []string{"--console=plain", "--info", "--no-daemon", "--quiet", "--rerun-tasks", "--stacktrace", "-i", "-q", "-s"}}

func (runner testRunner) named(words ...string) testRunner {
	runner.words = words
	return runner
}

// RunsSameTests reports whether command is the expected test command with
// arguments that do not leave out a test, such as -v or -race. An argument the
// runner's list does not know, such as -run or a package, never qualifies.
// Callers remove supported trailing redirects separately.
func RunsSameTests(command, expected string) bool {
	if len(command) > maxCommandBytes || !strings.Contains(expected, "test") || !strings.Contains(command, "test") {
		return false
	}
	before, arguments := finalStaticCall(command)
	expectedBefore, expectedArguments := finalStaticCall(expected)
	if len(arguments) == 0 || before != expectedBefore {
		return false
	}
	for _, runner := range testRunners {
		size := len(runner.words)
		if len(expectedArguments) < size || !slices.Equal(expectedArguments[:size], runner.words) {
			continue
		}
		if len(arguments) < size || !slices.Equal(arguments[:size], runner.words) {
			return false
		}
		rest, neutral := runner.split(arguments[size:])
		expectedRest, expectedNeutral := runner.split(expectedArguments[size:])
		return slices.Equal(rest, expectedRest) && !slices.ContainsFunc(expectedNeutral, func(argument string) bool {
			return !slices.Contains(neutral, argument)
		})
	}
	return false
}

// split separates the arguments that decide which tests run from the others.
func (runner testRunner) split(arguments []string) (rest, neutral []string) {
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		if runner.words[0] == "go" && strings.HasPrefix(argument, "--") {
			argument = argument[1:]
		}
		if argument == "--" {
			passed := arguments[index+1:]
			if len(passed) > 0 && !slices.ContainsFunc(passed, func(one string) bool { return !slices.Contains(runner.passed, one) }) {
				return rest, append(neutral, passed...)
			}
			return append(rest, arguments[index:]...), neutral
		}
		if slices.Contains(runner.bare, argument) {
			neutral = append(neutral, argument)
			continue
		}
		name, value, joined := strings.Cut(argument, "=")
		if !joined && slices.Contains(runner.valued, argument) && index+1 < len(arguments) {
			index++
			value, joined = arguments[index], true
		}
		if !joined && len(argument) > 2 && slices.Contains(runner.valued, argument[:2]) && strings.Trim(argument[2:], "0123456789") == "" {
			name, value, joined = argument[:2], argument[2:], true
		}
		// A run count of zero runs nothing.
		if joined && slices.Contains(runner.valued, name) && value != "" && (name != "-count" || strings.Trim(value, "0") != "") {
			neutral = append(neutral, name+"="+value)
			continue
		}
		rest = append(rest, arguments[index])
	}
	return rest, neutral
}

// finalStaticCall returns the text before the last simple command and its
// words. It returns no words unless that command ends the text and has neither
// expansions nor assignments, because both can change what runs.
func finalStaticCall(command string) (string, []string) {
	state := newParserState()
	file, err := state.parse(command, "test-arguments")
	if err != nil {
		return "", nil
	}
	var last *syntax.CallExpr
	syntax.Walk(file, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && int(call.End().Offset()) == len(command) {
			last = call
			return false
		}
		return true
	})
	if last == nil || len(last.Assigns) > 0 {
		return "", nil
	}
	words := make([]string, 0, len(last.Args))
	for _, word := range last.Args {
		text, static := staticWordParts(word.Parts)
		if !static {
			return "", nil
		}
		words = append(words, text)
	}
	return command[:last.Pos().Offset()], withoutVirtualEnvironment(words)
}

// withoutVirtualEnvironment names the program of a Python virtual environment
// in the working directory as an activated environment does.
func withoutVirtualEnvironment(words []string) []string {
	if len(words) == 0 {
		return words
	}
	for _, environment := range []string{".venv/bin/", "venv/bin/"} {
		program, found := strings.CutPrefix(strings.TrimPrefix(words[0], "./"), environment)
		if found && slices.Contains([]string{"pytest", "python", "python3"}, program) {
			words[0] = program
		}
	}
	return words
}

// GoTypeCheck selects one vet analyzer that needs no facts, so vet costs little
// more than the type check, which covers the test files as well.
const GoTypeCheck = "-nilfunc"

// GoBuildCheck turns a `go test` command into the command that only checks that
// the same packages and their tests compile. It reports false for any other
// command and for arguments whose meaning it does not know.
func GoBuildCheck(command string) (string, bool) {
	return goCommand(command, []string{"go", "vet", GoTypeCheck}, nil, false)
}

// GoTestOf limits a `go test` command to packages. It reports false where
// GoBuildCheck does.
func GoTestOf(command string, packages []string) (string, bool) {
	return goCommand(command, []string{"go", "test"}, packages, true)
}

var pythonProgram = lazyregexp.New(`^python[\d.]*$`)

// WithTestOptions gives options to the go test or pytest that ends the command.
// Tests can start a runner of their own, and it would inherit an environment.
// It reports false if the command does not end with such a call.
func WithTestOptions(command string, goTest, pytest []string) (string, bool) {
	state := newParserState()
	file, err := state.parse(command, "test-options")
	if err != nil {
		return "", false
	}
	var last *syntax.CallExpr
	syntax.Walk(file, func(node syntax.Node) bool {
		if call, ok := node.(*syntax.CallExpr); ok && int(call.End().Offset()) == len(command) {
			last = call
			return false
		}
		return true
	})
	if last == nil {
		return "", false
	}
	var words []string
	for _, word := range last.Args {
		text, static := staticWordParts(word.Parts)
		if !static {
			break
		}
		words = append(words, text)
	}
	if len(words) > 0 {
		// The program may be named by its path or its version.
		words[0] = path.Base(words[0])
		if pythonProgram.MatchString(words[0]) {
			words[0] = "python"
		}
	}
	for _, runner := range testRunners {
		size := len(runner.words)
		if len(words) < size || !slices.Equal(words[:size], runner.words) {
			continue
		}
		options := goTest
		if runner.words[len(runner.words)-1] == "pytest" {
			options = pytest
		} else if runner.words[0] != "go" {
			return "", false
		}
		if runner.words[0] == "go" && len(words) > size && strings.HasPrefix("-"+strings.TrimLeft(words[size], "-"), "-C") {
			// This flag has to be the first one.
			if size++; words[size-1] == "-C" || words[size-1] == "--C" {
				size++
			}
			if size > len(last.Args) {
				return "", false
			}
		}
		at := int(last.Args[size-1].End().Offset())
		text := command[:at]
		for _, option := range options {
			quoted, err := syntax.Quote(option, syntax.LangPOSIX)
			if err != nil {
				return "", false
			}
			text += " " + quoted
		}
		return text + command[at:], true
	}
	return "", false
}

var changedDirectory = lazyregexp.New(`\bcd[ \t]+[^\s;&|]+`)

// otherTests finds a command that may run tests, but no directory of that name.
var otherTests = lazyregexp.New(`(?i)(?:^|[\s;&|(])(?:[\w./-]*tests?|[\w./-]+[ \t]+(?:run[ \t]+)?tests?|\S*py\.?test\S*)(?:$|[\s;&|)])`)

// cargoFlags choose what cargo builds. cargo check knows the same ones.
var (
	cargoFlags  = []string{"--workspace", "--all", "--all-features", "--no-default-features", "--release", "-r", "--offline", "--locked", "--frozen"}
	cargoValues = []string{"-p", "--package", "--exclude", "-F", "--features", "--manifest-path", "--target", "--target-dir", "--profile", "--cargo-profile", "--config", "-Z"}
)

// CargoBuildCheck turns a `cargo test` command into the command that only checks
// that the same crates and their tests compile.
func CargoBuildCheck(command string) (string, bool) {
	before, arguments := finalStaticCall(command)
	if len(arguments) < 2 || arguments[0] != "cargo" {
		return "", false
	}
	rest := arguments[2:]
	switch {
	case arguments[1] == "test" || arguments[1] == "t":
	case arguments[1] == "nextest" && len(rest) > 0 && (rest[0] == "run" || rest[0] == "r"):
		rest = rest[1:]
	default:
		return "", false
	}
	if otherTests.MatchString(changedDirectory.ReplaceAllString(before, "")) {
		return "", false
	}
	check := []string{"cargo", "check", "--quiet", "--tests"}
	for index := 0; index < len(rest) && rest[index] != "--"; index++ {
		name, value, joined := strings.Cut(rest[index], "=")
		switch {
		case slices.Contains(cargoFlags, rest[index]):
			check = append(check, rest[index])
		case slices.Contains(cargoValues, name):
			if !joined {
				if index++; index == len(rest) {
					return "", false
				}
				value = rest[index]
			}
			if name == "--cargo-profile" {
				name = "--profile"
			}
			check = append(check, name, value)
		}
	}
	for index, argument := range check {
		quoted, err := syntax.Quote(argument, syntax.LangPOSIX)
		if err != nil {
			return "", false
		}
		check[index] = quoted
	}
	return before + strings.Join(check, " "), true
}

func goCommand(command string, check, packages []string, tests bool) (string, bool) {
	before, arguments := finalStaticCall(command)
	if len(arguments) < 2 || arguments[0] != "go" || arguments[1] != "test" {
		return "", false
	}
	if otherTests.MatchString(changedDirectory.ReplaceAllString(before, "")) {
		// Failing tests there are no failed build, and their packages do not
		// belong to this call.
		return "", false
	}
	rest, neutral := testRunners[0].split(arguments[2:])
	if tests {
		// These change how a test runs. Only the measurement of coverage does not.
		for _, option := range neutral {
			if !strings.HasPrefix(option, "-cover") {
				check = append(check, option)
			}
		}
	}
	for index := 0; index < len(rest); index++ {
		argument := rest[index]
		if !strings.HasPrefix(argument, "-") {
			if !tests {
				check = append(check, argument)
			}
			continue
		}
		name, _, joined := strings.Cut("-"+strings.TrimLeft(argument, "-"), "=")
		kept := name == "-tags" || name == "-mod" || name == "-modfile" || tests && (name == "-run" || name == "-skip")
		switch {
		case name == "-short":
			if tests {
				check = append(check, argument)
			}
			continue
		case !kept && name != "-run" && name != "-skip":
			return "", false
		case !joined && index+1 == len(rest):
			return "", false
		}
		values := rest[index : index+1]
		if !joined {
			values = rest[index : index+2]
			index++
		}
		if kept {
			check = append(check, values...)
		}
	}
	check = append(check, packages...)
	for index, argument := range check {
		quoted, err := syntax.Quote(argument, syntax.LangPOSIX)
		if err != nil {
			return "", false
		}
		check[index] = quoted
	}
	return before + strings.Join(check, " "), true
}
