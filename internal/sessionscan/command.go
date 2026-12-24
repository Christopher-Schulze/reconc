package sessionscan

import (
	"path"
	"slices"
	"strings"
	"sync"

	"reconc.dev/reconc/internal/shellcommand"
)

const maxShellDepth = 4

// commandEffect is what the text of a shell command says about it.
type commandEffect struct {
	// test is true when the command runs tests. proves is true when its exit
	// status is the one of the tests.
	test, proves bool
	// chained means that a failure can also come from another command.
	chained bool
	// writesBeforeTest and writesAfterTest say where something may change files.
	writesBeforeTest, writesAfterTest bool
	// writes lists literal targets.
	writes    []string
	mayChange bool
	mayTest   bool
}

// inert commands neither change source files nor run tests.
var inert = wordSet(`ls cat bat head tail less more wc stat file du df tree find fd rg grep egrep fgrep ag ack awk sort uniq cut tr
	diff cmp comm jq yq echo printf pwd date sleep true false test [ which whereis type command env printenv uname whoami id hostname
	ps top pgrep pkill kill lsof uptime free vm_stat sysctl sw_vers md5 md5sum shasum sha256sum basename dirname realpath readlink
	mkdir touch chmod chown open pbcopy pbpaste export set unset cd pushd popd exit return trap wait ulimit read source . :
	scp ping dig nslookup gh glab git-lfs xxd hexdump od strings nm otool objdump ldd size column nl tac rev seq xargs tee
	break continue shift local declare readonly eval let printf mktemp tput pdftotext pdftoppm pdfinfo qpdf sqlite3 plutil defaults say mdfind
	brew apt apt-get launchctl systemctl osascript screencapture ffmpeg ffprobe magick convert identify sips silphscope graphify`)

// inertSubcommands name the harmless uses of tools that can also write.
var inertSubcommands = map[string]func() map[string]bool{
	"git": wordSet(`status log diff show branch add commit push fetch remote rev-parse rev-list ls-files ls-tree blame tag describe config
		cat-file check-ignore shortlog reflog grep for-each-ref symbolic-ref hash-object init merge-base name-rev count-objects archive bundle`),
	"go":      wordSet(`build vet list version env tool doc install clean mod work telemetry`),
	"cargo":   wordSet(`build check clippy doc tree metadata version clean search bench`),
	"docker":  wordSet(`ps logs images inspect build pull push version info`),
	"kubectl": wordSet(`get describe logs`),
	"npm":     wordSet(`ls list view outdated audit config --version -v pack whoami`),
	"pnpm":    wordSet(`ls list why outdated audit --version -v`),
	"yarn":    wordSet(`list why info --version -v`),
	"bun":     wordSet(`pm --version -v`),
	"rustup":  wordSet(`show target component toolchain`),
}

// writers change files, but never run the project's tests.
var writers = wordSet(`cp mv rm ln install rsync unzip tar gunzip patch gofmt goimports prettier eslint biome black ruff isort rustfmt
	sed perl swiftformat clang-format dos2unix python python3 node deno ruby php curl wget git go cargo npm pnpm yarn bun npx bunx pip pip3 uv poetry
	tsc next vite webpack rollup esbuild hugo terraform docker kubectl rustup mypy pyright staticcheck golangci-lint shellcheck`)

// wordSet builds a set on first use, because only a scan needs it.
func wordSet(text string) func() map[string]bool {
	return sync.OnceValue(func() map[string]bool {
		set := map[string]bool{}
		for word := range strings.FieldsSeq(text) {
			set[word] = true
		}
		return set
	})
}

var (
	// writingCode finds inline code that can write files or start programs.
	writingCode = lazyPattern(`(?i)write|open\([^)]*['"][rwax+b]*[wax+][rwax+b]*['"]|rename|unlink|remove|rmtree|shutil|subprocess|os\.system|popen|spawn|exec`)
	// dynamicWrite finds a write to a source file whose directory is a variable.
	dynamicWrite = lazyPattern(`(>|\b(tee|cp|mv|ln|install)\b[^|;&\n]*)\s*["']?[^\s;|&]*\$[^\s;|&]*\.(` + strings.ReplaceAll(strings.Join(strings.Fields(sourceExtensionList), "|"), ".", "") + `)\b`)
	testScript   = lazyPattern(`^(test|tests|unit|e2e|spec)([:._-].*)?$`)
	// testLike finds a script that may run tests although no runner is named.
	checkTarget = lazyPattern(`(?i)(^|[^a-z])(checks?|tests?|lint|vet|typecheck|verify)$`)
	testLike    = lazyPattern(`(?i)(^|[^a-z])(tests?|specs?|check|checks|verify|validate|ci|gate|e2e|smoke|suite)([^a-z]|$)`)
)

