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
	// spellings are the words and other ones for the same call.
	spellings [][]string
	// leading means that the arguments may also stand in front of the last word, as
	// in make -j4 test.
	leading bool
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

var testRunners = withOwnWords([]testRunner{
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
		valued:    []string{"--color", "--jobs", "-j"},
		passed:    []string{"--nocapture", "--show-output", "--test-threads=1"},
		spellings: [][]string{{"cargo", "t"}},
		leading:   true,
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
	{
		words: []string{"npm", "test"}, bare: scriptFlags, passed: scriptFlags, leading: true,
		spellings: [][]string{{"npm", "t"}, {"npm", "tst"}, {"npm", "run", "test"}, {"npm", "run-script", "test"}},
	},
	{
		words: []string{"pnpm", "test"}, bare: scriptFlags, passed: scriptFlags, leading: true,
		spellings: [][]string{{"pnpm", "t"}, {"pnpm", "tst"}, {"pnpm", "run", "test"}},
	},
	{
		words: []string{"yarn", "test"}, bare: scriptFlags, passed: scriptFlags, leading: true,
		spellings: [][]string{{"yarn", "run", "test"}},
	},
	{words: []string{"bun", "run", "test"}, bare: scriptFlags, passed: scriptFlags, leading: true},
	{words: []string{"npx", "vitest", "run"}, bare: scriptFlags},
	{words: []string{"npx", "jest"}, bare: scriptFlags},
	{words: []string{"bun", "test"}, bare: []string{"--bail", "--coverage"}, valued: []string{"--timeout"}},
	{words: []string{"make", "test"}, bare: []string{"--jobs", "--silent", "-j", "-k", "-s"}, valued: []string{"--jobs", "-j"}, leading: true},
	mavenFlags.named("mvn", "test"),
	mavenFlags.named("mvn", "verify"),
	mavenFlags.named("./mvnw", "test"),
	mavenFlags.named("./mvnw", "verify"),
	gradleFlags.named("gradle", "test"),
	gradleFlags.named("gradle", "check"),
	gradleFlags.named("gradle", "build"),
	gradleFlags.named("./gradlew", "test"),
	gradleFlags.named("./gradlew", "check"),
	gradleFlags.named("./gradlew", "build"),
	{words: []string{"dotnet", "test"}, bare: []string{"--no-restore", "--nologo"}, valued: []string{"--configuration", "--verbosity", "-c", "-v"}},
})

func withOwnWords(runners []testRunner) []testRunner {
	for index := range runners {
		runners[index].spellings = append([][]string{runners[index].words}, runners[index].spellings...)
	}
	return runners
}

// clean removes what an earlier build left, and the tests run the same.
var mavenFlags = testRunner{leading: true, bare: []string{"--batch-mode", "--no-transfer-progress", "--quiet", "-B", "-ntp", "-q", "clean"}}

var gradleFlags = testRunner{leading: true, bare: []string{"--console=plain", "--info", "--no-daemon", "--quiet", "--rerun-tasks", "--stacktrace", "-i", "-q", "-s", "clean"}}

func (runner testRunner) named(words ...string) testRunner {
	runner.words = words
	return runner
}

// RunsSameTests reports whether command is the expected test command, also in another
// spelling such as npm run test for npm test, with arguments that do not leave out a
// test, such as -v or -race. An argument the runner's list does not know, such as -run
// or a package, never qualifies. Callers remove supported trailing redirects separately.
func RunsSameTests(command, expected string) bool {
	if len(command) > maxCommandBytes || !slices.ContainsFunc(testRunners, func(runner testRunner) bool {
		return runner.mayStart(expected) && runner.mayStart(command)
	}) {
		return false
	}
	before, arguments := finalStaticCall(command)
	expectedBefore, expectedArguments := finalStaticCall(expected)
	if len(arguments) == 0 || before != expectedBefore {
		return false
	}
	for _, runner := range testRunners {
		expectedArguments, known := runner.arguments(expectedArguments)
		if !known {
			continue
		}
		arguments, same := runner.arguments(arguments)
		if !same {
			return false
		}
		rest, neutral := runner.split(arguments)
		expectedRest, expectedNeutral := runner.split(expectedArguments)
		return slices.Equal(rest, expectedRest) && !slices.ContainsFunc(expectedNeutral, func(argument string) bool {
			return !slices.Contains(neutral, argument)
		})
	}
	return false
}

// mayStart rules out most texts without reading them as a command.
func (runner testRunner) mayStart(text string) bool {
	return strings.Contains(text, runner.words[0]) && (len(runner.words) == 1 || slices.ContainsFunc(runner.spellings, func(words []string) bool {
		return strings.Contains(text, " "+words[len(words)-1])
	}))
}

// arguments returns what a call of the runner gives it besides its words, or false
// for another command.
func (runner testRunner) arguments(call []string) ([]string, bool) {
	for _, words := range runner.spellings {
		if arguments, found := runner.after(words, call); found {
			return arguments, true
		}
	}
	return nil, false
}

func (runner testRunner) after(words, call []string) ([]string, bool) {
	var arguments []string
	for index := 0; index < len(call); {
		if call[index] == words[0] {
			index++
			if words = words[1:]; len(words) == 0 {
				return append(arguments, call[index:]...), true
			}
			continue
		}
		if !runner.leading || index == 0 {
			return nil, false
		}
		_, size := runner.flag(call[index:])
		if size == 0 {
			return nil, false
		}
		arguments = append(arguments, call[index:index+size]...)
		index += size
	}
	return nil, false
}

// split separates the arguments that decide which tests run from the others.
func (runner testRunner) split(arguments []string) (rest, neutral []string) {
	for index := 0; index < len(arguments); {
		if arguments[index] == "--" {
			passed := arguments[index+1:]
			if len(passed) > 0 && !slices.ContainsFunc(passed, func(one string) bool { return !slices.Contains(runner.passed, one) }) {
				return rest, append(neutral, passed...)
			}
			return append(rest, arguments[index:]...), neutral
		}
		if flag, size := runner.flag(arguments[index:]); size > 0 {
			neutral = append(neutral, flag)
			index += size
			continue
		}
		rest = append(rest, arguments[index])
		index++
	}
	return rest, neutral
}

// flag reads the flag that arguments start with and says how many of them it takes. It
// takes none if it is not one that leaves the choice of the tests alone.
func (runner testRunner) flag(arguments []string) (text string, size int) {
	argument := arguments[0]
	if runner.words[0] == "go" && strings.HasPrefix(argument, "--") {
		argument = argument[1:]
	}
	isNumber := func(text string) bool { return text != "" && strings.Trim(text, "0123456789") == "" }
	name, value, joined := strings.Cut(argument, "=")
	size = 1
	switch takesValue := slices.Contains(runner.valued, argument) && len(arguments) > 1; {
	case takesValue && isNumber(arguments[1]):
		value, size = arguments[1], 2
	case slices.Contains(runner.bare, argument):
		return argument, 1
	case takesValue:
		value, size = arguments[1], 2
	case !joined && len(argument) > 2 && isNumber(argument[2:]):
		name, value = argument[:2], argument[2:]
	}
	// A run count of zero runs nothing.
	if value == "" || !slices.Contains(runner.valued, name) || name == "-count" && strings.Trim(value, "0") == "" {
		return "", 0
	}
	return name + "=" + value, size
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
