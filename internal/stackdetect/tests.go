package stackdetect

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"reconc.dev/reconc/internal/boundedio"
	"reconc.dev/reconc/internal/shellcommand"
	"reconc.dev/reconc/internal/yamlbound"
)

// maxTestModules bounds the rules a repository without a root module gets.
const maxTestModules = 4

// TestCommand is how one stack of a repository runs its tests. Commands are
// equal spellings; the first one is the canonical command.
type TestCommand struct {
	Stack     string   `json:"stack"`
	Root      string   `json:"root"`
	Commands  []string `json:"commands"`
	WhenPaths []string `json:"when_paths"`
	Evidence  string   `json:"evidence"`
	// Cover is "dependents" when the packages of a workspace are tested one by
	// one and no root command speaks for all of them.
	Cover string `json:"cover,omitempty"`
}

// TestPlan holds the detected test commands and, for a stack without one, the
// reason.
type TestPlan struct {
	Commands []TestCommand
	Notes    []string
	// Example is a likely command for a repository without a detected one.
	Example string
}

// Test globs name what can change a test result: sources, tests and dependency
// manifests, never documentation.
var testGlobs = map[string][]string{
	"go":         {"**/*.go", "**/go.mod", "**/go.sum", "**/testdata/**", "**/*.{c,cc,cpp,cxx,h,hh,hpp,s,S}"},
	"rust":       {"**/*.rs", "**/Cargo.toml", "**/Cargo.lock"},
	"javascript": {"**/*.{js,jsx,ts,tsx,mjs,cjs,mts,cts,vue,svelte}", "**/package.json", "**/{package-lock.json,npm-shrinkwrap.json,pnpm-lock.yaml,yarn.lock,bun.lock,bun.lockb}", "**/__snapshots__/**"},
	"python":     {"**/*.py", "**/pyproject.toml", "**/{setup.cfg,tox.ini,pytest.ini}", "**/requirements*.txt", "**/{uv.lock,poetry.lock,pdm.lock,Pipfile,Pipfile.lock}"},
	"java":       {"**/*.{java,kt,kts,groovy,gradle,scala,sbt}", "**/pom.xml", "**/{gradle.properties,libs.versions.toml}", "**/src/*/resources/**"},
	"csharp":     {"**/*.{cs,fs,vb,razor,cshtml,csproj,fsproj,vbproj,sln,slnx,props,targets}", "**/packages.lock.json"},
	"ruby":       {"**/*.{rb,erb,rake,gemspec}", "**/{Gemfile,Gemfile.lock,Rakefile}"},
	"swift":      {"**/*.swift", "**/Package.resolved"},
	"dart":       {"**/*.dart", "**/{pubspec.yaml,pubspec.lock}"},
	"deno":       {"**/*.{js,jsx,ts,tsx,mjs,mts}", "**/{deno.json,deno.jsonc,deno.lock}"},
	"elixir":     {"**/*.{ex,exs,eex,heex}", "**/mix.lock"},
	"php":        {"**/*.php", "**/composer.json", "**/composer.lock", "**/{phpunit.xml,phpunit.xml.dist}"},
	"zig":        {"**/*.zig", "**/*.zig.zon"},
	"make":       {"**/*.{c,cc,cpp,cxx,h,hh,hpp,hxx,m,mm,swift,rb,lua,pl,pm,sh,bash,zsh,ps1,sql,go,rs,py,js,ts,java,kt,php,cs,ex,exs,zig}", "**/{Makefile,GNUmakefile,makefile,CMakeLists.txt,CMakePresets.json,meson.build,justfile,Taskfile.yml,Taskfile.yaml}"},
}