func analyzeCommand(command string) commandEffect {
	effect := commandEffect{}
	targets := shellcommand.LiteralWriteTargets(command, maxShellDepth)
	for _, target := range targets.Paths {
		// After a `cd` a relative target names an unknown directory.
		if !targets.ChangesDirectory || path.IsAbs(target) {
			effect.writes = append(effect.writes, target)
		} else {
			effect.mayChange = true
		}
	}
	if !targets.Complete {
		effect.mayChange = dynamicWrite().MatchString(command)
	}
	for _, call := range shellcommand.SuccessfulCalls(command) {
		if runsTests(call.Words) {
			effect.test, effect.proves = true, true
		}
	}
	invocations, complete := shellcommand.Invocations(command, maxShellDepth)
	effect.chained = len(invocations) > 1
	if !complete {
		effect.mayChange, effect.mayTest = true, effect.mayTest || testLike().MatchString(command)
	}
	for _, invocation := range invocations {
		words := unwrap(invocation.Words)
		if len(words) == 0 {
			continue
		}
		if runsTests(words) {
			effect.test, effect.writesBeforeTest = true, effect.writesBeforeTest || effect.mayChange
			effect.writesAfterTest = false
			continue
		}
		change, test := scriptEffect(words, command)
		effect.mayChange = effect.mayChange || change
		effect.writesAfterTest = effect.writesAfterTest || change && effect.test
		effect.mayTest = effect.mayTest || test
	}
	return effect
}

// scriptEffect judges a call that is no known test runner.
func scriptEffect(words []string, command string) (mayChange, mayTest bool) {
	name := path.Base(words[0])
	if name == "go" && len(words) > 1 && words[1] == "test" {
		// A compiled test program can be started later, also elsewhere.
		return false, slices.Contains(words, "-c")
	}
	if name == "ssh" {
		return false, testLike().MatchString(command)
	}
	if inert()[name] {
		return false, false
	}
	argument := ""
	for index := 1; index < len(words) && argument == ""; index++ {
		switch word := words[index]; {
		case word == "-" || word == "-c" || word == "-e" || word == "-p" || !strings.HasPrefix(word, "-"):
			argument = word
		case name == "git" && word == "-C":
			index++
		}
	}
	if subcommands, known := inertSubcommands[name]; known && subcommands()[argument] {
		return false, false
	}
	switch name {
	case "rm", "cp", "mv", "ln", "install", "truncate":
		// Their literal targets are judged as paths.
		return false, false
	case "curl", "wget":
		return name == "wget" || strings.Contains(command, " -o") || strings.Contains(command, " -O") || strings.Contains(command, "--output"), false
	case "sed", "perl":
		inPlace := slices.ContainsFunc(words[1:], func(word string) bool { return strings.HasPrefix(word, "-") && strings.Contains(word, "i") })
		return inPlace, false
	case "gofmt", "goimports", "prettier", "black", "rustfmt", "ruff", "eslint", "biome":
		writes := slices.ContainsFunc(words[1:], func(word string) bool {
			return slices.Contains([]string{"-w", "--write", "--fix", "format"}, word)
		})
		return writes || name == "black" || name == "rustfmt", false
	case "python", "python3", "node", "ruby", "php", "deno":
		// The text of inline code is in the log; a script can be anything.
		inline := argument == "" || argument == "-" || argument == "-c" || argument == "-e" || argument == "-p"
		if inline {
			return writingCode().MatchString(command), false
		}
		return true, testLike().MatchString(strings.Join(words, " ")) || strings.Contains(strings.ToLower(argument), "mutat")
	case "npm", "pnpm", "yarn", "bun", "npx", "bunx", "make", "just", "task":
		return !checkTarget().MatchString(argument), testLike().MatchString(strings.Join(words, " ")) || name == "make" && len(words) == 1
	}
	if writers()[name] {
		return true, false
	}
	return true, true
}