// DetectTests derives the test command of every stack from the detection
// result and the manifests it names. It never runs a project command.
func DetectTests(root string, detection Result) TestPlan {
	probe := testProbe{root: root, detection: detection}
	plan := TestPlan{}
	for _, stack := range []string{"go", "rust", "javascript", "python"} {
		if command, found := probe.workspaceCommand(stack); found {
			plan.Commands = append(plan.Commands, command)
			continue
		}
		probe.addModules(&plan, stack)
	}
	if command := probe.buildCommand("."); command.Stack != "" {
		plan.Commands = append(plan.Commands, command)
	}
	nested := probe.nestedBuilds(plan.Commands)
	for _, command := range nested[:min(len(nested), maxTestModules)] {
		advice := ""
		if len(plan.Commands) > 0 {
			advice = " needs a rule of its own in .reconc.yml"
		}
		plan.Notes = append(plan.Notes, fmt.Sprintf("%s (`%s`%s)", command.Evidence, command.Commands[0], advice))
	}
	if len(nested) > maxTestModules {
		plan.Notes = append(plan.Notes, fmt.Sprintf("%d more projects", len(nested)-maxTestModules))
	}
	runner, evidence, recipe := probe.taskRunner()
	if runner != "" && len(plan.Commands) == 0 {
		plan.Commands = append(plan.Commands, TestCommand{
			Stack: "make", Root: ".", Commands: []string{runner}, WhenPaths: slices.Clone(testGlobs["make"]), Evidence: evidence,
		})
	}
	for index := range plan.Commands {
		// `make test` that only calls the detected command proves the same.
		command := &plan.Commands[index]
		if command.Root == "." && slices.ContainsFunc(recipe, func(line string) bool {
			return line == command.Commands[0] || shellcommand.RunsSameTests(line, command.Commands[0])
		}) {
			command.Commands = append(command.Commands, runner)
		}
	}
	if len(plan.Commands) == 0 {
		plan.Example = probe.example()
		if plan.Example == "" && len(nested) > 0 {
			plan.Example = nested[0].Commands[0]
		}
		if len(plan.Notes) == 0 {
			plan.Notes = append(plan.Notes, "no test command detected")
		} else if len(nested) > 0 {
			plan.Notes[0] = "no test command at the root, only in " + plan.Notes[0]
		}
	}
	return plan
}

// example names a likely command whose evidence is too weak for a rule.
func (probe testProbe) example() string {
	manager := "npm"
	if managers := probe.nodeManagers("."); len(managers) > 0 {
		manager = managers[0]
	}
	var manifest struct {
		Scripts map[string]string `json:"scripts"`
	}
	hasManifest := json.Unmarshal(probe.read(".", "package.json"), &manifest) == nil
	script := manifest.Scripts["test"]
	switch {
	case script != "" && !strings.Contains(script, "no test specified"):
		return manager + " test"
	case testVariant(manifest.Scripts) != "":
		return manager + " run " + testVariant(manifest.Scripts)
	case hasManifest && probe.exists(".", "nx.json"):
		return "npx nx run-many -t test"
	case hasManifest && manager == "bun":
		return "bun test"
	case probe.exists(".", "CMakeLists.txt"):
		return "ctest --test-dir build"
	case probe.exists(".", "meson.build"):
		return "meson test -C build"
	}
	if _, target, _ := probe.makeTarget(); target != "" {
		return "make " + target
	}
	switch pytest, unittest := probe.pythonTests("."); {
	case pytest:
		return "pytest"
	case unittest:
		return "python -m unittest"
	}
	return ""
}

// testVariant returns the first script such as test:unit.
func testVariant(scripts map[string]string) string {
	for _, name := range slices.Sorted(maps.Keys(scripts)) {
		if strings.HasPrefix(name, "test:") && !strings.Contains(name, "watch") {
			return name
		}
	}
	return ""
}

// namedTestGlobs cover the sources and manifests of every language, because
// nothing tells what a command that the user named depends on.
var namedTestGlobs = []string{
	"**/*.{go,c,cc,cpp,cxx,h,hh,hpp,hxx,m,mm,s,S,asm,rs,zig,d,nim,cr,v,sv,vhd,vhdl,ada,adb,ads,pas,f,f90,f95,cu,metal,wgsl,glsl,sol}",
	"**/*.{js,jsx,ts,tsx,mjs,cjs,mts,cts,vue,svelte,astro,coffee,elm,graphql,gql,proto}",
	"**/*.{java,kt,kts,groovy,gradle,scala,sbt,clj,cljs,cljc,edn,cs,fs,vb,razor,cshtml,csproj,fsproj,vbproj,sln,slnx,props,targets}",
	"**/*.{py,pyx,rb,erb,rake,gemspec,php,pl,pm,lua,tcl,r,R,jl,sh,bash,zsh,fish,ps1,sql,tf,nix}",
	"**/*.{swift,dart,ex,exs,eex,heex,erl,hrl,hs,lhs,cabal,ml,mli,lisp,el,scm,rkt}",
	"**/*.zig.zon",
	"**/{go.mod,go.sum,go.work,go.work.sum,Cargo.toml,Cargo.lock,package.json,package-lock.json,npm-shrinkwrap.json,pnpm-lock.yaml,pnpm-workspace.yaml,yarn.lock,bun.lock,bun.lockb,deno.json,deno.jsonc,deno.lock}",
	"**/{pyproject.toml,setup.cfg,tox.ini,pytest.ini,uv.lock,poetry.lock,pdm.lock,Pipfile,Pipfile.lock,Gemfile,Gemfile.lock,Rakefile,composer.json,composer.lock,phpunit.xml,phpunit.xml.dist}",
	"**/requirements*.txt",
	"**/{pom.xml,gradle.properties,libs.versions.toml,packages.lock.json,Package.resolved,pubspec.yaml,pubspec.lock,mix.lock,stack.yaml}",
	"**/{Makefile,GNUmakefile,makefile,CMakeLists.txt,CMakePresets.json,meson.build,justfile,Taskfile.yml,Taskfile.yaml}",
	"**/testdata/**", "**/__snapshots__/**", "**/src/*/resources/**",
}

// ExplicitTests scopes a command the user named to all sources.
func ExplicitTests(command string) TestCommand {
	return TestCommand{Stack: "custom", Root: ".", Commands: []string{command}, WhenPaths: slices.Clone(namedTestGlobs), Evidence: "--tests"}
}

// A target named test, also as one of several targets of a rule, and its recipe.
var makeTestTarget = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?m)^(?:[\w.-]+[ \t]+)*(test|check)(?:[ \t]+[\w.-]+)*[ \t]*::?(?:[^=:\n][^\n]*)?((?:\n[ \t]+[^\n]*)*)$`)
})

// These let a target succeed although one of its lines failed.
var makeIgnoresFailure = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?m)^[ \t]*(?:\.IGNORE|\.ONESHELL|\.SHELLFLAGS|(?:export[ \t]+|override[ \t]+)*(?:SHELL|MAKEFLAGS))\b`)
})