// unwrap removes programs that only start another one.
func unwrap(words []string) []string {
	for len(words) > 0 {
		switch name := path.Base(words[0]); {
		case name == "rtk" || name == "proxy" || name == "time" || name == "nice" || name == "caffeinate" || name == "npx" || name == "bunx" || name == "command":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:]
			}
		case name == "env":
			words = words[1:]
			for len(words) > 0 && (strings.Contains(words[0], "=") || strings.HasPrefix(words[0], "-")) {
				words = words[1:]
			}
		case name == "timeout" || name == "gtimeout":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0], "-") {
				words = words[1:]
			}
			if len(words) > 0 {
				words = words[1:]
			}
		case name == "reconc" && len(words) > 1 && words[1] == "exec":
			separator := slices.Index(words, "--")
			if separator < 0 {
				return nil
			}
			words = words[separator+1:]
			if len(words) == 1 {
				words = strings.Fields(words[0])
			}
		case name == "uv" || name == "poetry" || name == "pdm" || name == "hatch" || name == "pipenv" || name == "bundle" || name == "pnpm" && len(words) > 1 && (words[1] == "exec" || words[1] == "dlx"):
			if len(words) < 3 || words[1] != "run" && words[1] != "exec" && words[1] != "dlx" {
				return words
			}
			words = words[2:]
		default:
			return words
		}
	}
	return words
}

// runsTests recognizes the common runners with any selection: for this
// question one passing test after the last change is enough.
func runsTests(words []string) bool {
	words = unwrap(words)
	if len(words) == 0 {
		return false
	}
	name := strings.TrimSuffix(path.Base(words[0]), ".cmd")
	arguments := words[1:]
	for _, argument := range arguments {
		// An overlay tests other content than the working tree.
		switch argument {
		case "-overlay", "--help", "-h", "--collect-only", "--co", "-list", "--list", "--no-run", "--version", "-c":
			return false
		}
		// `go test -run '^$'` runs no test.
		if strings.HasPrefix(argument, "-overlay=") || strings.TrimPrefix(argument, "-run=") == "^$" || argument == "-run=NONE" {
			return false
		}
	}
	first := ""
	operands := slices.DeleteFunc(slices.Clone(arguments), func(argument string) bool { return strings.HasPrefix(argument, "-") })
	if len(operands) > 0 {
		first = operands[0]
	}
	has := func(names ...string) bool {
		return slices.ContainsFunc(operands, func(operand string) bool { return slices.Contains(names, operand) })
	}
	switch name {
	case "pytest", "py.test", "jest", "vitest", "mocha", "ava", "tap", "phpunit", "pest", "rspec", "ctest", "bats", "nosetests", "tox", "nox", "nextest", "busted", "gotestsum", "ginkgo":
		return true
	case "go", "swift", "mix", "dotnet", "deno", "flutter", "dart", "gleam", "elm-test", "forge", "xcodebuild", "playwright", "zig", "sbt", "stack", "cabal", "bazel", "rake", "rails", "composer", "lein", "artisan":
		return has("test")
	case "cypress":
		return first == "run"
	case "cargo":
		return first == "test" || first == "t" || first == "nextest" && has("run")
	case "node", "tsx":
		return slices.Contains(arguments, "--test")
	case "python", "python3":
		module := slices.Index(arguments, "-m")
		return module >= 0 && module+1 < len(arguments) && slices.Contains([]string{"pytest", "unittest", "nose", "tox"}, arguments[module+1])
	case "php":
		return first == "artisan" && has("test")
	case "npm", "pnpm", "yarn", "bun":
		if slices.Contains([]string{"install", "i", "add", "remove", "uninstall", "update", "create", "init"}, first) {
			return false
		}
		return slices.ContainsFunc(operands, func(operand string) bool { return testScript().MatchString(operand) || operand == "t" && name == "npm" })
	case "make", "gmake", "just", "task":
		return slices.ContainsFunc(operands, testScript().MatchString)
	case "gradle", "gradlew", "mvn", "mvnw":
		return slices.ContainsFunc(operands, func(operand string) bool {
			target := operand[strings.LastIndex(operand, ":")+1:]
			return target == "test" || target == "check" || target == "verify" || strings.HasSuffix(target, "Test")
		})
	}
	return false
}