var justTestRecipe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?m)^@?test(?:[ \t][^:=\n]*)?:([^=]|$)`) })

// taskRunner returns the test target of a generic task runner, the file that
// has it and, for Make, the commands of its recipe that can fail it.
func (probe testProbe) taskRunner() (command, evidence string, recipe []string) {
	if name, target, lines := probe.makeTarget(); target == "test" {
		return "make test", name, lines
	}
	for _, name := range []string{"justfile", "Justfile", ".justfile"} {
		if justTestRecipe().Match(probe.read(".", name)) {
			return "just test", name, nil
		}
	}
	for _, name := range []string{"Taskfile.yml", "Taskfile.yaml"} {
		_, document, err := yamlbound.DecodeMapping(probe.read(".", name), name)
		if tasks, _ := document["tasks"].(map[string]interface{}); err == nil && tasks["test"] != nil {
			return "task test", name, nil
		}
	}
	return "", "", nil
}

// makeTarget returns the target of the Makefile that runs tests. The lines of
// its recipe count as commands only when each of them can fail the target.
func (probe testProbe) makeTarget() (name, target string, recipe []string) {
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		if !slices.Contains(probe.files(".", name, ""), name) {
			continue
		}
		body := probe.read(".", name)
		matches := makeTestTarget().FindAllSubmatch(body, -1)
		for _, target := range []string{"test", "check"} {
			recipes := [][]byte{}
			for _, match := range matches {
				if string(match[1]) == target {
					recipes = append(recipes, match[2])
				}
			}
			if len(recipes) == 0 {
				continue
			}
			if len(recipes) > 1 || makeIgnoresFailure().Match(body) || bytes.Contains(recipes[0], []byte("\\\n")) {
				return name, target, nil
			}
			for line := range strings.Lines(string(recipes[0])) {
				recipe = append(recipe, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "@")))
			}
			return name, target, recipe
		}
	}
	return "", "", nil
}

type testProbe struct {
	root      string
	detection Result
}

// workspaceCommand returns the command that tests every package of a root
// workspace, unless the plain root command does so already. An unreadable
// workspace is left to the module detection, which names the problem.
func (probe testProbe) workspaceCommand(stack string) (TestCommand, bool) {
	program := map[string]string{"go": "go", "rust": "cargo", "javascript": "npm"}[stack]
	if program == "" {
		return TestCommand{}, false
	}
	workspace, err := LoadWorkspace(probe.root, ".", program)
	if err != nil || len(workspace.Packages) < 2 {
		return TestCommand{}, false
	}
	command := TestCommand{Stack: stack, Root: ".", WhenPaths: slices.Clone(testGlobs[stack]), Cover: "dependents"}
	switch stack {
	case "go":
		command.Evidence = "go.work"
		command.WhenPaths = append(command.WhenPaths, "**/go.work", "**/go.work.sum")
		command.Commands = []string{"go test work"}
	case "rust":
		if slices.Contains(workspace.virtual, "rust") && !workspace.defaults {
			return TestCommand{}, false
		}
		command.Evidence = "Cargo.toml"
		command.Commands = []string{"cargo test --workspace"}
		if probe.exists(".", ".config/nextest.toml") {
			command.Commands = append(command.Commands, "cargo nextest run --workspace")
		}
	case "javascript":
		root := slices.IndexFunc(workspace.Packages, func(one WorkspacePackage) bool { return one.Root == "." })
		untested := slices.ContainsFunc(workspace.Packages, func(one WorkspacePackage) bool { return one.Root != "." && one.Untested })
		tested := slices.ContainsFunc(workspace.Packages, func(one WorkspacePackage) bool { return one.Root != "." && !one.Untested })
		if root < 0 || !workspace.Packages[root].Untested || !tested || len(workspace.managers) != 1 {
			return TestCommand{}, false
		}
		command.Evidence = "package.json"
		switch workspace.managers[0] {
		case "npm":
			command.Commands = []string{"npm test --workspaces --if-present"}
		case "pnpm":
			command.Evidence = "pnpm-workspace.yaml"
			command.WhenPaths = append(command.WhenPaths, "**/pnpm-workspace.yaml")
			command.Commands = []string{"pnpm -r test"}
		case "bun":
			command.Commands = []string{"bun run --filter '*' test"}
		case "yarn":
			switch {
			case probe.exists(".", ".yarnrc.yml"):
				command.Commands = []string{"yarn workspaces foreach -A run test"}
			case untested:
				// Yarn 1 fails when one package lacks the script.
				return TestCommand{}, false
			default:
				command.Commands = []string{"yarn workspaces run test"}
			}
		}
	}
	return command, true
}

// addModules prefers a root module, which speaks for the whole repository. Its
// tests do not reach a Go module in a subdirectory, so those get rules of their
// own; other nested packages are named, because only the root script knows them.
func (probe testProbe) addModules(plan *TestPlan, stack string) {
	found := []TestCommand{}
	reasons := []string{}
	var root *TestCommand
	modules := probe.detection.Modules
	if stack == "python" && probe.exists(".", "Pipfile") &&
		!slices.ContainsFunc(modules, func(module Module) bool { return module.Stack == stack && module.Root == "." }) {
		modules = append(slices.Clone(modules), Module{Root: ".", Manifest: "Pipfile", Stack: stack})
	}
	for _, module := range modules {
		if module.Stack != stack || testData(module.Root) {
			continue
		}
		commands, reason := probe.moduleCommands(module)
		if len(commands) == 0 {
			if reason != "" && !slices.Contains(reasons, reason) {
				reasons = append(reasons, reason)
			}
			continue
		}
		command := TestCommand{Stack: stack, Root: module.Root, Commands: commands, WhenPaths: slices.Clone(testGlobs[stack]), Evidence: module.Manifest}
		if module.Root == "." {
			root = &command
			continue
		}
		for index, text := range command.Commands {
			command.Commands[index] = "cd " + shellDirectory(module.Root) + " && " + text
		}
		for index, glob := range command.WhenPaths {
			command.WhenPaths[index] = escapeGlob(module.Root) + "/" + glob
		}
		found = append(found, command)
	}
	if root != nil {
		plan.Commands = append(plan.Commands, *root)
		if stack == "javascript" && probe.scriptRunsPackages() {
			return
		}
		if len(found) > 0 && (stack != "go" || len(found) >= maxTestModules) {
			names := make([]string, len(found))
			for index, command := range found {
				names[index] = command.Root
			}
			plan.Notes = append(plan.Notes, fmt.Sprintf("`%s` may not run the tests in %s", root.Commands[0], strings.Join(names[:min(len(names), maxTestModules)], ", ")))
		} else {
			plan.Commands = append(plan.Commands, found...)
		}
		return
	}
	switch {
	case len(found) > maxTestModules:
		plan.Notes = append(plan.Notes, fmt.Sprintf("%d %s modules have tests of their own", len(found), stack))
	case len(found) > 0:
		plan.Commands = append(plan.Commands, found...)
	default:
		plan.Notes = append(plan.Notes, reasons...)
	}
}

// testData reports a module that only serves as input of tests or as an example.
func testData(root string) bool {
	return slices.ContainsFunc(strings.Split(root, "/"), func(directory string) bool {
		return slices.Contains([]string{"testdata", "fixtures", "__fixtures__", "examples", "example", "vendor", "third_party"}, directory) || strings.HasPrefix(directory, "_")
	})
}

func (probe testProbe) moduleCommands(module Module) ([]string, string) {
	switch module.Stack {
	case "go":
		return []string{"go test ./..."}, ""
	case "rust":
		if module.WorkspaceRoot != "" && module.WorkspaceRoot != module.Root {
			return nil, ""
		}
		commands := []string{"cargo test"}
		if probe.exists(module.Root, ".config/nextest.toml") {
			commands = append(commands, "cargo nextest run")
		}
		return commands, ""
	case "javascript":
		return probe.packageCommands(module)
	case "python":
		return probe.pythonCommands(module)
	}
	return nil, ""
}

func (probe testProbe) pythonCommands(module Module) ([]string, string) {
	var commands []string
	switch pytest, unittest := probe.pythonTests(module.Root); {
	case probe.usesPytest(module.Root) || pytest:
		commands = []string{"pytest", "python -m pytest", "python3 -m pytest"}
	case strings.Contains(string(probe.read(module.Root, "manage.py")), "django"):
		commands = []string{"python manage.py test", "python3 manage.py test"}
	case unittest:
		commands = []string{"python -m unittest", "python3 -m unittest"}
	default:
		return nil, module.Manifest + " does not configure pytest"
	}
	for _, manager := range []struct{ lock, prefix string }{
		{"uv.lock", "uv run "}, {"poetry.lock", "poetry run "}, {"pdm.lock", "pdm run "}, {"Pipfile.lock", "pipenv run "},
	} {
		if probe.exists(module.Root, manager.lock) {
			return append([]string{manager.prefix + commands[0]}, commands...), ""
		}
	}
	return commands, ""
}

// maxTestFilesRead bounds how many test files decide the runner of a Python
// project that configures none.
const maxTestFilesRead = 32

var pytestStyle = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?m)^(?:import pytest\b|from pytest import\b|(?:async )?def test_)`)
})

// pythonTests reports what the test files themselves need. unittest finds tests
// below the root only in packages.
func (probe testProbe) pythonTests(root string) (pytest, unittest bool) {
	read := 0
	for _, directory := range []string{".", "tests", "test"} {
		base := path.Join(root, directory)
		files := probe.files(base, "test_", ".py")
		for _, name := range files[:min(len(files), maxTestFilesRead-read)] {
			read++
			body := probe.read(base, name)
			if pytestStyle().Match(body) {
				return true, false
			}
			unittest = unittest || strings.Contains(string(body), "unittest") && (directory == "." || probe.exists(base, "__init__.py"))
		}
	}
	return false, unittest
}

func (probe testProbe) packageCommands(module Module) ([]string, string) {
	var manifest struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(probe.read(module.Root, "package.json"), &manifest); err != nil {
		return nil, module.Manifest + " is not readable JSON"
	}
	script := strings.TrimSpace(manifest.Scripts["test"])
	if script == "" || strings.Contains(script, "no test specified") {
		return nil, module.Manifest + " has no test script"
	}
	managers := probe.nodeManagers(module.Root)
	if len(managers) == 0 && module.Root != "." {
		managers = probe.nodeManagers(".")
	}
	switch len(managers) {
	case 0:
		return nil, module.Manifest + " names no package manager and has no lockfile"
	case 1:
	default:
		return nil, module.Manifest + " has several package managers: " + strings.Join(managers, ", ")
	}
	manager := managers[0]
	commands := []string{"bun run test"}
	if manager != "bun" {
		commands = []string{manager + " test", manager + " run test"}
	}
	// `bun test` is Bun's own runner, so it equals the script only if the
	// script calls it.
	if manager == "bun" && strings.HasPrefix(script, "bun test") {
		return append(commands, "bun test"), ""
	}
	if manifest.Scripts["pretest"] != "" || manifest.Scripts["posttest"] != "" {
		return commands, ""
	}
	return append(commands, directRunner(manager, script)...), ""
}

// directRunner spells the runner a test script consists of without the script,
// because agents often call it like that.
func directRunner(manager, script string) []string {
	calls := shellcommand.SuccessfulCalls(script)
	if len(calls) != 1 || strings.Join(calls[0].Words, " ") != script {
		return nil
	}
	switch calls[0].Words[0] {
	case "node":
		return []string{script}
	case "vitest":
		if script == "vitest" {
			// Without a terminal it runs once, exactly like `vitest run`.
			script = "vitest run"
		}
	case "jest", "mocha", "ava":
	default:
		return nil
	}
	commands := []string{"npx " + script}
	if prefix := map[string]string{"pnpm": "pnpm exec ", "yarn": "yarn ", "bun": "bunx "}[manager]; prefix != "" {
		commands = append(commands, prefix+script)
	}
	return commands
}

// scriptRunsPackages reports whether the root test script starts a runner that
// tests every package.
func (probe testProbe) scriptRunsPackages() bool {
	var manifest struct {
		Scripts map[string]string `json:"scripts"`
	}
	_ = json.Unmarshal(probe.read(".", "package.json"), &manifest)
	words := strings.Fields(manifest.Scripts["test"])
	return slices.ContainsFunc(words, func(word string) bool {
		// Mocha has an option -r of its own.
		return slices.Contains([]string{"turbo", "nx", "lerna", "--workspaces", "workspaces"}, word) ||
			slices.Contains([]string{"-r", "--recursive"}, word) && slices.Contains(words, "pnpm")
	})
}

func (probe testProbe) nodeManagers(directory string) []string {
	managers := []string{}
	for _, manager := range []string{"bun", "npm", "pnpm", "yarn"} {
		// The evidence is bounded, and many nested packages can use it up.
		if probe.detection.managersIn[directory][manager] {
			managers = append(managers, manager)
			continue
		}
		for _, evidence := range probe.detection.PackageManagers[manager] {
			if path.Dir(evidence) == directory {
				managers = append(managers, manager)
				break
			}
		}
	}
	return managers
}

func (probe testProbe) usesPytest(directory string) bool {
	return probe.exists(directory, "pytest.ini") || probe.exists(directory, "conftest.py") || probe.exists(directory, "tests/conftest.py") ||
		strings.Contains(string(probe.read(directory, "pyproject.toml")), "pytest") ||
		strings.Contains(string(probe.read(directory, "setup.cfg")), "[tool:pytest]") ||
		slices.ContainsFunc([]string{
			"tox.ini", "noxfile.py", "setup.py", "Pipfile", "requirements.txt", "requirements-dev.txt", "requirements_dev.txt", "dev-requirements.txt",
			"requirements-test.txt", "requirements_test.txt", "test-requirements.txt", "requirements/dev.txt", "requirements/test.txt", "requirements/tests.txt",
		}, func(name string) bool { return strings.Contains(string(probe.read(directory, name)), "pytest") })
}

// buildCommand covers the stacks whose build tool names one test command in the
// directory of its manifest.
func (probe testProbe) buildCommand(root string) TestCommand {
	command := func(stack, evidence string, commands ...string) TestCommand {
		return TestCommand{Stack: stack, Root: root, Commands: commands, WhenPaths: slices.Clone(testGlobs[stack]), Evidence: path.Join(root, evidence)}
	}
	contains := func(name, text string) bool { return strings.Contains(string(probe.read(root, name)), text) }
	hasDirectory := func(name string) bool { return probe.directory(path.Join(root, name)) }
	// The later commands of a build tool include the tests.
	switch {
	case probe.exists(root, "gradlew"):
		return command("java", "gradlew", "./gradlew test", "./gradlew check", "./gradlew build")
	case probe.exists(root, "mvnw"):
		return command("java", "mvnw", "./mvnw test", "./mvnw verify")
	case probe.exists(root, "pom.xml"):
		return command("java", "pom.xml", "mvn test", "mvn verify")
	case probe.exists(root, "build.gradle"):
		return command("java", "build.gradle", "gradle test", "gradle check", "gradle build")
	case probe.exists(root, "build.gradle.kts"):
		return command("java", "build.gradle.kts", "gradle test", "gradle check", "gradle build")
	case probe.exists(root, "build.sbt"):
		return command("java", "build.sbt", "sbt test")
	case probe.exists(root, "mix.exs") && hasDirectory("test"):
		return command("elixir", "mix.exs", "mix test")
	case zigTestStep().Match(probe.read(root, "build.zig")):
		return command("zig", "build.zig", "zig build test")
	case probe.exists(root, "Package.swift") && hasDirectory("Tests"):
		return command("swift", "Package.swift", "swift test")
	case contains("pubspec.yaml", "flutter_test") && hasDirectory("test"):
		return command("dart", "pubspec.yaml", "flutter test")
	case contains("pubspec.yaml", " test:") && hasDirectory("test"):
		return command("dart", "pubspec.yaml", "dart test")
	}
	for _, extension := range []string{".sln", ".slnx", ".csproj", ".fsproj", ".vbproj"} {
		if names := probe.files(root, "", extension); len(names) > 0 {
			return command("csharp", names[0], "dotnet test")
		}
	}
	for _, name := range []string{"deno.json", "deno.jsonc"} {
		var deno struct {
			Tasks map[string]json.RawMessage `json:"tasks"`
		}
		if json.Unmarshal(probe.read(root, name), &deno) == nil && len(deno.Tasks["test"]) > 0 {
			return command("deno", name, "deno task test")
		}
	}
	var composer struct {
		Scripts map[string]json.RawMessage `json:"scripts"`
	}
	if json.Unmarshal(probe.read(root, "composer.json"), &composer) == nil && len(composer.Scripts["test"]) > 0 {
		if strings.Contains(string(composer.Scripts["test"]), "@php artisan test\"") {
			return command("php", "composer.json", "composer test", "php artisan test")
		}
		return command("php", "composer.json", "composer test")
	}
	for _, name := range []string{"phpunit.xml", "phpunit.xml.dist"} {
		if probe.exists(root, name) && probe.exists(root, "composer.json") {
			if contains("composer.json", "pestphp/pest") {
				return command("php", name, "vendor/bin/pest", "./vendor/bin/pest")
			}
			return command("php", name, "vendor/bin/phpunit", "./vendor/bin/phpunit")
		}
	}
	switch {
	case !probe.exists(root, "Gemfile"):
	case probe.exists(root, ".rspec") || probe.exists(root, "spec/spec_helper.rb"):
		return command("ruby", "Gemfile", "bundle exec rspec", "rspec", "bin/rspec")
	case probe.exists(root, "bin/rails") && hasDirectory("test"):
		return command("ruby", "bin/rails", "bin/rails test", "rails test", "bundle exec rails test")
	case contains("Rakefile", "Rake::TestTask"):
		return command("ruby", "Rakefile", "bundle exec rake test", "rake test")
	}
	return TestCommand{}
}

// zigTestStep finds the step that `zig build test` runs. Without it the command fails.
var zigTestStep = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\bstep\(\s*"test"`) })

// buildManifest reports a file that can make buildCommand find a command.
func buildManifest(name string) bool {
	switch name {
	case "gradlew", "mvnw", "pom.xml", "build.gradle", "build.gradle.kts", "build.sbt", "mix.exs", "build.zig", "Package.swift",
		"pubspec.yaml", "deno.json", "deno.jsonc", "composer.json", "Gemfile":
		return true
	}
	return slices.Contains([]string{".sln", ".slnx", ".csproj", ".fsproj", ".vbproj"}, path.Ext(name))
}

// nestedBuilds lists the projects below the root that no rule covers. Whether their tests
// run on every computer is for the user to say, so they get no rule by themselves.
func (probe testProbe) nestedBuilds(covered []TestCommand) []TestCommand {
	nested := []TestCommand{}
	for _, directory := range probe.detection.buildDirectories {
		if directory == "." || testData(directory) {
			continue
		}
		command := probe.buildCommand(directory)
		if command.Stack == "" || slices.ContainsFunc(slices.Concat(covered, nested), func(above TestCommand) bool {
			return above.Stack == command.Stack && (above.Root == "." || strings.HasPrefix(directory+"/", above.Root+"/"))
		}) {
			continue
		}
		command.Commands[0] = "cd " + shellDirectory(directory) + " && " + command.Commands[0]
		nested = append(nested, command)
	}
	return nested
}

// files lists the names in one directory that have the given start and end.
func (probe testProbe) files(directory, prefix, suffix string) []string {
	entries, err := boundedio.ReadDirNoSymlink(filepath.Join(probe.root, filepath.FromSlash(directory)), maxEntries)
	if err != nil {
		return nil
	}
	names := []string{}
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), prefix) && strings.HasSuffix(entry.Name(), suffix) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func (probe testProbe) directory(name string) bool {
	info, err := os.Lstat(filepath.Join(probe.root, name))
	return err == nil && info.IsDir()
}

func (probe testProbe) exists(directory, name string) bool {
	return regularFile(filepath.Join(probe.root, filepath.FromSlash(directory), filepath.FromSlash(name)))
}

// read returns nothing for a file that is absent, unsafe or too large; it then
// is no evidence.
func (probe testProbe) read(directory, name string) []byte {
	body, err := boundedio.ReadRegularFile(filepath.Join(probe.root, filepath.FromSlash(directory), name), maxPackageJSONBytes)
	if err != nil {
		return nil
	}
	return body
}

func shellDirectory(directory string) string {
	if strings.IndexFunc(directory, func(char rune) bool {
		return !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || strings.ContainsRune("/._-+@", char))
	}) < 0 {
		return directory
	}
	return "'" + strings.ReplaceAll(directory, "'", `'"'"'`) + "'"
}

func escapeGlob(directory string) string {
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "{", `\{`).Replace(directory)
}
